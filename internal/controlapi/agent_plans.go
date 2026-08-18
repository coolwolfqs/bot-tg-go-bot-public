package controlapi

// Agent configuration plans belong to the bot control plane.  The 8099
// process is only a browser adapter: it must not own plan state, prompt
// parsing, resource snapshots or approval side effects.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"tg-go-bot/internal/admin"
	"tg-go-bot/internal/agent"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/model"
)

const (
	agentPlanTTL       = 10 * time.Minute
	agentMaxMessage    = 2000
	agentAuditMaxLines = 200
)

// AgentAction and AgentPlan are the stable contract shared by Telegram
// scenarios, the 8099 console and the Control API.  Changes are deliberately
// typed as JSON objects: the final resource owner still validates the typed
// ChangeSet before anything is persisted.
type AgentAction struct {
	Tool     string              `json:"tool"`
	ChatID   int64               `json:"chatId,omitempty"`
	Reason   string              `json:"reason,omitempty"`
	Template string              `json:"template,omitempty"`
	Changes  map[string]any      `json:"changes,omitempty"`
	Risk     string              `json:"risk,omitempty"`
	Preview  *AgentActionPreview `json:"preview,omitempty"`
}

type AgentActionPreview struct {
	Target  string         `json:"target"`
	Module  string         `json:"module"`
	Before  map[string]any `json:"before,omitempty"`
	After   map[string]any `json:"after,omitempty"`
	Publish map[string]any `json:"publish,omitempty"`
	Changes map[string]any `json:"changes,omitempty"`
}

type AgentPlan struct {
	ID               string           `json:"id"`
	Target           string           `json:"target"`
	ChatID           int64            `json:"chatId"`
	CreatedAt        int64            `json:"createdAt"`
	ExpiresAt        int64            `json:"expiresAt"`
	SettingsVersion  int64            `json:"settingsVersion"`
	ResourceVersions map[string]int64 `json:"resourceVersions,omitempty"`
	Risk             string           `json:"risk"`
	Actions          []AgentAction    `json:"actions"`
	Message          string           `json:"message"`
	Status           string           `json:"status,omitempty"`
	Error            string           `json:"error,omitempty"`
}

type agentChatRequest struct {
	ChatID     int64           `json:"chatId"`
	Message    string          `json:"message"`
	ScenarioID string          `json:"scenarioId,omitempty"`
	History    []agent.Message `json:"history,omitempty"`
	Actor      string          `json:"actor,omitempty"`
}

type agentModelReply struct {
	Message            string           `json:"message"`
	Intent             string           `json:"intent"`
	Actions            []map[string]any `json:"actions"`
	SuggestedQuestions []string         `json:"suggested_questions"`
}

func agentPlansPath() string {
	if p := strings.TrimSpace(os.Getenv("AGENT_PLANS_PATH")); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("CHANGESET_PATH")); p != "" {
		return filepath.Join(filepath.Dir(p), "agent-plans.json")
	}
	return "/var/lib/tg-go-bot/agent-plans.json"
}

func agentAuditPath() string {
	if p := strings.TrimSpace(os.Getenv("AGENT_AUDIT_PATH")); p != "" {
		return p
	}
	return filepath.Join(filepath.Dir(agentPlansPath()), "agent-audit.jsonl")
}

func (s *Server) loadAgentPlans() {
	raw, err := os.ReadFile(s.agentPlansPath)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		logControlAgent("读取 Agent 计划失败", err)
		return
	}
	var plans map[string]AgentPlan
	if err := json.Unmarshal(raw, &plans); err != nil {
		logControlAgent("解析 Agent 计划失败", err)
		return
	}
	if plans == nil {
		plans = map[string]AgentPlan{}
	}
	changed := false
	for id, plan := range plans {
		if strings.TrimSpace(id) == "" || plan.ID == "" {
			delete(plans, id)
			changed = true
			continue
		}
		if plan.Status == "" {
			plan.Status = "pending"
			changed = true
		}
		if plan.Status == "publishing" {
			plan.Status = "recovery_required"
			plan.Error = "Agent 发布过程异常中断，需核对 ChangeSet 与资源版本后人工恢复"
			changed = true
		}
		plans[id] = plan
	}
	s.agentPlansMu.Lock()
	s.agentPlans = plans
	s.agentPlansMu.Unlock()
	if changed {
		s.agentPlansMu.Lock()
		if err := s.persistAgentPlansLocked(); err != nil {
			logControlAgent("修复 Agent 计划状态失败", err)
		}
		s.agentPlansMu.Unlock()
	}
}

func (s *Server) persistAgentPlansLocked() error {
	raw, err := json.MarshalIndent(s.agentPlans, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.agentPlansPath), 0700); err != nil {
		return err
	}
	return common.AtomicWriteFile(s.agentPlansPath, raw, 0600)
}

func logControlAgent(message string, err error) {
	if err != nil {
		log.Printf("[control-api] %s: %v", message, err)
	}
}

func (s *Server) appendAgentAudit(action string, plan *AgentPlan, actor string, extra map[string]any) {
	event := map[string]any{
		"at":     time.Now().UTC().Format(time.RFC3339Nano),
		"action": action,
		"actor":  strings.TrimSpace(actor),
	}
	if event["actor"] == "" {
		event["actor"] = "control-api"
	}
	if plan != nil {
		event["planId"] = plan.ID
		event["target"] = plan.Target
		event["chatId"] = plan.ChatID
		event["risk"] = plan.Risk
	}
	for key, value := range extra {
		event[key] = value
	}
	if err := common.AppendAudit(agentAuditPath(), event); err != nil {
		logControlAgent("写入 Agent 审计失败", err)
	}
}

func (s *Server) agentCapabilities(w http.ResponseWriter, r *http.Request) {
	write(w, http.StatusOK, envelope(map[string]any{
		"mode":                 "controlled-config-agent",
		"confirmationRequired": true,
		"planTtlSeconds":       int(agentPlanTTL / time.Second),
		"tools":                []string{"读取群组现状", "生成配置预览", "确认发布", "版本校验", "审计记录", "运营风险建议"},
		"guardrails":           []string{"不执行任意命令", "不读取或输出 BOT_TOKEN/API_KEY", "高风险变更必须二次确认", "单次对话默认只作用于当前群组"},
	}, common.GetBotSettings().Version))
}

