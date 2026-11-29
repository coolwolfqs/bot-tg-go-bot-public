package controlapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"tg-go-bot/internal/admin"
	"tg-go-bot/internal/agent"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/model"
	"tg-go-bot/internal/risk"
	"tg-go-bot/internal/whitelist"
)

type Server struct {
	token          string
	plansMu        sync.Mutex
	plans          map[string]ChangeSet
	plansPath      string
	agentPlansMu   sync.Mutex
	agentPlans     map[string]AgentPlan
	agentPlansPath string
	http           *http.Server
}

func New(addr, token string) *Server {
	s := &Server{token: token, plans: map[string]ChangeSet{}, plansPath: changeSetPath(), agentPlans: map[string]AgentPlan{}, agentPlansPath: agentPlansPath()}
	s.loadPlans()
	s.loadAgentPlans()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /control/v1/health", s.auth(s.health))
	mux.HandleFunc("GET /control/v1/config", s.auth(s.config))
	mux.HandleFunc("GET /control/v1/resources", s.auth(s.resources))
	mux.HandleFunc("GET /control/v1/runtime", s.auth(s.runtimeProfile))
	mux.HandleFunc("GET /control/v1/metrics", s.auth(s.metrics))
	mux.HandleFunc("GET /control/v1/moderation/eval-summary", s.auth(s.evalSummary))
	mux.HandleFunc("GET /control/v1/moderation/history-trend", s.auth(s.historyTrendGet))
	mux.HandleFunc("GET /control/v1/groups/discover", s.auth(s.groupsDiscover))
	mux.HandleFunc("GET /control/v1/calibration/cycles", s.auth(s.calibrationCyclesGet))
	mux.HandleFunc("POST /control/v1/calibration/cycles", s.auth(s.calibrationCyclesCreate))
	mux.HandleFunc("GET /control/v1/calibration/samples", s.auth(s.calibrationSamplesGet))
	mux.HandleFunc("POST /control/v1/calibration/samples/{sampleId}/label", s.auth(s.calibrationSampleLabelPost))
	mux.HandleFunc("GET /control/v1/calibration/report", s.auth(s.calibrationReportGet))
	mux.HandleFunc("POST /control/v1/calibration/replay", s.auth(s.calibrationReplayPost))
	mux.HandleFunc("GET /control/v1/policy/presets", s.auth(s.policyPresetsGet))
	mux.HandleFunc("GET /control/v1/policy/snapshots", s.auth(s.policySnapshotsGet))
	mux.HandleFunc("POST /control/v1/policy/canary/apply", s.auth(s.policyCanaryApplyPost))
	mux.HandleFunc("POST /control/v1/policy/snapshots/{id}/rollback", s.auth(s.policySnapshotRollbackPost))
	mux.HandleFunc("GET /control/v1/alerts/channels", s.auth(s.alertChannelsGet))
	mux.HandleFunc("PUT /control/v1/alerts/channels", s.auth(s.alertChannelsPut))
	mux.HandleFunc("POST /control/v1/alerts/test", s.auth(s.alertChannelsTestPost))
	mux.HandleFunc("GET /control/v1/capabilities", s.auth(s.capabilities))
	mux.HandleFunc("GET /control/v1/groups/{chatId}/profile", s.auth(s.profile))
	mux.HandleFunc("GET /control/v1/system/profile", s.auth(s.systemProfile))
	mux.HandleFunc("POST /control/v1/config/reload", s.auth(s.reloadConfig))
	mux.HandleFunc("GET /control/v1/models", s.auth(s.models))
	mux.HandleFunc("PATCH /control/v1/models/routes/{id}", s.auth(s.modelRouteUpdate))
	mux.HandleFunc("POST /control/v1/models/channels", s.auth(s.modelChannelCreate))
	mux.HandleFunc("PATCH /control/v1/models/channels/{id}", s.auth(s.modelChannelUpdate))
	mux.HandleFunc("DELETE /control/v1/models/channels/{id}", s.auth(s.modelChannelDelete))
	mux.HandleFunc("PUT /control/v1/models/channels/{id}/secret", s.auth(s.modelChannelSecret))
	mux.HandleFunc("POST /control/v1/models/channels/{id}/discover", s.auth(s.modelChannelDiscover))
	mux.HandleFunc("POST /control/v1/models/channels/{id}/test", s.auth(s.modelChannelTest))
	mux.HandleFunc("POST /control/v1/models/harnesses", s.auth(s.modelHarnessCreate))
	mux.HandleFunc("PATCH /control/v1/models/harnesses/{id}", s.auth(s.modelHarnessUpdate))
	mux.HandleFunc("PATCH /control/v1/models/harnesses/{id}/model", s.auth(s.modelHarnessModelUpdate))
	mux.HandleFunc("POST /control/v1/models/harnesses/{id}/test", s.auth(s.modelHarnessTest))
	mux.HandleFunc("DELETE /control/v1/models/harnesses/{id}", s.auth(s.modelHarnessDelete))
	mux.HandleFunc("GET /control/v1/agent/services", s.auth(s.agentServices))
	mux.HandleFunc("PATCH /control/v1/agent/services/{id}/model", s.auth(s.modelHarnessModelUpdate))
	mux.HandleFunc("GET /control/v1/agent/policy", s.auth(s.agentPolicy))
	mux.HandleFunc("PATCH /control/v1/agent/policy", s.auth(s.agentPolicyUpdate))
	mux.HandleFunc("POST /control/v1/agent/complete", s.auth(s.agentComplete))
	mux.HandleFunc("GET /control/v1/agent/capabilities", s.auth(s.agentCapabilities))
	mux.HandleFunc("GET /control/v1/reconciliation/appeals/{userId}", s.auth(s.reconciliationAppealGet))
	mux.HandleFunc("POST /control/v1/reconciliation/appeals/{userId}", s.auth(s.reconciliationAppealPost))
	mux.HandleFunc("POST /control/v1/agent/chat", s.auth(s.agentChat))
	mux.HandleFunc("GET /control/v1/agent/plans/{id}", s.auth(s.agentGetPlan))
	mux.HandleFunc("POST /control/v1/agent/plans/{id}/approve", s.auth(s.agentApprovePlan))
	mux.HandleFunc("POST /control/v1/agent/plans/{id}/reject", s.auth(s.agentRejectPlan))
	mux.HandleFunc("GET /control/v1/agent/history", s.auth(s.agentHistory))
	mux.HandleFunc("POST /control/v1/agent/recommend", s.auth(s.agentRecommend))
	mux.HandleFunc("GET /control/v1/agent/profiles", s.auth(s.agentProfiles))
	mux.HandleFunc("POST /control/v1/agent/profiles", s.auth(s.agentProfileCreate))
	mux.HandleFunc("PATCH /control/v1/agent/profiles/{id}", s.auth(s.agentProfileUpdate))
	mux.HandleFunc("DELETE /control/v1/agent/profiles/{id}", s.auth(s.agentProfileDelete))
	mux.HandleFunc("GET /control/v1/agent/scenarios", s.auth(s.agentScenarios))
	mux.HandleFunc("POST /control/v1/agent/scenarios", s.auth(s.agentScenarioCreate))
	mux.HandleFunc("PATCH /control/v1/agent/scenarios/{id}", s.auth(s.agentScenarioUpdate))
	mux.HandleFunc("DELETE /control/v1/agent/scenarios/{id}", s.auth(s.agentScenarioDelete))
	mux.HandleFunc("POST /control/v1/change-sets", s.auth(s.createChangeSet))
	mux.HandleFunc("GET /control/v1/change-sets/{id}", s.auth(s.getChangeSet))
	mux.HandleFunc("POST /control/v1/change-sets/{id}/publish", s.auth(s.publishChangeSet))
	mux.HandleFunc("POST /control/v1/change-sets/{id}/reject", s.auth(s.rejectChangeSet))
	// Agent completion can use a configured 120s provider timeout and may
	// perform a bounded fallback. Keep the control surface open long enough
	// for that single runtime request; all other endpoints remain fast.
	s.http = &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 135 * time.Second}
	return s
}

