package controlapi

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
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"tg-go-bot/internal/admin"
	"tg-go-bot/internal/agent"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/model"
)

const (
	agentPlanTTL             = 10 * time.Minute
	agentMaxMessage          = 2000
	agentAuditMaxLines       = 200
	agentPromptMaxRunes      = 24000
	agentPromptValueMaxRunes = 1600
	agentPromptArrayMaxItems = 24
	agentPromptMapMaxKeys    = 32
	agentPromptMaxDepth      = 6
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
	return "/opt/tg-unban-bot/agent-plans.json"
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
	// R113 B2：淘汰终态/超量计划，避免只增不删（未终结计划永不淘汰）。
	if removed := pruneAgentPlans(plans, time.Now()); removed > 0 {
		log.Printf("[control-api] 已淘汰 %d 条过期/超量 Agent 计划（保留 %d 条）", removed, len(plans))
		changed = true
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
	// 保存前淘汰终态/超量计划（限制磁盘/内存增长与 O(n) 写放大）。
	if removed := pruneAgentPlans(s.agentPlans, time.Now()); removed > 0 {
		log.Printf("[control-api] 保存前淘汰 %d 条过期/超量 Agent 计划（保留 %d 条）", removed, len(s.agentPlans))
	}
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
	if len(reply.Actions) == 0 {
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
		result, completeErr := agent.Complete(r.Context(), agent.CompletionRequest{ScenarioID: scenarioID, RuntimeContext: agent.RuntimeContext{ChatID: req.ChatID, ChatType: "group", Variables: map[string]string{"scope": "selected-group", "source": "8099-console"}}, Messages: messages})
		if completeErr != nil {
			// Do not turn a real model outage into a successful-looking local
			// canned reply. Deterministic commands above remain available, while
			// free-form Agent requests must expose a retryable, sanitized error.
			log.Printf("[control-api] Agent 对话模型调用失败 chat=%d scenario=%s: %v", req.ChatID, scenarioID, completeErr)
			status, code, retryable := http.StatusBadGateway, "agent_completion_failed", true
			var requestErr *agent.CompletionRequestError
			if errors.As(completeErr, &requestErr) {
				status, code, retryable = http.StatusUnprocessableEntity, "agent_completion_invalid", false
			}
			var busyErr *model.BusyError
			if errors.As(completeErr, &busyErr) {
				status, code, retryable = http.StatusTooManyRequests, "model_runtime_busy", true
			}
			write(w, status, map[string]any{"error": completeErr.Error(), "code": code, "retryable": retryable, "scenarioId": scenarioID})
			return
		}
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
	// Only bounded, non-secret snapshots are sent to the provider. The full
	// context remains available to the authenticated console, but sending the
	// complete wordlist/rules arrays can exceed Agent's 30k per-message
	// contract and make an otherwise healthy model look unavailable.
	compact := map[string]any{
		"group":    compactAgentPromptValue(ctx["group"], 0),
		"policy":   compactAgentPromptValue(ctx["policy"], 0),
		"controls": compactAgentPromptValue(ctx["controls"], 0),
		"runtime":  compactAgentPromptValue(ctx["runtime"], 0),
	}
	if words, ok := ctx["wordlists"].(map[string]any); ok {
		// Counts and representative samples are sufficient for a read/recommend
		// conversation. The complete `data` payload is intentionally omitted;
		// explicit wordlist writes are parsed locally and previewed from the
		// resource owner below.
		compact["wordlists"] = map[string]any{
			"counts":  compactAgentPromptValue(words["counts"], 0),
			"samples": compactAgentPromptValue(words["samples"], 0),
		}
	} else {
		compact["wordlists"] = compactAgentPromptValue(ctx["wordlists"], 0)
	}
	raw, _ := json.Marshal(compact)
	if utf8.RuneCount(raw) > agentPromptMaxRunes {
		// This should only be reachable when a future context field grows beyond
		// the per-value/array caps. Keep the request valid and explain the loss of
		// detail to the model instead of returning a validation error to the UI.
		fallback := map[string]any{
			"group":     compact["group"],
			"wordlists": compact["wordlists"],
			"notice":    "部分上下文因安全长度限制已省略，请仅依据当前字段回答",
		}
		raw, _ = json.Marshal(fallback)
	}
	return "你是 8099 群管控制台的受控 Agent。只分析当前群组并生成受控配置建议，绝不能执行命令、读取或输出令牌、密钥、文件路径或任意代码。必须返回 JSON：{\"message\":\"简短说明\",\"intent\":\"read|propose|recommend\",\"actions\":[{\"tool\":\"group_policy_patch|group_controls_patch|group_messages_patch|wordlist_patch\",\"chat_id\":\"当前群ID\",\"changes\":{},\"template\":\"可选\",\"reason\":\"原因\"}],\"suggested_questions\":[\"可选问题\"]}。所有发布都必须由管理员确认。当前上下文：" + string(raw)
}

// compactAgentPromptValue normalizes provider context through JSON so the
// helper handles typed snapshots (for example []common.WordlistEntry) and
// then applies the same depth, string and array limits to every future field.
func compactAgentPromptValue(value any, depth int) any {
	if value == nil {
		return nil
	}
	if depth > agentPromptMaxDepth {
		return "（上下文层级已省略）"
	}
	switch current := value.(type) {
	case string:
		if utf8.RuneCountInString(current) <= agentPromptValueMaxRunes {
			return current
		}
		return string([]rune(current)[:agentPromptValueMaxRunes]) + "…"
	case bool, float32, float64, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, json.Number:
		return current
	case map[string]any:
		keys := make([]string, 0, len(current))
		for key := range current {
			// Raw data blobs are not needed by the model and are a common source
			// of unbounded prompt growth. The owner still returns them to the UI.
			if key == "data" {
				continue
			}
			keys = append(keys, key)
		}
		sort.Strings(keys)
		limit := len(keys)
		if limit > agentPromptMapMaxKeys {
			limit = agentPromptMapMaxKeys
		}
		out := make(map[string]any, limit+1)
		for _, key := range keys[:limit] {
			out[key] = compactAgentPromptValue(current[key], depth+1)
		}
		if len(keys) > limit {
			out["__truncated_fields__"] = fmt.Sprintf("另有 %d 个字段已省略", len(keys)-limit)
		}
		return out
	case []any:
		limit := len(current)
		if limit > agentPromptArrayMaxItems {
			limit = agentPromptArrayMaxItems
		}
		out := make([]any, 0, limit+1)
		for _, item := range current[:limit] {
			out = append(out, compactAgentPromptValue(item, depth+1))
		}
		if len(current) > limit {
			out = append(out, fmt.Sprintf("（另有 %d 项已省略）", len(current)-limit))
		}
		return out
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			return "（字段无法序列化）"
		}
		var normalized any
		if err := json.Unmarshal(raw, &normalized); err != nil {
			return "（字段无法读取）"
		}
		return compactAgentPromptValue(normalized, depth)
	}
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