func agentContextFor(chatID int64) (map[string]any, error) {
	if !common.IsManagedGroup(chatID) {
		return nil, errors.New("Agent 只能作用于已托管群组")
	}
	profile, ok := buildProfile(chatID)
	if !ok {
		return nil, errors.New("群组不存在或未托管")
	}
	adminProfile := admin.GetGroupProfile(chatID)
	settings := common.GetEffectiveSettings(chatID)
	wordlists := common.LoadWordlistsFile()
	wordData := map[string]any{
		"keyword_patterns":  []any{},
		"short_sensitive":   []string{},
		"fwd_probe_words":   []string{},
		"known_probe_words": []string{},
	}
	if wordlists != nil {
		wordData = map[string]any{
			"keyword_patterns":  wordlists.KeywordPatterns,
			"short_sensitive":   wordlists.ShortSensitive,
			"fwd_probe_words":   wordlists.FwdProbeWords,
			"known_probe_words": wordlists.KnownProbeWords,
		}
	}
	counts := map[string]int{}
	samples := map[string]any{}
	for key, value := range wordData {
		if list, ok := value.([]string); ok {
			counts[key], samples[key] = len(list), append([]string(nil), list[:minInt(len(list), 80)]...)
			continue
		}
		if list, ok := value.([]common.WordlistEntry); ok {
			counts[key] = len(list)
			samples[key] = append([]common.WordlistEntry(nil), list[:minInt(len(list), 80)]...)
		}
	}
	runtime := collectRuntimeProfile()
	policy := map[string]any{
		"binding":   profile.PolicyBinding,
		"effective": settings,
		"templates": common.GetBotSettings().Templates,
	}
	controls := map[string]any{
		"captcha":   adminProfile.Captcha,
		"antiflood": adminProfile.Antiflood,
		"rules":     adminProfile.Rules,
		"filters":   adminProfile.Filters,
		"locks":     adminProfile.Locks,
	}
	messages := map[string]any{"welcome": adminProfile.Welcome, "goodbye": adminProfile.Goodbye}
	return map[string]any{
		"group":           profile.Identity,
		"settingsVersion": common.GetBotSettings().Version,
		"policy":          policy,
		"controls":        controls,
		"messages":        messages,
		"wordlists":       map[string]any{"counts": counts, "samples": samples, "data": wordData},
		"agent":           agent.PublicProfile(),
		"model":           model.PublicProfile(),
		"runtime":         map[string]any{"metrics": runtime.Engine, "model": runtime.Model},
	}, nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (s *Server) agentChat(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 512*1024)
	var req agentChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		write(w, http.StatusUnprocessableEntity, map[string]any{"error": "invalid Agent chat request"})
		return
	}
	text := strings.TrimSpace(req.Message)
	if text == "" || utf8.RuneCountInString(text) > agentMaxMessage {
		write(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("Agent 指令不能为空且不能超过 %d 字", agentMaxMessage)})
		return
	}
	ctx, err := agentContextFor(req.ChatID)
	if err != nil {
		writeAgentError(w, err)
		return
	}
	reply := localAgentPlan(text, req.ChatID)
	aiUsed := false
	modelID, channelID, scenarioID := "", "", strings.TrimSpace(req.ScenarioID)
	if scenarioID == "" {
		scenarioID = "console"
	}
	if len(reply.Actions) == 0 && model.Ready() {
		messages := []agent.Message{{Role: "system", Content: agentConsolePrompt(ctx)}}
		for _, item := range req.History {
			role := strings.ToLower(strings.TrimSpace(item.Role))
			if role != "assistant" {
				role = "user"
			}
			content := strings.TrimSpace(item.Content)
			if content != "" && utf8.RuneCountInString(content) <= 1200 {
				messages = append(messages, agent.Message{Role: role, Content: content})
			}
		}
		messages = append(messages, agent.Message{Role: "user", Content: text})
		result, completeErr := agent.Complete(r.Context(), agent.CompletionRequest{ScenarioID: scenarioID, RuntimeContext: agent.RuntimeContext{ChatID: req.ChatID, ChatType: "group", Variables: map[string]string{"scope": "selected-group", "source": "8099-console"}}, Messages: messages, MaxTokens: 700})
		if completeErr == nil {
			parsed, message := parseAgentModelReply(result.Content)
			if message != "" {
				reply.Message = message
			}
			if parsed.Intent != "" {
				reply.Intent = parsed.Intent
			}
			reply.Actions = parsed.Actions
			reply.SuggestedQuestions = parsed.SuggestedQuestions
			aiUsed, modelID, channelID = true, result.Model, result.ServiceID
		}
	}
	plan, planErr := s.makeAgentPlan(req.ChatID, reply, ctx, req.Actor)
	if planErr != nil {
		writeAgentError(w, planErr)
		return
	}
	message := cleanAgentText(reply.Message)
	if message == "" {
		message = "已完成分析；没有生成可发布的配置变更。"
	}
	write(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"message":            message,
		"intent":             defaultString(reply.Intent, "read"),
		"suggestedQuestions": trimQuestions(reply.SuggestedQuestions),
		"plan":               plan,
		"aiUsed":             aiUsed,
		"model":              modelID,
		"serviceId":          channelID,
		"scenarioId":         scenarioID,
		"fallback":           false,
		"context":            ctx,
	})
}