func (s *Server) runtimeProfile(w http.ResponseWriter, r *http.Request) {
	write(w, 200, envelope(collectRuntimeProfile(), common.GetBotSettings().Version))
}

func (s *Server) Start() error {
	host, _, err := net.SplitHostPort(s.http.Addr)
	if err != nil {
		return err
	}
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return fmt.Errorf("control API must bind loopback, got %s", host)
	}
	if s.token == "" && os.Getenv("ALLOW_INSECURE_CONTROL_API") != "1" {
		return fmt.Errorf("control API token is required; set CONTROL_API_TOKEN or explicitly allow insecure local mode")
	}
	ln, err := net.Listen("tcp", s.http.Addr)
	if err != nil {
		return err
	}
	go func() {
		if err := s.http.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[control-api] 服务异常: %v", err)
		}
	}()
	log.Printf("[control-api] 本地接口监听 %s", s.http.Addr)
	return nil
}
func (s *Server) Shutdown(ctx context.Context) error { return s.http.Shutdown(ctx) }
func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.token != "" && r.Header.Get("Authorization") != "Bearer "+s.token {
			write(w, 401, map[string]any{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}
func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func envelope(data any, version int64) map[string]any {
	return map[string]any{"schemaVersion": 1, "resourceVersion": version, "data": data, "warnings": []string{}}
}
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	write(w, 200, envelope(healthSnapshot(), common.GetBotSettings().Version))
}

func (s *Server) config(w http.ResponseWriter, r *http.Request) {
	cfg := common.GetConfig()
	if cfg == nil {
		write(w, http.StatusServiceUnavailable, map[string]any{"error": "配置尚未初始化"})
		return
	}
	p := ConfigProfile{Version: common.ConfigVersion(), ManagedGroups: append([]common.GroupEntry(nil), cfg.ManagedGroups...), OwnerID: cfg.OwnerID}
	write(w, http.StatusOK, envelope(p, p.Version))
}

func (s *Server) resources(w http.ResponseWriter, r *http.Request) {
	p := buildResourceCatalog()
	write(w, http.StatusOK, envelope(p, p.ResourceVersion))
}

func changeSetPath() string {
	if p := strings.TrimSpace(os.Getenv("CHANGESET_PATH")); p != "" {
		return p
	}
	return "/opt/tg-unban-bot/change-sets.json"
}

func (s *Server) loadPlans() {
	raw, err := os.ReadFile(s.plansPath)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		log.Printf("[control-api] 读取 ChangeSet 持久化文件失败: %v", err)
		return
	}
	var plans map[string]ChangeSet
	if err := json.Unmarshal(raw, &plans); err != nil {
		log.Printf("[control-api] 解析 ChangeSet 持久化文件失败: %v", err)
		return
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
			plan.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
			plans[id] = plan
			changed = true
		}
		// A process crash can happen after the durable claim and before the
		// resource transaction finishes. Never silently replay such a plan:
		// the resource versions must be checked by an operator/reconciler first.
		if plan.Status == "publishing" {
			plan.Status = "recovery_required"
			plan.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
			plan.Error = "发布过程异常中断，需核对资源版本后人工恢复"
			plans[id] = plan
			changed = true
		}
	}
	if plans == nil {
		plans = map[string]ChangeSet{}
	}
	if removed := pruneChangeSets(plans, time.Now()); removed > 0 {
		log.Printf("[control-api] 已淘汰 %d 条过期/超量 ChangeSet（保留 %d 条）", removed, len(plans))
		changed = true
	}
	s.plans = plans
	if changed {
		if err := s.persistPlansLocked(); err != nil {
			log.Printf("[control-api] 修复 ChangeSet 状态失败: %v", err)
		}
	}
}

// persistPlansLocked 使用独立的 0600 文件保存审批计划。调用方必须持有
// plansMu，只有持久化成功后才向外返回“已创建/已拒绝/已发布”。
func (s *Server) persistPlansLocked() error {
	if strings.TrimSpace(s.plansPath) == "" {
		return fmt.Errorf("ChangeSet 持久化路径为空")
	}
	// 保存前淘汰终态/超量计划：既限制磁盘与内存增长，也避免每次保存都
	// 重新序列化全部历史（O(n) 写放大）。
	if removed := pruneChangeSets(s.plans, time.Now()); removed > 0 {
		log.Printf("[control-api] 保存前淘汰 %d 条过期/超量 ChangeSet（保留 %d 条）", removed, len(s.plans))
	}
	raw, err := json.MarshalIndent(s.plans, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.plansPath), 0700); err != nil {
		return err
	}
	return common.AtomicWriteFile(s.plansPath, raw, 0600)
}
func (s *Server) capabilities(w http.ResponseWriter, r *http.Request) {
	write(w, 200, envelope(map[string]any{"modules": Modules(), "rules": Rules(), "scoring": risk.DefaultPolicy(), "scoringRules": scoringRules(), "resources": buildResourceCatalog(), "changeSet": map[string]any{"confirmationRequired": true, "ttlSeconds": 600, "optimisticLock": "resourceVersion", "recoveryStatus": "recovery_required"}, "reconciliation": map[string]any{"read": "GET /control/v1/reconciliation/appeals/{userId}", "apply": "POST /control/v1/reconciliation/appeals/{userId}", "scope": "exact managed chat only", "confirmation": "confirm=true"}}, common.GetBotSettings().Version))
}