func agentConsolePrompt(ctx map[string]any) string {
	// Only compact, non-secret snapshots are sent to the provider.  The actual
	// write path is still the typed ChangeSet below, never model output.
	compact := map[string]any{"group": ctx["group"], "policy": ctx["policy"], "controls": ctx["controls"], "wordlists": ctx["wordlists"], "runtime": ctx["runtime"]}
	raw, _ := json.Marshal(compact)
	return "你是 8099 群管控制台的受控 Agent。只分析当前群组并生成受控配置建议，绝不能执行命令、读取或输出令牌、密钥、文件路径或任意代码。必须返回 JSON：{\"message\":\"简短说明\",\"intent\":\"read|propose|recommend\",\"actions\":[{\"tool\":\"group_policy_patch|group_controls_patch|group_messages_patch|wordlist_patch\",\"chat_id\":\"当前群ID\",\"changes\":{},\"template\":\"可选\",\"reason\":\"原因\"}],\"suggested_questions\":[\"可选问题\"]}。所有发布都必须由管理员确认。当前上下文：" + string(raw)
}

func parseAgentModelReply(content string) (agentModelReply, string) {
	clean := strings.TrimSpace(content)
	clean = regexp.MustCompile("(?is)^```(?:json)?\\s*|\\s*```$").ReplaceAllString(clean, "")
	var reply agentModelReply
	if json.Unmarshal([]byte(clean), &reply) == nil {
		return reply, cleanAgentText(reply.Message)
	}
	start, end := strings.Index(clean, "{"), strings.LastIndex(clean, "}")
	if start >= 0 && end > start && json.Unmarshal([]byte(clean[start:end+1]), &reply) == nil {
		return reply, cleanAgentText(reply.Message)
	}
	return agentModelReply{Intent: "read"}, cleanAgentText(clean)
}

func cleanAgentText(value string) string {
	text := strings.TrimSpace(strings.ReplaceAll(value, "\r\n", "\n"))
	if text == "" {
		return ""
	}
	if len(text) > 3200 {
		text = string([]rune(text)[:3200])
	}
	return strings.TrimSpace(text)
}

func trimQuestions(values []string) []string {
	result := make([]string, 0, minInt(len(values), 5))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && utf8.RuneCountInString(value) <= 120 {
			result = append(result, value)
		}
		if len(result) == 5 {
			break
		}
	}
	return result
}

func defaultString(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func localAgentPlan(text string, chatID int64) agentModelReply {
	value := strings.TrimSpace(text)
	on, off := regexp.MustCompile(`开启|启用|打开|恢复`).MatchString(value), regexp.MustCompile(`关闭|停用|禁用|关掉`).MatchString(value)
	state := func() (bool, bool) {
		if on {
			return true, true
		}
		if off {
			return false, true
		}
		return false, false
	}
	add := func(tool, reason string, changes map[string]any) map[string]any {
		return map[string]any{"tool": tool, "chat_id": chatID, "reason": reason, "changes": changes}
	}
	actions := make([]map[string]any, 0, 2)
	if enabled, ok := state(); ok {
		if strings.Contains(value, "验证码") || strings.Contains(value, "入群验证") {
			actions = append(actions, add("group_controls_patch", "调整入群验证码", map[string]any{"captcha": map[string]any{"enabled": enabled}}))
		}
		if strings.Contains(value, "防刷屏") || strings.Contains(value, "反刷屏") {
			actions = append(actions, add("group_controls_patch", "调整防刷屏", map[string]any{"antiflood": map[string]any{"enabled": enabled}}))
		}
		if strings.Contains(value, "链接限制") || strings.Contains(value, "限制链接") {
			actions = append(actions, add("group_controls_patch", "调整链接限制", map[string]any{"locks": map[string]any{"links": enabled}}))
		}
		if strings.Contains(value, "AI审核") || strings.Contains(value, "AI 审核") || strings.Contains(value, "人工智能审核") {
			actions = append(actions, add("group_policy_patch", "调整 AI 审核", map[string]any{"moderation": map[string]any{"ai": enabled}}))
		}
		if strings.Contains(value, "内容审核") || strings.Contains(value, "关键词审核") {
			actions = append(actions, add("group_policy_patch", "调整基础内容审核", map[string]any{"moderation": map[string]any{"keywords": enabled, "bayes": enabled, "garbage": enabled}}))
		}
		if strings.Contains(value, "跨群封禁") || strings.Contains(value, "跨群处罚") {
			actions = append(actions, add("group_policy_patch", "调整跨群封禁", map[string]any{"punishment": map[string]any{"cross_group_ban": enabled}}))
		}
		if strings.Contains(value, "自动解封") {
			actions = append(actions, add("group_policy_patch", "调整自动解封", map[string]any{"appeal": map[string]any{"auto_unban": enabled}}))
		}
		if strings.Contains(value, "欢迎语") || strings.Contains(value, "欢迎消息") {
			if message := suffixAfter(value, []string{"改为", "设置为", "内容为"}); message != "" {
				actions = append(actions, add("group_messages_patch", "更新欢迎语", map[string]any{"welcome": map[string]any{"enabled": true, "text": trimQuotes(message)}}))
			} else {
				actions = append(actions, add("group_messages_patch", "调整欢迎消息", map[string]any{"welcome": map[string]any{"enabled": enabled}}))
			}
		}
		if strings.Contains(value, "欢送语") || strings.Contains(value, "欢送消息") {
			actions = append(actions, add("group_messages_patch", "调整欢送消息", map[string]any{"goodbye": map[string]any{"enabled": enabled}}))
		}
	}
	if word := suffixAfter(value, []string{"添加关键词", "增加关键词", "加入关键词", "添加词表"}); word != "" {
		actions = append(actions, map[string]any{"tool": "wordlist_patch", "reason": "向关键词词表添加条目", "changes": map[string]any{"add": map[string]any{"keyword_patterns": splitWords(trimQuotes(word))}}})
	}
	if word := suffixAfter(value, []string{"删除关键词", "移除关键词", "删除词表"}); word != "" {
		actions = append(actions, map[string]any{"tool": "wordlist_patch", "reason": "从关键词词表移除条目", "changes": map[string]any{"remove": map[string]any{"keyword_patterns": splitWords(trimQuotes(word))}}})
	}
	if len(actions) > 0 {
		return agentModelReply{Message: fmt.Sprintf("已根据你的要求生成 %d 项变更预览，请确认目标群组、风险提示和差异后再应用。", len(actions)), Intent: "propose", Actions: actions}
	}
	if strings.Contains(value, "分析") || strings.Contains(value, "风险") || strings.Contains(value, "建议") || strings.Contains(value, "检查") {
		return agentModelReply{Message: "已读取当前群组配置。可以继续让我生成具体配置预览，发布前仍需要管理员确认。", Intent: "recommend"}
	}
	return agentModelReply{Message: "我可以帮你读取现状、生成配置预览和发布计划。试试“关闭本群 AI 审核”“开启入群验证码”“欢迎语改为……”，或让我“分析当前群风险”。", Intent: "read"}
}

func suffixAfter(value string, prefixes []string) string {
	for _, prefix := range prefixes {
		if index := strings.Index(value, prefix); index >= 0 {
			return strings.TrimSpace(value[index+len(prefix):])
		}
	}
	return ""
}

func trimQuotes(value string) string {
	return strings.Trim(strings.TrimSpace(value), " \t\r\n\"'“”‘’：:")
}

func splitWords(value string) []string {
	parts := strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == '，' || r == ' ' || r == '\t' })
	result := make([]string, 0, minInt(len(parts), 50))
	seen := map[string]bool{}
	for _, item := range parts {
		item = strings.TrimSpace(item)
		if item != "" && !seen[item] && utf8.RuneCountInString(item) <= 200 {
			seen[item] = true
			result = append(result, item)
		}
		if len(result) == 50 {
			break
		}
	}
	return result
}

func (s *Server) makeAgentPlan(chatID int64, reply agentModelReply, ctx map[string]any, actor string) (*AgentPlan, error) {
	actions := make([]AgentAction, 0, len(reply.Actions))
	for _, raw := range reply.Actions {
		action, ok := sanitizeAgentAction(raw, chatID)
		if !ok {
			continue
		}
		preview, ok := previewAgentAction(action, ctx)
		if !ok {
			continue
		}
		action.Preview = &preview
		actions = append(actions, action)
	}
	if len(actions) == 0 {
		return nil, nil
	}
	group, _ := ctx["group"].(common.GroupEntry)
	if group.Name == "" {
		group.Name = fmt.Sprintf("群组 %d", chatID)
	}
	settingsVersion := common.GetBotSettings().Version
	plan := AgentPlan{ID: id(), Target: group.Name, ChatID: chatID, CreatedAt: time.Now().UnixMilli(), ExpiresAt: time.Now().Add(agentPlanTTL).UnixMilli(), SettingsVersion: settingsVersion, ResourceVersions: map[string]int64{"bot-settings": settingsVersion, "wordlists": common.WordlistsVersion()}, Risk: maxAgentRisk(actions), Actions: actions, Message: cleanAgentText(reply.Message), Status: "pending"}
	s.agentPlansMu.Lock()
	s.agentPlans[plan.ID] = plan
	if err := s.persistAgentPlansLocked(); err != nil {
		delete(s.agentPlans, plan.ID)
		s.agentPlansMu.Unlock()
		return nil, fmt.Errorf("Agent 计划持久化失败: %w", err)
	}
	s.agentPlansMu.Unlock()
	s.appendAgentAudit("plan_created", &plan, actor, map[string]any{"actionCount": len(actions), "settingsVersion": plan.SettingsVersion})
	return &plan, nil
}

func sanitizeAgentAction(raw map[string]any, defaultChatID int64) (AgentAction, bool) {
	tool, _ := raw["tool"].(string)
	action := AgentAction{Tool: strings.TrimSpace(tool), ChatID: numberAsInt64(raw["chatId"], numberAsInt64(raw["chat_id"], defaultChatID)), Reason: cleanAgentText(fmt.Sprint(raw["reason"]))}
	if action.Reason == "<nil>" || action.Reason == "" {
		action.Reason = "Agent 建议的配置变更"
	}
	if action.ChatID != defaultChatID || action.ChatID == 0 {
		return AgentAction{}, false
	}
	if template, ok := raw["template"].(string); ok {
		action.Template = strings.TrimSpace(template)
	}
	changes, ok := asMap(raw["changes"])
	if !ok {
		changes = map[string]any{}
	}
	switch action.Tool {
	case "group_policy_patch":
		action.Changes, ok = sanitizePolicyAction(changes)
	case "group_controls_patch":
		action.Changes, ok = sanitizeControlsAction(changes)
	case "group_messages_patch":
		action.Changes, ok = sanitizeMessagesAction(changes)
	case "wordlist_patch":
		action.Changes, ok = sanitizeWordlistAction(changes)
	default:
		return AgentAction{}, false
	}
	if !ok || (len(action.Changes) == 0 && action.Template == "") {
		return AgentAction{}, false
	}
	action.Risk = agentActionRisk(action)
	return action, true
}

func numberAsInt64(value any, fallback int64) int64 {
	switch typed := value.(type) {
	case int64:
		return typed
	case int:
		return int64(typed)
	case float64:
		return int64(typed)
	case json.Number:
		if parsed, err := typed.Int64(); err == nil {
			return parsed
		}
	case string:
		if parsed, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64); err == nil {
			return parsed
		}
	}
	return fallback
}

func asMap(value any) (map[string]any, bool) {
	if value == nil {
		return map[string]any{}, true
	}
	if result, ok := value.(map[string]any); ok {
		return cloneAnyMap(result), true
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	var result map[string]any
	if json.Unmarshal(raw, &result) != nil || result == nil {
		return nil, false
	}
	return result, true
}

func cloneAnyMap(value map[string]any) map[string]any {
	result := make(map[string]any, len(value))
	for key, item := range value {
		if nested, ok := item.(map[string]any); ok {
			result[key] = cloneAnyMap(nested)
		} else if list, ok := item.([]any); ok {
			result[key] = append([]any(nil), list...)
		} else {
			result[key] = item
		}
	}
	return result
}

func mergeAnyMap(base, patch map[string]any) map[string]any {
	result := cloneAnyMap(base)
	for key, value := range patch {
		if nested, ok := value.(map[string]any); ok {
			old, _ := result[key].(map[string]any)
			result[key] = mergeAnyMap(old, nested)
		} else {
			result[key] = value
		}
	}
	return result
}

func sameAny(a, b any) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return string(left) == string(right)
}