func buildProfile(chatID int64) (GroupProfile, bool) {
	if !common.IsManagedGroup(chatID) {
		return GroupProfile{}, false
	}
	s := common.GetBotSettings()
	p := GroupProfile{Identity: common.GroupEntry{ID: chatID, Name: common.GetGroupName(chatID)}, ModerationEnabled: common.IsModerationEnabled(chatID), NoBan: common.IsNoBanGroup(chatID), Policy: s, PolicyBinding: s.Groups[strconv.FormatInt(chatID, 10)]}
	if p.PolicyBinding.Template == "" {
		p.PolicyBinding = common.GroupPolicy{Template: "standard", Overrides: map[string]any{}}
	}
	p.Policy = common.GetEffectiveSettings(chatID)
	a := admin.GetGroupProfile(chatID)
	p.Protection.Captcha, p.Protection.Antiflood, p.Protection.Welcome, p.Protection.Goodbye = a.Captcha, a.Antiflood, a.Welcome, a.Goodbye
	p.SystemMessageCleanup = admin.GetSystemMessageCleanupStatus(chatID)
	p.ContentManagement.Rules, p.ContentManagement.Filters, p.ContentManagement.Locks = a.Rules, a.Filters, a.Locks
	p.Metadata.SchemaVersion, p.Metadata.ResourceVersion = 1, s.Version
	return p, true
}
func (s *Server) profile(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("chatId"), 10, 64)
	if err != nil {
		write(w, 400, map[string]any{"error": "invalid chatId"})
		return
	}
	p, ok := buildProfile(id)
	if !ok {
		write(w, 404, map[string]any{"error": "group not found"})
		return
	}
	write(w, 200, envelope(p, p.Metadata.ResourceVersion))
}
func buildSystemProfile() SystemProfile {
	s := common.GetBotSettings()
	states := make(map[string]bool)
	for _, chatID := range common.GetManagedGroupIDs() {
		states[strconv.FormatInt(chatID, 10)] = common.IsModerationEnabled(chatID)
	}
	p := SystemProfile{Settings: s, Whitelist: whitelist.Snapshot(), GroupStates: states, NoBanGroups: []int64{}, Modules: Modules(), Rules: Rules(), Scoring: risk.DefaultPolicy(), ScoringRules: scoringRules(), Agent: agent.PublicProfile(), AgentProfiles: agent.PublicAgentProfiles(), AgentScenarios: agent.PublicAgentScenarios(), Models: model.PublicProfile(), ResourceVersions: resourceVersions()}
	for _, chatID := range common.GetManagedGroupIDs() {
		if common.IsNoBanGroup(chatID) {
			p.NoBanGroups = append(p.NoBanGroups, chatID)
		}
	}
	sort.Slice(p.NoBanGroups, func(i, j int) bool { return p.NoBanGroups[i] < p.NoBanGroups[j] })
	if wl := common.LoadWordlistsFile(); wl != nil {
		p.Wordlists = *wl
	}
	p.Metadata.SchemaVersion, p.Metadata.ResourceVersion = 1, s.Version
	return p
}

type agentPolicyRequest struct {
	ExpectedVersion int64        `json:"expectedVersion"`
	Policy          agent.Policy `json:"policy"`
}

type agentCompletionRequest struct {
	ScenarioID     string               `json:"scenarioId"`
	ServiceID      string               `json:"serviceId"`
	ProfileID      string               `json:"profileId"`
	RuntimeContext agent.RuntimeContext `json:"runtimeContext"`
	Messages       []agent.Message      `json:"messages"`
	MaxTokens      int                  `json:"maxTokens"`
	Temperature    *float64             `json:"temperature"`
}

type agentProfileRequest struct {
	ExpectedVersion int64                   `json:"expectedVersion"`
	Profile         agent.AgentProfileInput `json:"profile"`
}

func (s *Server) agentProfiles(w http.ResponseWriter, r *http.Request) {
	p := agent.PublicAgentProfiles()
	write(w, 200, envelope(p, p.Version))
}

type agentScenarioRequest struct {
	ExpectedVersion int64                    `json:"expectedVersion"`
	Scenario        agent.AgentScenarioInput `json:"scenario"`
}

func (s *Server) agentScenarios(w http.ResponseWriter, r *http.Request) {
	p := agent.PublicAgentScenarios()
	write(w, 200, envelope(p, p.Version))
}

func (s *Server) agentScenarioCreate(w http.ResponseWriter, r *http.Request) {
	var req agentScenarioRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.ExpectedVersion <= 0 {
		write(w, 422, map[string]any{"error": "invalid Agent scenario request"})
		return
	}
	p, err := agent.UpsertAgentScenario(req.ExpectedVersion, req.Scenario)
	if err != nil {
		writeAgentError(w, err)
		return
	}
	write(w, 201, envelope(p, p.Version))
}

func (s *Server) agentScenarioUpdate(w http.ResponseWriter, r *http.Request) {
	var req agentScenarioRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.ExpectedVersion <= 0 {
		write(w, 422, map[string]any{"error": "invalid Agent scenario request"})
		return
	}
	req.Scenario.ID = strings.TrimSpace(r.PathValue("id"))
	p, err := agent.UpsertAgentScenario(req.ExpectedVersion, req.Scenario)
	if err != nil {
		writeAgentError(w, err)
		return
	}
	write(w, 200, envelope(p, p.Version))
}

func (s *Server) agentScenarioDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ExpectedVersion int64 `json:"expectedVersion"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.ExpectedVersion <= 0 {
		write(w, 422, map[string]any{"error": "invalid Agent scenario request"})
		return
	}
	p, err := agent.DeleteAgentScenario(req.ExpectedVersion, r.PathValue("id"))
	if err != nil {
		writeAgentError(w, err)
		return
	}
	write(w, 200, envelope(p, p.Version))
}

func (s *Server) agentProfileCreate(w http.ResponseWriter, r *http.Request) {
	var req agentProfileRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.ExpectedVersion <= 0 {
		write(w, 422, map[string]any{"error": "invalid Agent profile request"})
		return
	}
	p, err := agent.UpsertAgentProfile(req.ExpectedVersion, req.Profile)
	if err != nil {
		writeAgentError(w, err)
		return
	}
	write(w, 201, envelope(p, p.Version))
}

func (s *Server) agentProfileUpdate(w http.ResponseWriter, r *http.Request) {
	var req agentProfileRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.ExpectedVersion <= 0 {
		write(w, 422, map[string]any{"error": "invalid Agent profile request"})
		return
	}
	req.Profile.ID = strings.TrimSpace(r.PathValue("id"))
	p, err := agent.UpsertAgentProfile(req.ExpectedVersion, req.Profile)
	if err != nil {
		writeAgentError(w, err)
		return
	}
	write(w, 200, envelope(p, p.Version))
}

func (s *Server) agentProfileDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ExpectedVersion int64 `json:"expectedVersion"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.ExpectedVersion <= 0 {
		write(w, 422, map[string]any{"error": "invalid Agent profile request"})
		return
	}
	p, err := agent.DeleteAgentProfile(req.ExpectedVersion, r.PathValue("id"))
	if err != nil {
		writeAgentError(w, err)
		return
	}
	write(w, 200, envelope(p, p.Version))
}