func onlyScalarChanges(changes map[string]any, allowed map[string]bool) (map[string]any, bool) {
	result := map[string]any{}
	for key, value := range changes {
		if !allowed[key] {
			return nil, false
		}
		switch value.(type) {
		case bool, float64, float32, int, int64, json.Number:
			result[key] = value
		default:
			return nil, false
		}
	}
	return result, true
}

func sanitizePolicyAction(changes map[string]any) (map[string]any, bool) {
	allowed := map[string]map[string]bool{
		"moderation": {"keywords": true, "bayes": true, "bio": true, "garbage": true, "ai": true, "bayes_ban_score": true, "bayes_warn_score": true, "bayes_min_evidence": true},
		"behavior":   {"newcomer_days": true, "probe_ban_count": true, "cross_user_ban_count": true},
		"ai":         {"auto_ban_confidence": true, "vote_confidence": true, "failure_threshold": true},
		"punishment": {"cross_group_ban": true, "vote_limit": true, "vote_timeout_minutes": true, "warn_ban_threshold": true},
		"appeal":     {"auto_unban": true, "auto_unmute": true, "max_success_count": true},
	}
	result := map[string]any{}
	for section, raw := range changes {
		nested, ok := asMap(raw)
		if !ok || allowed[section] == nil {
			return nil, false
		}
		clean, ok := onlyScalarChanges(nested, allowed[section])
		if !ok || len(clean) == 0 {
			return nil, false
		}
		result[section] = clean
	}
	return result, true
}

func sanitizeControlsAction(changes map[string]any) (map[string]any, bool) {
	result := map[string]any{}
	if raw, exists := changes["captcha"]; exists {
		value, ok := asMap(raw)
		enabled, enabledOK := value["enabled"].(bool)
		if !ok || !enabledOK || len(value) != 1 {
			return nil, false
		}
		result["captcha"] = map[string]any{"enabled": enabled}
	}
	if raw, exists := changes["antiflood"]; exists {
		value, ok := asMap(raw)
		if !ok {
			return nil, false
		}
		clean, ok := onlyScalarChanges(value, map[string]bool{"enabled": true, "messages": true, "seconds": true})
		if !ok || len(clean) == 0 {
			return nil, false
		}
		result["antiflood"] = clean
	}
	if raw, exists := changes["locks"]; exists {
		value, ok := asMap(raw)
		if !ok {
			return nil, false
		}
		clean, ok := onlyScalarChanges(value, map[string]bool{"links": true, "sticker": true, "gif": true, "voice": true, "photo": true, "video": true, "forward": true})
		if !ok || len(clean) == 0 {
			return nil, false
		}
		result["locks"] = clean
	}
	return result, len(result) > 0
}

func sanitizeMessagesAction(changes map[string]any) (map[string]any, bool) {
	result := map[string]any{}
	for _, key := range []string{"welcome", "goodbye"} {
		if raw, exists := changes[key]; exists {
			value, ok := asMap(raw)
			if !ok || len(value) == 0 {
				return nil, false
			}
			clean := map[string]any{}
			for field, item := range value {
				switch field {
				case "enabled":
					if typed, ok := item.(bool); ok {
						clean[field] = typed
					} else {
						return nil, false
					}
				case "text":
					text, ok := item.(string)
					if !ok || utf8.RuneCountInString(text) > 4000 {
						return nil, false
					}
					clean[field] = text
				default:
					return nil, false
				}
			}
			result[key] = clean
		}
	}
	return result, len(result) > 0
}

func sanitizeWordlistAction(changes map[string]any) (map[string]any, bool) {
	result := map[string]any{}
	for _, mode := range []string{"add", "remove"} {
		raw, exists := changes[mode]
		if !exists {
			continue
		}
		value, ok := asMap(raw)
		if !ok {
			return nil, false
		}
		cleanMode := map[string]any{}
		for key, item := range value {
			if key != "keyword_patterns" && key != "short_sensitive" && key != "fwd_probe_words" && key != "known_probe_words" {
				return nil, false
			}
			list, ok := normalizeWordlistValues(item)
			if !ok || len(list) > 50 {
				return nil, false
			}
			clean := make([]string, 0, len(list))
			seen := map[string]bool{}
			for _, entry := range list {
				text := strings.TrimSpace(entry)
				if text == "" || utf8.RuneCountInString(text) > 200 || seen[text] {
					return nil, false
				}
				seen[text] = true
				clean = append(clean, text)
			}
			cleanMode[key] = clean
		}
		if len(cleanMode) > 0 {
			result[mode] = cleanMode
		}
	}
	return result, len(result) > 0
}

func normalizeWordlistValues(value any) ([]string, bool) {
	switch typed := value.(type) {
	case []string:
		return append([]string(nil), typed...), true
	case []any:
		result := make([]string, 0, len(typed))
		for _, item := range typed {
			text, ok := item.(string)
			if !ok {
				return nil, false
			}
			result = append(result, text)
		}
		return result, true
	default:
		return nil, false
	}
}

func agentActionRisk(action AgentAction) string {
	if action.Tool == "wordlist_patch" {
		return "high"
	}
	if action.Tool == "group_policy_patch" {
		if section, ok := action.Changes["punishment"].(map[string]any); ok && section["cross_group_ban"] != nil {
			return "high"
		}
		if section, ok := action.Changes["moderation"].(map[string]any); ok && section["ai"] != nil {
			return "high"
		}
		return "medium"
	}
	if action.Tool == "group_controls_patch" {
		if captcha, ok := action.Changes["captcha"].(map[string]any); ok && captcha["enabled"] == false {
			return "high"
		}
	}
	return "low"
}

func maxAgentRisk(actions []AgentAction) string {
	result := "low"
	for _, action := range actions {
		if action.Risk == "high" {
			return "high"
		}
		if action.Risk == "medium" {
			result = "medium"
		}
	}
	return result
}

func previewAgentAction(action AgentAction, ctx map[string]any) (AgentActionPreview, bool) {
	group, _ := ctx["group"].(common.GroupEntry)
	target := fmt.Sprintf("%s (%d)", group.Name, action.ChatID)
	if action.Tool == "group_policy_patch" {
		policy, _ := asMap(ctx["policy"])
		before, _ := asMap(policy["effective"])
		after := mergeAnyMap(before, action.Changes)
		binding, _ := asMap(policy["binding"])
		template := action.Template
		if template == "" {
			template, _ = binding["template"].(string)
		}
		if template == "" {
			template = "standard"
		}
		return AgentActionPreview{Target: target, Module: "群组策略", Before: before, After: after, Publish: map[string]any{"template": template, "overrides": action.Changes}, Changes: action.Changes}, true
	}
	if action.Tool == "group_controls_patch" {
		before, _ := asMap(ctx["controls"])
		after := mergeAnyMap(before, action.Changes)
		return AgentActionPreview{Target: target, Module: "群管理控制", Before: before, After: after, Changes: action.Changes}, !sameAny(before, after)
	}
	if action.Tool == "group_messages_patch" {
		before, _ := asMap(ctx["messages"])
		after := mergeAnyMap(before, action.Changes)
		return AgentActionPreview{Target: target, Module: "欢迎与欢送", Before: before, After: after, Changes: action.Changes}, !sameAny(before, after)
	}
	if action.Tool == "wordlist_patch" {
		words, _ := asMap(ctx["wordlists"])
		before, _ := asMap(words["counts"])
		after := cloneAnyMap(before)
		data, _ := asMap(words["data"])
		for _, mode := range []string{"add", "remove"} {
			items, _ := asMap(action.Changes[mode])
			for key, raw := range items {
				list, _ := normalizeWordlistValues(raw)
				current := wordlistValues(data[key])
				set := make(map[string]bool, len(current))
				for _, value := range current {
					set[value] = true
				}
				delta := 0
				for _, value := range list {
					if mode == "add" && !set[value] {
						delta++
						set[value] = true
					} else if mode == "remove" && set[value] {
						delta++
						delete(set, value)
					}
				}
				count := numberAsInt64(after[key], 0)
				if mode == "add" {
					count += int64(delta)
				} else {
					count -= int64(delta)
					if count < 0 {
						count = 0
					}
				}
				after[key] = count
			}
		}
		return AgentActionPreview{Target: "全局词表", Module: "识别词表", Before: before, After: after, Changes: action.Changes}, !sameAny(before, after)
	}
	return AgentActionPreview{}, false
}

func wordlistValues(value any) []string {
	switch typed := value.(type) {
	case []string:
		return append([]string(nil), typed...)
	case []common.WordlistEntry:
		result := make([]string, 0, len(typed))
		for _, entry := range typed {
			if text := strings.TrimSpace(entry.Pattern); text != "" {
				result = append(result, text)
			}
		}
		return result
	case []any:
		result := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				result = append(result, text)
				continue
			}
			if object, ok := item.(map[string]any); ok {
				if text, ok := object["pattern"].(string); ok && strings.TrimSpace(text) != "" {
					result = append(result, strings.TrimSpace(text))
				}
			}
		}
		return result
	default:
		return nil
	}
}

func (s *Server) agentGetPlan(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	s.agentPlansMu.Lock()
	plan, ok := s.agentPlans[id]
	s.agentPlansMu.Unlock()
	if !ok {
		write(w, http.StatusNotFound, map[string]any{"error": "变更计划不存在或已失效"})
		return
	}
	write(w, http.StatusOK, map[string]any{"ok": true, "plan": plan})
}

func (s *Server) agentApprovePlan(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Confirm bool   `json:"confirm"`
		Actor   string `json:"actor,omitempty"`
	}
	_ = json.NewDecoder(r.Body).Decode(&request)
	id := r.PathValue("id")
	s.agentPlansMu.Lock()
	plan, ok := s.agentPlans[id]
	if !ok {
		s.agentPlansMu.Unlock()
		write(w, http.StatusNotFound, map[string]any{"error": "变更计划不存在或已失效"})
		return
	}
	if plan.Status != "pending" {
		s.agentPlansMu.Unlock()
		write(w, http.StatusConflict, map[string]any{"error": "变更计划已处理: " + plan.Status})
		return
	}
	if time.Now().UnixMilli() > plan.ExpiresAt {
		plan.Status = "expired"
		plan.Error = "变更计划已过期"
		s.agentPlans[id] = plan
		_ = s.persistAgentPlansLocked()
		s.agentPlansMu.Unlock()
		write(w, http.StatusGone, map[string]any{"error": plan.Error})
		return
	}
	if plan.Risk == "high" && !request.Confirm {
		s.agentPlansMu.Unlock()
		write(w, http.StatusPreconditionRequired, map[string]any{"error": "高风险变更需要明确确认"})
		return
	}
	plan.Status = "publishing"
	plan.Error = ""
	s.agentPlans[id] = plan
	if err := s.persistAgentPlansLocked(); err != nil {
		s.agentPlansMu.Unlock()
		write(w, http.StatusServiceUnavailable, map[string]any{"error": "Agent 发布状态持久化失败"})
		return
	}
	s.agentPlansMu.Unlock()

	actor := defaultString(request.Actor, "control-api")
	s.appendAgentAudit("plan_publishing", &plan, actor, nil)
	results, publishErr := s.publishAgentActions(plan, request.Confirm, actor)
	s.agentPlansMu.Lock()
	if publishErr != nil {
		plan.Status = "failed"
		plan.Error = publishErr.Error()
	} else {
		plan.Status = "applied"
		plan.Error = ""
	}
	s.agentPlans[id] = plan
	persistErr := s.persistAgentPlansLocked()
	s.agentPlansMu.Unlock()
	if persistErr != nil {
		write(w, http.StatusServiceUnavailable, map[string]any{"error": "资源可能已应用，但 Agent 计划状态持久化失败，请核对资源版本", "statusError": persistErr.Error(), "plan": plan, "results": results})
		return
	}
	if publishErr != nil {
		s.appendAgentAudit("plan_failed", &plan, actor, map[string]any{"error": publishErr.Error()})
		writeAgentError(w, publishErr)
		return
	}
	s.appendAgentAudit("plan_approved", &plan, actor, map[string]any{"resultCount": len(results)})
	write(w, http.StatusOK, map[string]any{"ok": true, "plan": plan, "results": results})
}