type modelChannelRequest struct {
	ExpectedVersion int64              `json:"expectedVersion"`
	Channel         model.ChannelInput `json:"channel"`
}

type modelRouteRequest struct {
	ExpectedVersion int64            `json:"expectedVersion"`
	Route           model.RouteInput `json:"route"`
}

type modelSecretRequest struct {
	ExpectedVersion int64  `json:"expectedVersion"`
	APIKey          string `json:"apiKey"`
}

type modelHarnessRequest struct {
	ExpectedVersion int64              `json:"expectedVersion"`
	Harness         model.HarnessInput `json:"harness"`
}

type modelHarnessSelectionRequest struct {
	ExpectedVersion int64                       `json:"expectedVersion"`
	Selection       model.HarnessModelSelection `json:"selection"`
}

func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	p := model.PublicProfile()
	write(w, 200, envelope(p, p.Version))
}

func (s *Server) modelRouteUpdate(w http.ResponseWriter, r *http.Request) {
	var req modelRouteRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.ExpectedVersion <= 0 {
		write(w, 422, map[string]any{"error": "invalid model route request"})
		return
	}
	req.Route.ID = strings.TrimSpace(r.PathValue("id"))
	p, err := model.UpsertRoute(req.ExpectedVersion, req.Route)
	if err != nil {
		writeModelError(w, err)
		return
	}
	write(w, 200, envelope(p, p.Version))
}

func (s *Server) modelHarnessCreate(w http.ResponseWriter, r *http.Request) {
	var req modelHarnessRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.ExpectedVersion <= 0 {
		write(w, 422, map[string]any{"error": "invalid model Harness request"})
		return
	}
	p, err := model.UpsertHarness(req.ExpectedVersion, req.Harness)
	if err != nil {
		writeModelError(w, err)
		return
	}
	write(w, 201, envelope(p, p.Version))
}

func (s *Server) modelHarnessUpdate(w http.ResponseWriter, r *http.Request) {
	var req modelHarnessRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.ExpectedVersion <= 0 {
		write(w, 422, map[string]any{"error": "invalid model Harness request"})
		return
	}
	req.Harness.ID = strings.TrimSpace(r.PathValue("id"))
	p, err := model.UpsertHarness(req.ExpectedVersion, req.Harness)
	if err != nil {
		writeModelError(w, err)
		return
	}
	write(w, 200, envelope(p, p.Version))
}

func (s *Server) modelHarnessModelUpdate(w http.ResponseWriter, r *http.Request) {
	var req modelHarnessSelectionRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.ExpectedVersion <= 0 {
		write(w, 422, map[string]any{"error": "invalid Agent model selection request"})
		return
	}
	p, err := model.SelectHarnessModel(req.ExpectedVersion, r.PathValue("id"), req.Selection)
	if err != nil {
		writeModelError(w, err)
		return
	}
	write(w, 200, envelope(p, p.Version))
}

func (s *Server) modelHarnessTest(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		write(w, 422, map[string]any{"error": "能力 ID 不能为空"})
		return
	}
	if _, ok := model.GetHarness(id); !ok {
		write(w, 404, map[string]any{"error": "指定的 AI 能力不存在"})
		return
	}
	var req struct {
		Message string `json:"message"`
		Compare *struct {
			ChannelID string `json:"channelId"`
			ModelID   string `json:"modelId"`
		} `json:"compare,omitempty"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 32*1024)).Decode(&req)
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		if id == "ban-judgement" {
			msg = "加V免费领福利，日入过千，详情看简介"
		} else {
			msg = "你好，请用一句话介绍你的职责。"
		}
	}
	if utf8.RuneCountInString(msg) > 2000 {
		write(w, 422, map[string]any{"error": "试跑输入不能超过 2000 字"})
		return
	}

	var (
		wg            sync.WaitGroup
		primaryRes    model.CompletionResult
		primaryErr    error
		primaryMs     int64
		compareOut    map[string]any
		hasCompareReq = req.Compare != nil && strings.TrimSpace(req.Compare.ChannelID) != "" && strings.TrimSpace(req.Compare.ModelID) != ""
	)

	wg.Add(1)
	go func() {
		defer wg.Done()
		started := time.Now()
		primaryRes, primaryErr = model.Complete(r.Context(), model.CompletionRequest{
			HarnessID: id,
			Messages:  []model.Message{{Role: "user", Content: msg}},
		})
		primaryMs = time.Since(started).Milliseconds()
	}()

	if hasCompareReq {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cCh := strings.TrimSpace(req.Compare.ChannelID)
			cMod := strings.TrimSpace(req.Compare.ModelID)
			started := time.Now()
			res, err := model.Complete(r.Context(), model.CompletionRequest{
				HarnessID: id,
				ChannelID: cCh,
				ModelID:   cMod,
				Messages:  []model.Message{{Role: "user", Content: msg}},
			})
			ms := time.Since(started).Milliseconds()
			if err != nil {
				compareOut = map[string]any{
					"ok":        false,
					"channelId": cCh,
					"modelId":   cMod,
					"latencyMs": ms,
					"error":     err.Error(),
				}
				return
			}
			compareOut = map[string]any{
				"ok":        true,
				"channelId": res.ChannelID,
				"modelId":   res.ModelID,
				"latencyMs": ms,
				"output":    strings.TrimSpace(res.Content),
			}
		}()
	}

	wg.Wait()
	if primaryErr != nil {
		var busyErr *model.BusyError
		if errors.As(primaryErr, &busyErr) {
			write(w, http.StatusTooManyRequests, map[string]any{"error": busyErr.Error()})
			return
		}
		writeModelError(w, primaryErr)
		return
	}
	payload := map[string]any{
		"ok":        true,
		"harnessId": id,
		"channelId": primaryRes.ChannelID,
		"modelId":   primaryRes.ModelID,
		"fallback":  primaryRes.Fallback,
		"latencyMs": primaryMs,
		"output":    strings.TrimSpace(primaryRes.Content),
	}
	if compareOut != nil {
		payload["compare"] = compareOut
	}
	write(w, 200, envelope(payload, model.PublicProfile().Version))
}

func (s *Server) modelHarnessDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ExpectedVersion int64 `json:"expectedVersion"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.ExpectedVersion <= 0 {
		write(w, 422, map[string]any{"error": "invalid model Harness request"})
		return
	}
	p, err := model.DeleteHarness(req.ExpectedVersion, r.PathValue("id"))
	if err != nil {
		writeModelError(w, err)
		return
	}
	write(w, 200, envelope(p, p.Version))
}

func (s *Server) modelChannelCreate(w http.ResponseWriter, r *http.Request) {
	var req modelChannelRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.ExpectedVersion <= 0 {
		write(w, 422, map[string]any{"error": "invalid model channel request"})
		return
	}
	p, err := model.UpsertChannel(req.ExpectedVersion, req.Channel)
	if err != nil {
		writeModelError(w, err)
		return
	}
	write(w, 201, envelope(p, p.Version))
}