func (s *Server) publishAgentActions(plan AgentPlan, confirm bool, actor string) ([]map[string]any, error) {
	results := make([]map[string]any, 0, 2)
	groupPatch := map[string]any{}
	for _, action := range plan.Actions {
		if action.Tool == "group_policy_patch" {
			groupPatch["policyBinding"] = action.Preview.Publish
		}
		if action.Tool == "group_controls_patch" {
			after := action.Preview.After
			protection := map[string]any{}
			if after["captcha"] != nil {
				protection["captcha"] = after["captcha"]
			}
			if after["antiflood"] != nil {
				protection["antiflood"] = after["antiflood"]
			}
			content := map[string]any{}
			if after["rules"] != nil {
				content["rules"] = after["rules"]
			}
			if after["filters"] != nil {
				content["filters"] = after["filters"]
			}
			if after["locks"] != nil {
				content["locks"] = after["locks"]
			}
			if len(protection) > 0 {
				groupPatch["protection"] = mergeAnyMap(asMapOrEmpty(groupPatch["protection"]), protection)
			}
			if len(content) > 0 {
				groupPatch["contentManagement"] = content
			}
		}
		if action.Tool == "group_messages_patch" {
			after := action.Preview.After
			protection := asMapOrEmpty(groupPatch["protection"])
			if after["welcome"] != nil {
				protection["welcome"] = after["welcome"]
			}
			if after["goodbye"] != nil {
				protection["goodbye"] = after["goodbye"]
			}
			groupPatch["protection"] = protection
		}
	}
	if len(groupPatch) > 0 {
		patch, _ := json.Marshal(groupPatch)
		request := ChangeSetRequest{Scope: "group", TargetID: plan.ChatID, Resource: "bot-settings", ExpectedVersion: plan.SettingsVersion, Patch: patch, Note: plan.Message, Actor: actor}
		_, version, err := s.publishInternalChangeSet(request, plan.Risk, confirm)
		if err != nil {
			return results, err
		}
		results = append(results, map[string]any{"ok": true, "module": "统一群组 ChangeSet", "version": version, "changeSet": true})
	}
	for _, action := range plan.Actions {
		if action.Tool != "wordlist_patch" {
			continue
		}
		wordlists, err := applyAgentWordlistDelta(action)
		if err != nil {
			return results, err
		}
		patch, _ := json.Marshal(map[string]any{"wordlists": wordlists})
		request := ChangeSetRequest{Scope: "system", Resource: "wordlists", ExpectedVersion: plan.ResourceVersions["wordlists"], Patch: patch, Note: action.Reason, Actor: actor}
		_, version, err := s.publishInternalChangeSet(request, "high", true)
		if err != nil {
			return results, err
		}
		results = append(results, map[string]any{"ok": true, "module": "识别词表", "version": version, "changeSet": true, "hotReload": "≤30s 生效"})
	}
	return results, nil
}

func asMapOrEmpty(value any) map[string]any {
	result, _ := asMap(value)
	if result == nil {
		return map[string]any{}
	}
	return result
}

func (s *Server) publishInternalChangeSet(request ChangeSetRequest, risk string, confirm bool) (ChangeSet, int64, error) {
	now := time.Now().UTC()
	plan := ChangeSet{ID: id(), Status: "pending", Request: request, Risk: risk, CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Format(time.RFC3339Nano), ExpiresAt: now.Add(agentPlanTTL).Format(time.RFC3339Nano)}
	s.plansMu.Lock()
	s.plans[plan.ID] = plan
	if err := s.persistPlansLocked(); err != nil {
		delete(s.plans, plan.ID)
		s.plansMu.Unlock()
		return ChangeSet{}, 0, fmt.Errorf("ChangeSet 持久化失败: %w", err)
	}
	s.plansMu.Unlock()
	claimed, err := s.claimChangeSet(plan.ID, confirm)
	if err != nil {
		return plan, 0, err
	}
	result, applyErr := s.applyChangeSet(claimed)
	if applyErr != nil {
		failure, ok := applyErr.(*changeSetApplyError)
		if !ok {
			failure = &changeSetApplyError{Status: resourceErrorStatus(applyErr), Err: applyErr}
		}
		final, persistErr := s.finishChangeSet(plan.ID, "failed", failure.Error())
		if persistErr != nil {
			return final, 0, fmt.Errorf("%s；ChangeSet 状态持久化失败: %w", failure.Error(), persistErr)
		}
		return final, 0, failure
	}
	final, persistErr := s.finishChangeSet(plan.ID, "published", "")
	if persistErr != nil {
		return final, result.Version, fmt.Errorf("资源已应用，但 ChangeSet 状态持久化失败: %w", persistErr)
	}
	return final, result.Version, nil
}

func applyAgentWordlistDelta(action AgentAction) (common.WordlistsFile, error) {
	current := common.LoadWordlistsFile()
	next := common.WordlistsFile{}
	if current != nil {
		next = *current
	}
	for _, mode := range []string{"add", "remove"} {
		items, _ := asMap(action.Changes[mode])
		for key, raw := range items {
			values := stringsFromAny(raw)
			switch key {
			case "keyword_patterns":
				next.KeywordPatterns = updateWordlistEntries(next.KeywordPatterns, values, mode)
			case "short_sensitive":
				next.ShortSensitive = updateStrings(next.ShortSensitive, values, mode)
			case "fwd_probe_words":
				next.FwdProbeWords = updateStrings(next.FwdProbeWords, values, mode)
			case "known_probe_words":
				next.KnownProbeWords = updateStrings(next.KnownProbeWords, values, mode)
			default:
				return next, fmt.Errorf("未知词表字段: %s", key)
			}
		}
	}
	return next, nil
}

func stringsFromAny(value any) []string {
	if values, ok := value.([]string); ok {
		return append([]string(nil), values...)
	}
	values, _ := value.([]any)
	result := make([]string, 0, len(values))
	for _, item := range values {
		if text, ok := item.(string); ok {
			result = append(result, text)
		}
	}
	return result
}

func updateWordlistEntries(current []common.WordlistEntry, values []string, mode string) []common.WordlistEntry {
	if mode == "remove" {
		result := current[:0]
		for _, entry := range current {
			remove := false
			for _, value := range values {
				if entry.Pattern == value {
					remove = true
					break
				}
			}
			if !remove {
				result = append(result, entry)
			}
		}
		return result
	}
	seen := map[string]bool{}
	for _, entry := range current {
		seen[entry.Pattern] = true
	}
	for _, value := range values {
		if !seen[value] {
			current = append(current, common.WordlistEntry{Pattern: value, Category: "agent", Confidence: .6})
			seen[value] = true
		}
	}
	return current
}

func updateStrings(current, values []string, mode string) []string {
	seen := map[string]bool{}
	for _, value := range current {
		seen[value] = true
	}
	if mode == "remove" {
		result := current[:0]
		for _, value := range current {
			remove := false
			for _, target := range values {
				if value == target {
					remove = true
					break
				}
			}
			if !remove {
				result = append(result, value)
			}
		}
		return result
	}
	for _, value := range values {
		if !seen[value] {
			current = append(current, value)
			seen[value] = true
		}
	}
	return current
}

func (s *Server) agentRejectPlan(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.agentPlansMu.Lock()
	plan, ok := s.agentPlans[id]
	if ok && plan.Status == "pending" {
		plan.Status = "rejected"
		s.agentPlans[id] = plan
		if err := s.persistAgentPlansLocked(); err != nil {
			s.agentPlansMu.Unlock()
			write(w, http.StatusServiceUnavailable, map[string]any{"error": "Agent 计划状态持久化失败"})
			return
		}
	}
	s.agentPlansMu.Unlock()
	if ok {
		s.appendAgentAudit("plan_rejected", &plan, "control-api", nil)
	}
	write(w, http.StatusOK, map[string]any{"ok": true, "plan": plan})
}

func (s *Server) agentHistory(w http.ResponseWriter, r *http.Request) {
	file, err := os.Open(agentAuditPath())
	if errors.Is(err, os.ErrNotExist) {
		write(w, http.StatusOK, map[string]any{"rows": []any{}})
		return
	}
	if err != nil {
		write(w, http.StatusServiceUnavailable, map[string]any{"error": "Agent 审计不可用"})
		return
	}
	defer file.Close()
	rows := make([]map[string]any, 0, agentAuditMaxLines)
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var row map[string]any
		if json.Unmarshal(scanner.Bytes(), &row) == nil {
			rows = append(rows, row)
			if len(rows) > agentAuditMaxLines {
				rows = rows[1:]
			}
		}
	}
	for left, right := 0, len(rows)-1; left < right; left, right = left+1, right-1 {
		rows[left], rows[right] = rows[right], rows[left]
	}
	write(w, http.StatusOK, map[string]any{"rows": rows})
}

func (s *Server) agentRecommend(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ChatID int64 `json:"chatId"`
	}
	_ = json.NewDecoder(r.Body).Decode(&request)
	ctx, err := agentContextFor(request.ChatID)
	if err != nil {
		writeAgentError(w, err)
		return
	}
	items := make([]map[string]any, 0, 4)
	controls, _ := asMap(ctx["controls"])
	if captcha, ok := asMap(controls["captcha"]); ok && captcha["enabled"] == false {
		items = append(items, map[string]any{"level": "high", "title": "建议开启入群验证码", "detail": "当前群组未启用入群验证，建议先开启并观察新成员质量。", "prompt": "开启入群验证码"})
	}
	policy, _ := asMap(ctx["policy"])
	effective, _ := asMap(policy["effective"])
	if punishment, ok := asMap(effective["punishment"]); ok && punishment["cross_group_ban"] == true {
		items = append(items, map[string]any{"level": "medium", "title": "跨群封禁需要持续复核", "detail": "该策略会放大误判影响，建议定期复核 AI 证据和申诉结果。", "prompt": "分析跨群封禁风险"})
	}
	runtime, _ := asMap(ctx["runtime"])
	metrics, _ := asMap(runtime["metrics"])
	if metrics["aiDegraded"] == true || metrics["degraded"] == true {
		items = append(items, map[string]any{"level": "high", "title": "AI 审核处于降级状态", "detail": "模型调用或失败率异常，建议检查模型服务和备用模型。", "prompt": "检查 AI 审核降级原因"})
	}
	words, _ := asMap(ctx["wordlists"])
	counts, _ := asMap(words["counts"])
	if numberAsInt64(counts["keyword_patterns"], 0) == 0 {
		items = append(items, map[string]any{"level": "medium", "title": "关键词词表为空", "detail": "基础词表为空时，关键词链路无法提供第一层快速拦截。", "prompt": "分析关键词审核配置"})
	}
	if len(items) == 0 {
		items = append(items, map[string]any{"level": "low", "title": "当前没有明显配置风险", "detail": "建议继续从近期消息和申诉结果中抽样复核，避免只看运行指标。", "prompt": "分析近期审核风险"})
	}
	write(w, http.StatusOK, map[string]any{"ok": true, "group": ctx["group"], "generatedAt": time.Now().UTC().Format(time.RFC3339Nano), "items": items})
}