func (s *Server) modelChannelUpdate(w http.ResponseWriter, r *http.Request) {
	var req modelChannelRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.ExpectedVersion <= 0 {
		write(w, 422, map[string]any{"error": "invalid model channel request"})
		return
	}
	req.Channel.ID = strings.TrimSpace(r.PathValue("id"))
	p, err := model.UpsertChannel(req.ExpectedVersion, req.Channel)
	if err != nil {
		writeModelError(w, err)
		return
	}
	write(w, 200, envelope(p, p.Version))
}

func (s *Server) modelChannelDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ExpectedVersion int64 `json:"expectedVersion"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.ExpectedVersion <= 0 {
		write(w, 422, map[string]any{"error": "invalid model channel request"})
		return
	}
	p, err := model.DeleteChannel(req.ExpectedVersion, r.PathValue("id"))
	if err != nil {
		writeModelError(w, err)
		return
	}
	write(w, 200, envelope(p, p.Version))
}

func (s *Server) modelChannelSecret(w http.ResponseWriter, r *http.Request) {
	var req modelSecretRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 32*1024)).Decode(&req) != nil || req.ExpectedVersion <= 0 {
		write(w, 422, map[string]any{"error": "invalid model secret request"})
		return
	}
	p, err := model.SetSecret(req.ExpectedVersion, r.PathValue("id"), req.APIKey)
	if err != nil {
		writeModelError(w, err)
		return
	}
	write(w, 200, envelope(p, p.Version))
}

func (s *Server) modelChannelDiscover(w http.ResponseWriter, r *http.Request) {
	p, err := model.Discover(r.Context(), r.PathValue("id"))
	if err != nil {
		writeModelError(w, err)
		return
	}
	write(w, 200, envelope(p, p.Version))
}

func (s *Server) modelChannelTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		APIKey string `json:"apiKey"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 32*1024)).Decode(&req)
	result, err := model.TestChannel(r.Context(), r.PathValue("id"), req.APIKey)
	if err != nil {
		writeModelError(w, err)
		return
	}
	write(w, 200, envelope(result, model.PublicProfile().Version))
}

func writeModelError(w http.ResponseWriter, err error) {
	status := 422
	if strings.Contains(err.Error(), "resource version conflict") {
		status = 409
	} else if strings.Contains(err.Error(), "上游") || strings.Contains(err.Error(), "目录") || strings.Contains(err.Error(), "超时") || strings.Contains(err.Error(), "模型对话测试失败") || strings.Contains(err.Error(), "模型响应") {
		status = 502
	}
	write(w, status, map[string]any{"error": err.Error()})
}

func (s *Server) agentServices(w http.ResponseWriter, r *http.Request) {
	p := agent.PublicProfile()
	write(w, 200, envelope(p, p.Version))
}

func (s *Server) agentPolicy(w http.ResponseWriter, r *http.Request) {
	p := agent.PublicProfile()
	write(w, 200, envelope(map[string]any{"policy": p.Policy}, p.Version))
}

func (s *Server) agentPolicyUpdate(w http.ResponseWriter, r *http.Request) {
	var req agentPolicyRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.ExpectedVersion <= 0 {
		write(w, 422, map[string]any{"error": "invalid Agent policy request"})
		return
	}
	p, err := agent.UpdatePolicy(req.ExpectedVersion, req.Policy)
	if err != nil {
		writeAgentError(w, err)
		return
	}
	write(w, 200, envelope(p, p.Version))
}

func (s *Server) agentComplete(w http.ResponseWriter, r *http.Request) {
	// Bound the adapter body independently of the global JSON middleware so a
	// malformed console request cannot turn into an unbounded provider payload.
	r.Body = http.MaxBytesReader(w, r.Body, 512*1024)
	var req agentCompletionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		write(w, 422, map[string]any{"error": "invalid Agent completion request"})
		return
	}
	completion := agent.CompletionRequest{ScenarioID: strings.TrimSpace(req.ScenarioID), ProfileID: strings.TrimSpace(req.ProfileID), ServiceID: strings.TrimSpace(req.ServiceID), RuntimeContext: req.RuntimeContext, Messages: req.Messages, MaxTokens: req.MaxTokens, Temperature: req.Temperature}
	if err := agent.ValidateCompletionRequest(completion); err != nil {
		write(w, 422, map[string]any{"error": err.Error()})
		return
	}
	result, err := agent.Complete(r.Context(), completion)
	if err != nil {
		var busyErr *model.BusyError
		if errors.As(err, &busyErr) {
			write(w, http.StatusTooManyRequests, map[string]any{"error": busyErr.Error(), "code": "model_runtime_busy", "retryable": true})
			return
		}
		var requestErr *agent.CompletionRequestError
		if errors.As(err, &requestErr) {
			write(w, 422, map[string]any{"error": requestErr.Error()})
			return
		}
		// CompletionError is deliberately sanitized by the Agent package; do
		// not relay provider bodies or credentials through this API.
		write(w, 502, map[string]any{"error": err.Error(), "code": "agent_completion_failed"})
		return
	}
	write(w, 200, envelope(map[string]any{
		"scenarioId": result.ScenarioID,
		"serviceId":  result.ServiceID,
		"model":      result.Model,
		"content":    result.Content,
		"fallback":   result.Fallback,
	}, agent.PublicAgentScenarios().Version))
}

func writeAgentError(w http.ResponseWriter, err error) {
	status := 422
	var failure *changeSetApplyError
	if errors.As(err, &failure) && failure.Status > 0 {
		status = failure.Status
	}
	if strings.Contains(err.Error(), "resource version conflict") {
		status = 409
	}
	write(w, status, map[string]any{"error": err.Error()})
}
func (s *Server) systemProfile(w http.ResponseWriter, r *http.Request) {
	p := buildSystemProfile()
	write(w, 200, envelope(p, p.Metadata.ResourceVersion))
}

// reloadConfig applies the shared config.json after the 8099 console updates
// the managed-group list. The file remains the durable source of truth, while
// this endpoint closes the old gap where the bot kept a stale in-memory list
// until a restart or the /reload group command.
func (s *Server) reloadConfig(w http.ResponseWriter, r *http.Request) {
	path := common.GetConfigPath()
	if path == "" {
		write(w, 500, map[string]any{"error": "机器人配置路径未初始化"})
		return
	}
	cfg, err := common.LoadJSONConfig(path)
	if err != nil {
		write(w, 422, map[string]any{"error": err.Error()})
		return
	}
	common.SetConfig(cfg)
	common.InitForAllGroups(cfg.ManagedGroups)
	log.Printf("[配置] Control API 重载完成: %d 个托管群", len(cfg.ManagedGroups))
	write(w, 200, envelope(map[string]any{"ok": true, "groupCount": len(cfg.ManagedGroups)}, common.GetBotSettings().Version))
}
func id() string { b := make([]byte, 16); _, _ = rand.Read(b); return hex.EncodeToString(b) }
func (s *Server) createChangeSet(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 512*1024)
	var req ChangeSetRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || (req.Scope != "group" && req.Scope != "system") || (req.Scope == "group" && !common.IsManagedGroup(req.TargetID)) || req.ExpectedVersion <= 0 || len(req.Patch) == 0 {
		write(w, 422, map[string]any{"error": "invalid change set"})
		return
	}
	req.Resource = changeResource(req)
	if req.Actor == "" {
		req.Actor = "control-api"
	}
	if !validChangeResource(req.Scope, req.Resource) {
		write(w, 422, map[string]any{"error": "ChangeSet resource invalid"})
		return
	}
	if req.Scope == "group" && req.Resource != "bot-settings" {
		write(w, 422, map[string]any{"error": "group ChangeSet resource invalid"})
		return
	}
	var parsedPatch systemPatch
	if req.Scope == "system" && json.Unmarshal(req.Patch, &parsedPatch) != nil {
		write(w, 422, map[string]any{"error": "invalid system patch"})
		return
	}
	if req.Scope == "system" {
		validPatch := false
		switch req.Resource {
		case "managed-groups":
			validPatch = parsedPatch.ManagedGroups != nil && parsedPatch.Settings == nil && parsedPatch.Wordlists == nil && parsedPatch.Whitelist == nil && parsedPatch.GroupStates == nil
		case "group-state":
			validPatch = parsedPatch.GroupStates != nil && parsedPatch.ManagedGroups == nil && parsedPatch.Settings == nil && parsedPatch.Wordlists == nil && parsedPatch.Whitelist == nil
		case "wordlists":
			validPatch = parsedPatch.Wordlists != nil && parsedPatch.ManagedGroups == nil && parsedPatch.Settings == nil && parsedPatch.Whitelist == nil && parsedPatch.GroupStates == nil
		case "whitelist":
			validPatch = parsedPatch.Whitelist != nil && parsedPatch.ManagedGroups == nil && parsedPatch.Settings == nil && parsedPatch.Wordlists == nil && parsedPatch.GroupStates == nil
		case "bot-settings":
			validPatch = parsedPatch.ManagedGroups == nil
		}
		if !validPatch {
			write(w, 422, map[string]any{"error": "ChangeSet patch 与 resource 不匹配"})
			return
		}
	}
	now := time.Now().UTC()
	risk := "medium"
	if req.Scope == "system" || req.Resource == "managed-groups" || strings.Contains(string(req.Patch), "policyBinding") {
		risk = "high"
	}
	plan := ChangeSet{ID: id(), Status: "pending", Request: req, Risk: risk, CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Format(time.RFC3339Nano), ExpiresAt: now.Add(10 * time.Minute).Format(time.RFC3339Nano)}
	s.plansMu.Lock()
	s.plans[plan.ID] = plan
	if err := s.persistPlansLocked(); err != nil {
		delete(s.plans, plan.ID)
		s.plansMu.Unlock()
		write(w, http.StatusServiceUnavailable, map[string]any{"error": "ChangeSet 持久化失败"})
		return
	}
	s.plansMu.Unlock()
	write(w, 201, envelope(plan, req.ExpectedVersion))
}

func changeResource(req ChangeSetRequest) string {
	if resource := strings.TrimSpace(req.Resource); resource != "" {
		return resource
	}
	if req.Scope == "group" {
		return "bot-settings"
	}
	var patch systemPatch
	if json.Unmarshal(req.Patch, &patch) == nil && patch.ManagedGroups != nil && patch.Settings == nil && patch.Wordlists == nil && patch.Whitelist == nil && patch.GroupStates == nil {
		return "managed-groups"
	}
	return "bot-settings"
}

func validChangeResource(scope, resource string) bool {
	resource = strings.TrimSpace(resource)
	if scope == "group" {
		return resource == "bot-settings"
	}
	switch resource {
	case "bot-settings", "managed-groups", "group-state", "wordlists", "whitelist":
		return true
	default:
		return false
	}
}
func (s *Server) getChangeSet(w http.ResponseWriter, r *http.Request) {
	s.plansMu.Lock()
	p, ok := s.plans[r.PathValue("id")]
	s.plansMu.Unlock()
	if !ok {
		write(w, 404, map[string]any{"error": "change set not found"})
		return
	}
	write(w, 200, envelope(p, p.Request.ExpectedVersion))
}
func (s *Server) rejectChangeSet(w http.ResponseWriter, r *http.Request) {
	s.plansMu.Lock()
	p, ok := s.plans[r.PathValue("id")]
	if !ok {
		s.plansMu.Unlock()
		write(w, 404, map[string]any{"error": "change set not found"})
		return
	}
	if p.Status != "pending" {
		s.plansMu.Unlock()
		write(w, 409, map[string]any{"error": "change set already handled"})
		return
	}
	expires, _ := time.Parse(time.RFC3339Nano, p.ExpiresAt)
	if time.Now().After(expires) {
		s.plansMu.Unlock()
		write(w, 410, map[string]any{"error": "change set expired"})
		return
	}
	p.Status = "rejected"
	p.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	p.Error = ""
	s.plans[p.ID] = p
	if err := s.persistPlansLocked(); err != nil {
		s.plansMu.Unlock()
		write(w, http.StatusServiceUnavailable, map[string]any{"error": "ChangeSet 状态持久化失败"})
		return
	}
	s.plansMu.Unlock()
	write(w, 200, map[string]any{"ok": true})
}

type groupPatch struct {
	PolicyBinding *common.GroupPolicy `json:"policyBinding"`
	Protection    *struct {
		Captcha   *admin.CaptchaConfig   `json:"captcha"`
		Antiflood *admin.AntifloodConfig `json:"antiflood"`
		Welcome   *admin.WelcomeConfig   `json:"welcome"`
		Goodbye   *admin.GoodbyeConfig   `json:"goodbye"`
	} `json:"protection"`
	ContentManagement *struct {
		Rules   *admin.GroupRules   `json:"rules"`
		Filters *[]admin.FilterRule `json:"filters"`
		Locks   *admin.LockConfig   `json:"locks"`
	} `json:"contentManagement"`
}
type systemPatch struct {
	Settings      *common.BotSettings   `json:"settings"`
	Wordlists     *common.WordlistsFile `json:"wordlists"`
	Whitelist     *whitelist.Patch      `json:"whitelist"`
	GroupStates   map[string]bool       `json:"groupStates"`
	ManagedGroups *[]common.GroupEntry  `json:"managedGroups"`
	OwnerID       *int64                `json:"ownerId"`
}

type changeSetApplyResult struct {
	Payload any
	Version int64
}

type changeSetApplyError struct {
	Status int
	Err    error
}

func (e *changeSetApplyError) Error() string { return e.Err.Error() }
func (e *changeSetApplyError) Unwrap() error { return e.Err }

func applyFailure(status int, err error) error {
	if err == nil {
		err = errors.New("ChangeSet 发布失败")
	}
	return &changeSetApplyError{Status: status, Err: err}
}

func resourceErrorStatus(err error) int {
	if err == nil {
		return http.StatusUnprocessableEntity
	}
	if strings.Contains(err.Error(), "resource version conflict") {
		return http.StatusConflict
	}
	if strings.Contains(err.Error(), "写入") || strings.Contains(err.Error(), "持久化") || strings.Contains(err.Error(), "替换") || strings.Contains(err.Error(), "路径") {
		return http.StatusServiceUnavailable
	}
	return http.StatusUnprocessableEntity
}

// claimChangeSet durably marks a plan as publishing before any business
// resource is touched. This closes the old window where a process crash could
// leave a pending plan that would be replayed against unknown state.
func (s *Server) claimChangeSet(id string, confirm bool) (ChangeSet, error) {
	s.plansMu.Lock()
	defer s.plansMu.Unlock()
	p, ok := s.plans[id]
	if !ok {
		return ChangeSet{}, applyFailure(http.StatusNotFound, errors.New("change set not found"))
	}
	if p.Status != "pending" {
		return p, applyFailure(http.StatusConflict, errors.New("change set already handled"))
	}
	expires, _ := time.Parse(time.RFC3339Nano, p.ExpiresAt)
	if time.Now().After(expires) {
		return p, applyFailure(http.StatusGone, errors.New("change set expired"))
	}
	if p.Risk == "high" && !confirm {
		return p, applyFailure(http.StatusPreconditionRequired, errors.New("high risk confirmation required"))
	}
	original := p
	p.Status = "publishing"
	p.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	p.Error = ""
	s.plans[p.ID] = p
	if err := s.persistPlansLocked(); err != nil {
		// No business resource was touched; restoring the in-memory pending state
		// keeps retry behavior consistent with the durable file.
		s.plans[p.ID] = original
		_ = s.persistPlansLocked()
		return original, applyFailure(http.StatusServiceUnavailable, fmt.Errorf("ChangeSet 发布状态持久化失败: %w", err))
	}
	return p, nil
}

func (s *Server) finishChangeSet(id, status, detail string) (ChangeSet, error) {
	s.plansMu.Lock()
	defer s.plansMu.Unlock()
	p, ok := s.plans[id]
	if !ok {
		return ChangeSet{}, errors.New("change set not found")
	}
	p.Status = status
	p.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	p.Error = detail
	s.plans[id] = p
	if err := s.persistPlansLocked(); err != nil {
		return p, err
	}
	return p, nil
}

func (s *Server) publishChangeSet(w http.ResponseWriter, r *http.Request) {
	var confirm struct {
		Confirm bool `json:"confirm"`
	}
	_ = json.NewDecoder(r.Body).Decode(&confirm)
	p, err := s.claimChangeSet(r.PathValue("id"), confirm.Confirm)
	if err != nil {
		failure, ok := err.(*changeSetApplyError)
		if ok {
			write(w, failure.Status, map[string]any{"error": failure.Error()})
			return
		}
		write(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	result, applyErr := s.applyChangeSet(p)
	if applyErr != nil {
		failure, ok := applyErr.(*changeSetApplyError)
		if !ok {
			failure = &changeSetApplyError{Status: resourceErrorStatus(applyErr), Err: applyErr}
		}
		final, persistErr := s.finishChangeSet(p.ID, "failed", failure.Error())
		if persistErr != nil {
			write(w, http.StatusServiceUnavailable, map[string]any{"error": failure.Error(), "statusError": "ChangeSet 失败状态持久化失败", "changeSet": final})
			return
		}
		write(w, failure.Status, map[string]any{"error": failure.Error(), "changeSet": final})
		return
	}

	final, persistErr := s.finishChangeSet(p.ID, "published", "")
	if persistErr != nil {
		write(w, http.StatusServiceUnavailable, map[string]any{"error": "资源已应用，但 ChangeSet 成功状态持久化失败，请核对资源版本", "statusError": persistErr.Error(), "changeSet": final})
		return
	}
	payload, ok := result.Payload.(map[string]any)
	if !ok {
		payload = map[string]any{"ok": true, "result": result.Payload}
	}
	payload["changeSet"] = final
	write(w, http.StatusOK, envelope(payload, result.Version))
}

func (s *Server) applyChangeSet(p ChangeSet) (changeSetApplyResult, error) {
	resource := changeResource(p.Request)
	if resource == "managed-groups" {
		return s.applyManagedGroupsChangeSet(p)
	}
	current := common.GetBotSettings()
	currentVersion := current.Version
	switch resource {
	case "group-state":
		currentVersion = common.GroupStateVersion()
	case "wordlists":
		currentVersion = common.WordlistsVersion()
	case "whitelist":
		currentVersion = whitelist.ResourceVersion()
	}
	if currentVersion != p.Request.ExpectedVersion {
		return changeSetApplyResult{}, applyFailure(http.StatusConflict, fmt.Errorf("resource version conflict: current=%d expected=%d", currentVersion, p.Request.ExpectedVersion))
	}
	if p.Request.Scope == "system" {
		return s.applySystemChangeSet(p, current)
	}
	return s.applyGroupChangeSet(p, current)
}

func (s *Server) applyGroupChangeSet(p ChangeSet, current common.BotSettings) (changeSetApplyResult, error) {
	var patch groupPatch
	if json.Unmarshal(p.Request.Patch, &patch) != nil {
		return changeSetApplyResult{}, applyFailure(http.StatusUnprocessableEntity, errors.New("invalid patch"))
	}
	beforeAdmin := admin.GetGroupProfile(p.Request.TargetID)
	nextAdmin := beforeAdmin
	if patch.Protection != nil {
		if patch.Protection.Captcha != nil {
			nextAdmin.Captcha = *patch.Protection.Captcha
		}
		if patch.Protection.Antiflood != nil {
			nextAdmin.Antiflood = *patch.Protection.Antiflood
		}
		if patch.Protection.Welcome != nil {
			nextAdmin.Welcome = *patch.Protection.Welcome
		}
		if patch.Protection.Goodbye != nil {
			nextAdmin.Goodbye = *patch.Protection.Goodbye
		}
	}
	if patch.ContentManagement != nil {
		if patch.ContentManagement.Rules != nil {
			nextAdmin.Rules = *patch.ContentManagement.Rules
		}
		if patch.ContentManagement.Filters != nil {
			nextAdmin.Filters = *patch.ContentManagement.Filters
		}
		if patch.ContentManagement.Locks != nil {
			nextAdmin.Locks = *patch.ContentManagement.Locks
		}
	}
	if err := admin.ApplyGroupProfile(p.Request.TargetID, nextAdmin); err != nil {
		return changeSetApplyResult{}, applyFailure(http.StatusUnprocessableEntity, err)
	}
	next := current
	if patch.PolicyBinding != nil {
		if _, exists := next.Templates[patch.PolicyBinding.Template]; !exists {
			_ = admin.ApplyGroupProfile(p.Request.TargetID, beforeAdmin)
			return changeSetApplyResult{}, applyFailure(http.StatusUnprocessableEntity, errors.New("policy template not found"))
		}
		if next.Groups == nil {
			next.Groups = map[string]common.GroupPolicy{}
		}
		next.Groups[strconv.FormatInt(p.Request.TargetID, 10)] = *patch.PolicyBinding
	}
	published, err := common.PublishBotSettings(current.Version, next, p.Request.Note)
	if err != nil {
		if rollbackErr := admin.ApplyGroupProfile(p.Request.TargetID, beforeAdmin); rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("群数据回滚失败: %w", rollbackErr))
		}
		return changeSetApplyResult{}, applyFailure(resourceErrorStatus(err), err)
	}
	profile, _ := buildProfile(p.Request.TargetID)
	return changeSetApplyResult{Payload: map[string]any{"ok": true, "profile": profile}, Version: published.Version}, nil
}

func (s *Server) applyManagedGroupsChangeSet(p ChangeSet) (changeSetApplyResult, error) {
	var patch systemPatch
	if json.Unmarshal(p.Request.Patch, &patch) != nil || patch.ManagedGroups == nil || patch.Settings != nil || patch.Wordlists != nil || patch.Whitelist != nil || patch.GroupStates != nil {
		return changeSetApplyResult{}, applyFailure(http.StatusUnprocessableEntity, errors.New("invalid managed-groups patch"))
	}
	cfg := common.GetConfig()
	if cfg == nil || common.ConfigVersion() != p.Request.ExpectedVersion {
		return changeSetApplyResult{}, applyFailure(http.StatusConflict, fmt.Errorf("resource version conflict: current=%d expected=%d", common.ConfigVersion(), p.Request.ExpectedVersion))
	}
	ownerID := cfg.OwnerID
	if patch.OwnerID != nil {
		ownerID = *patch.OwnerID
	}
	published, err := common.PublishManagedGroups(p.Request.ExpectedVersion, *patch.ManagedGroups, ownerID, p.Request.Note)
	if err != nil {
		return changeSetApplyResult{}, applyFailure(resourceErrorStatus(err), err)
	}
	profile := ConfigProfile{Version: published.Version, ManagedGroups: append([]common.GroupEntry(nil), published.ManagedGroups...), OwnerID: published.OwnerID}
	return changeSetApplyResult{Payload: map[string]any{"ok": true, "config": profile}, Version: published.Version}, nil
}

func (s *Server) applySystemChangeSet(p ChangeSet, current common.BotSettings) (changeSetApplyResult, error) {
	var patch systemPatch
	if json.Unmarshal(p.Request.Patch, &patch) != nil || patch.ManagedGroups != nil || (patch.Settings == nil && patch.Wordlists == nil && patch.Whitelist == nil && patch.GroupStates == nil) {
		return changeSetApplyResult{}, applyFailure(http.StatusUnprocessableEntity, errors.New("invalid system patch"))
	}
	for id := range patch.GroupStates {
		chatID, err := strconv.ParseInt(id, 10, 64)
		if err != nil || !common.IsManagedGroup(chatID) {
			return changeSetApplyResult{}, applyFailure(http.StatusUnprocessableEntity, errors.New("groupStates 包含未托管群组"))
		}
	}

	beforeWords := common.LoadWordlistsFile()
	beforeWhitelist := whitelist.Snapshot()
	beforeGroupState := common.GroupStateSnapshot()
	whitelistApplied := false
	wordlistsApplied := false
	groupStateApplied := false
	var settingsPublished *common.BotSettings

	rollback := func() error {
		var rollbackErrs []error
		if groupStateApplied {
			if err := common.RestoreGroupState(beforeGroupState); err != nil {
				rollbackErrs = append(rollbackErrs, fmt.Errorf("群状态回滚失败: %w", err))
			}
		}
		if settingsPublished != nil {
			if _, err := common.PublishBotSettings(settingsPublished.Version, current, "changeset rollback"); err != nil {
				rollbackErrs = append(rollbackErrs, fmt.Errorf("设置回滚失败: %w", err))
			}
		}
		if wordlistsApplied {
			if err := common.RestoreWordlists(beforeWords); err != nil {
				rollbackErrs = append(rollbackErrs, fmt.Errorf("词表回滚失败: %w", err))
			}
		}
		if whitelistApplied {
			if err := whitelist.Replace(beforeWhitelist); err != nil {
				rollbackErrs = append(rollbackErrs, fmt.Errorf("白名单回滚失败: %w", err))
			}
		}
		return errors.Join(rollbackErrs...)
	}

	if patch.Whitelist != nil {
		if err := whitelist.ValidatePatch(*patch.Whitelist); err != nil {
			return changeSetApplyResult{}, applyFailure(http.StatusUnprocessableEntity, err)
		}
		if err := whitelist.ApplyPatch(*patch.Whitelist); err != nil {
			return changeSetApplyResult{}, applyFailure(resourceErrorStatus(err), err)
		}
		whitelistApplied = true
	}
	if patch.Wordlists != nil {
		if err := common.PublishWordlists(*patch.Wordlists); err != nil {
			rollbackErr := rollback()
			return changeSetApplyResult{}, applyFailure(resourceErrorStatus(errors.Join(err, rollbackErr)), errors.Join(err, rollbackErr))
		}
		wordlistsApplied = true
	}

	published := current
	if patch.Settings != nil {
		next, err := common.PublishBotSettings(current.Version, *patch.Settings, p.Request.Note)
		if err != nil {
			rollbackErr := rollback()
			combined := errors.Join(err, rollbackErr)
			return changeSetApplyResult{}, applyFailure(resourceErrorStatus(combined), combined)
		}
		published = next
		settingsPublished = &published
	}
	if patch.GroupStates != nil {
		states := make(map[int64]bool, len(patch.GroupStates))
		for id, enabled := range patch.GroupStates {
			chatID, _ := strconv.ParseInt(id, 10, 64)
			states[chatID] = enabled
		}
		if err := common.PublishGroupStates(common.GroupStateVersion(), states, p.Request.Note); err != nil {
			rollbackErr := rollback()
			combined := errors.Join(err, rollbackErr)
			return changeSetApplyResult{}, applyFailure(resourceErrorStatus(combined), combined)
		}
		groupStateApplied = true
	}
	responseVersion := published.Version
	switch changeResource(p.Request) {
	case "group-state":
		responseVersion = common.GroupStateVersion()
	case "wordlists":
		responseVersion = common.WordlistsVersion()
	case "whitelist":
		responseVersion = whitelist.ResourceVersion()
	}
	return changeSetApplyResult{Payload: map[string]any{"ok": true, "profile": buildSystemProfile()}, Version: responseVersion}, nil
}
