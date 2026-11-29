package controlapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"tg-go-bot/internal/admin"
	"tg-go-bot/internal/agent"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/model"
	"tg-go-bot/internal/whitelist"
)

func setupServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	previousConfig := common.GetConfig()
	previousConfigPath := common.GetConfigPath()
	t.Cleanup(func() {
		common.SetConfig(previousConfig)
		common.SetConfigPath(previousConfigPath)
	})
	t.Setenv("BOT_SETTINGS_PATH", filepath.Join(dir, "settings.json"))
	t.Setenv("WORDLISTS_PATH", filepath.Join(dir, "wordlists.json"))
	t.Setenv("GROUP_STATE_PATH", filepath.Join(dir, "group_state.json"))
	t.Setenv("CHANGESET_PATH", filepath.Join(dir, "change-sets.json"))
	t.Setenv("AGENT_PLANS_PATH", filepath.Join(dir, "agent-plans.json"))
	t.Setenv("AGENT_AUDIT_PATH", filepath.Join(dir, "agent-audit.jsonl"))
	if err := admin.InitData(filepath.Join(dir, "data.json")); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "config.json")
	common.SetConfigPath(configPath)
	common.SetConfig(&common.Config{Version: 1, ManagedGroups: []common.GroupEntry{{ID: -1001, Name: "测试群"}}})
	if err := common.SaveConfig(configPath); err != nil {
		t.Fatal(err)
	}
	common.InitForAllGroups([]common.GroupEntry{{ID: -1001, Name: "测试群"}})
	common.SetModeration(-1001, true)
	agent.ResetForTest()
	if err := agent.Configure(filepath.Join(dir, "agent-services.json")); err != nil {
		t.Fatal(err)
	}
	// R117：组件健康是包级全局；用例开始即复位，避免上一个用例写入的
	// degraded/blocking 组件改变本用例 /health 的 ok 语义。
	ResetComponentHealthForTest()
	t.Cleanup(ResetComponentHealthForTest)
	SetReconciliationProvider(nil)
	t.Cleanup(SetReconciliationProviderNilForTest)
	t.Cleanup(agent.ResetForTest)
	return New("127.0.0.1:0", "test-token")
}

func TestManagedGroupsConfigUsesIndependentVersionAndPersistsChangeSet(t *testing.T) {
	s := setupServer(t)
	initial := request(t, s, http.MethodGet, "/control/v1/config", nil)
	if initial.Code != http.StatusOK || !strings.Contains(initial.Body.String(), `"version":1`) {
		t.Fatalf("unexpected config profile: %d %s", initial.Code, initial.Body.String())
	}
	created := request(t, s, http.MethodPost, "/control/v1/change-sets", map[string]any{
		"scope": "system", "resource": "managed-groups", "expectedVersion": 1,
		"patch": map[string]any{"managedGroups": []map[string]any{{"id": -1001, "name": "测试群"}, {"id": -1002, "name": "新增群"}}},
		"note":  "接入新群",
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create=%d %s", created.Code, created.Body.String())
	}
	var payload struct {
		Data ChangeSet `json:"data"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Data.Request.Resource != "managed-groups" || payload.Data.Request.ExpectedVersion != 1 {
		t.Fatalf("unexpected request: %+v", payload.Data.Request)
	}
	if got := request(t, s, http.MethodPost, "/control/v1/change-sets/"+payload.Data.ID+"/publish", map[string]any{"confirm": false}); got.Code != http.StatusPreconditionRequired {
		t.Fatalf("expected high-risk confirmation, got %d %s", got.Code, got.Body.String())
	}
	published := request(t, s, http.MethodPost, "/control/v1/change-sets/"+payload.Data.ID+"/publish", map[string]any{"confirm": true})
	if published.Code != http.StatusOK || !common.IsManagedGroup(-1002) || common.ConfigVersion() != 2 {
		t.Fatalf("publish=%d configVersion=%d managed=%v body=%s", published.Code, common.ConfigVersion(), common.IsManagedGroup(-1002), published.Body.String())
	}
	// A fresh server instance must recover the handled plan from disk rather
	// than silently forgetting the approval result on process restart.
	restarted := New("127.0.0.1:0", "test-token")
	got := request(t, restarted, http.MethodGet, "/control/v1/change-sets/"+payload.Data.ID, nil)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"status":"published"`) {
		t.Fatalf("persisted ChangeSet missing after restart: %d %s", got.Code, got.Body.String())
	}
}

func TestResourceCatalogExposesIndependentOwnersAndVersions(t *testing.T) {
	s := setupServer(t)
	got := request(t, s, http.MethodGet, "/control/v1/resources", nil)
	if got.Code != http.StatusOK {
		t.Fatalf("resources=%d %s", got.Code, got.Body.String())
	}
	var payload struct {
		Data ResourceCatalogProfile `json:"data"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]ResourceDescriptor, len(payload.Data.Resources))
	for _, item := range payload.Data.Resources {
		byID[item.ID] = item
	}
	for _, id := range []string{"managed-groups", "bot-settings", "group-state", "wordlists", "whitelist", "group-data", "agent-policy", "model-center"} {
		item, ok := byID[id]
		if !ok || item.Version <= 0 || item.Owner == "" || item.Storage == "" {
			t.Fatalf("resource %s is incomplete: %+v", id, item)
		}
	}
	if byID["runtime"].Writable {
		t.Fatal("runtime resource must be read-only")
	}
	if payload.Data.ResourceVersion <= 0 {
		t.Fatalf("catalog aggregate version is invalid: %+v", payload.Data)
	}
}

func TestGroupStateChangeSetUsesIndependentResourceVersion(t *testing.T) {
	s := setupServer(t)
	stateVersion := common.GroupStateVersion()
	settingsVersion := common.GetBotSettings().Version
	created := request(t, s, http.MethodPost, "/control/v1/change-sets", map[string]any{
		"scope": "system", "resource": "group-state", "expectedVersion": stateVersion,
		"patch": map[string]any{"groupStates": map[string]bool{"-1001": false}},
		"note":  "独立群状态版本测试",
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create=%d %s", created.Code, created.Body.String())
	}
	var payload struct {
		Data ChangeSet `json:"data"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	published := request(t, s, http.MethodPost, "/control/v1/change-sets/"+payload.Data.ID+"/publish", map[string]any{"confirm": true})
	if published.Code != http.StatusOK || common.IsModerationEnabled(-1001) {
		t.Fatalf("publish=%d enabled=%v body=%s", published.Code, common.IsModerationEnabled(-1001), published.Body.String())
	}
	if common.GetBotSettings().Version != settingsVersion {
		t.Fatalf("group-state publish should not advance bot-settings: got=%d want=%d", common.GetBotSettings().Version, settingsVersion)
	}
	if !strings.Contains(published.Body.String(), `"resourceVersion":`+fmt.Sprint(stateVersion+1)) {
		t.Fatalf("group-state response version mismatch: %d body=%s", stateVersion, published.Body.String())
	}
}

func TestWordlistChangeSetUsesIndependentResourceVersion(t *testing.T) {
	s := setupServer(t)
	wordlistVersion := common.WordlistsVersion()
	settingsVersion := common.GetBotSettings().Version
	created := request(t, s, http.MethodPost, "/control/v1/change-sets", map[string]any{
		"scope": "system", "resource": "wordlists", "expectedVersion": wordlistVersion,
		"patch": map[string]any{"wordlists": map[string]any{"keyword_patterns": []map[string]any{{"pattern": "独立词表版本", "category": "ad", "confidence": 0.8}}}},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create=%d %s", created.Code, created.Body.String())
	}
	var payload struct {
		Data ChangeSet `json:"data"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	published := request(t, s, http.MethodPost, "/control/v1/change-sets/"+payload.Data.ID+"/publish", map[string]any{"confirm": true})
	if published.Code != http.StatusOK {
		t.Fatalf("publish=%d %s", published.Code, published.Body.String())
	}
	if common.WordlistsVersion() != wordlistVersion+1 {
		t.Fatalf("wordlist version did not advance: got=%d want=%d", common.WordlistsVersion(), wordlistVersion+1)
	}
	if common.GetBotSettings().Version != settingsVersion {
		t.Fatalf("wordlist publish should not advance bot-settings: got=%d want=%d", common.GetBotSettings().Version, settingsVersion)
	}
}

func TestInterruptedPublishingChangeSetRequiresRecovery(t *testing.T) {
	s := setupServer(t)
	_ = s
	path := os.Getenv("CHANGESET_PATH")
	plan := ChangeSet{
		ID: "interrupted-plan", Status: "publishing", Risk: "medium",
		Request:   ChangeSetRequest{Scope: "group", TargetID: -1001, Resource: "bot-settings", ExpectedVersion: common.GetBotSettings().Version, Patch: json.RawMessage(`{"protection":{"captcha":{"enabled":false}}}`)},
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano), ExpiresAt: time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339Nano),
	}
	raw, err := json.Marshal(map[string]ChangeSet{plan.ID: plan})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	restarted := New("127.0.0.1:0", "test-token")
	got := request(t, restarted, http.MethodGet, "/control/v1/change-sets/"+plan.ID, nil)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"status":"recovery_required"`) {
		t.Fatalf("interrupted plan was not quarantined: %d %s", got.Code, got.Body.String())
	}
	if !strings.Contains(got.Body.String(), "需核对资源版本") {
		t.Fatalf("recovery reason missing: %s", got.Body.String())
	}
}

func TestAgentChatCreatesVersionedPlanAndApprovalUsesControlAPI(t *testing.T) {
	s := setupServer(t)
	initialVersion := common.GetBotSettings().Version
	created := request(t, s, http.MethodPost, "/control/v1/agent/chat", map[string]any{
		"chatId": -1001, "message": "关闭本群 AI 审核", "scenarioId": "console", "actor": "test-operator",
	})
	if created.Code != http.StatusOK {
		t.Fatalf("agent chat=%d %s", created.Code, created.Body.String())
	}
	var payload struct {
		Plan *AgentPlan `json:"plan"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Plan == nil || payload.Plan.Status != "pending" || len(payload.Plan.Actions) != 1 || payload.Plan.Actions[0].Tool != "group_policy_patch" {
		t.Fatalf("unexpected Agent plan: %+v", payload.Plan)
	}
	planID := payload.Plan.ID
	if got := request(t, s, http.MethodGet, "/control/v1/agent/plans/"+planID, nil); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"status":"pending"`) {
		t.Fatalf("plan query=%d %s", got.Code, got.Body.String())
	}
	if got := request(t, s, http.MethodPost, "/control/v1/agent/plans/"+planID+"/approve", map[string]any{"confirm": false}); got.Code != http.StatusPreconditionRequired {
		t.Fatalf("high-risk approval should require confirmation: %d %s", got.Code, got.Body.String())
	}
	approved := request(t, s, http.MethodPost, "/control/v1/agent/plans/"+planID+"/approve", map[string]any{"confirm": true, "actor": "test-operator"})
	if approved.Code != http.StatusOK {
		t.Fatalf("agent approval=%d %s", approved.Code, approved.Body.String())
	}
	if got := common.GetEffectiveSettings(-1001); got.Moderation.AI {
		t.Fatal("Agent approval did not update the bot-owned effective policy")
	}
	if common.GetBotSettings().Version <= initialVersion {
		t.Fatalf("Agent approval did not advance bot-settings version: got=%d initial=%d", common.GetBotSettings().Version, initialVersion)
	}
	if got := request(t, s, http.MethodGet, "/control/v1/agent/plans/"+planID, nil); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"status":"applied"`) {
		t.Fatalf("applied plan state=%d %s", got.Code, got.Body.String())
	}
	history := request(t, s, http.MethodGet, "/control/v1/agent/history", nil)
	if history.Code != http.StatusOK || !strings.Contains(history.Body.String(), "plan_approved") || strings.Contains(history.Body.String(), "test-secret") {
		t.Fatalf("Agent audit projection=%d %s", history.Code, history.Body.String())
	}
}

func TestAgentChatUsesUnifiedModelForFreeFormRequests(t *testing.T) {
	s := setupUnifiedModelServer(t)
	var completionCalls int
	var received struct {
		Model    string `json:"model"`
		MaxToken int    `json:"max_tokens"`
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		completionCalls++
		if got := r.Header.Get("Authorization"); got != "Bearer model-secret" {
			t.Fatalf("unexpected provider authorization: %q", got)
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Fatalf("decode provider request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"message\":\"统一模型已响应\",\"intent\":\"read\",\"actions\":[],\"suggested_questions\":[]}"}}]}`))
	}))
	defer upstream.Close()
	created := request(t, s, http.MethodPost, "/control/v1/models/channels", map[string]any{
		"expectedVersion": 1,
		"channel": map[string]any{
			"id": "gateway", "name": "统一网关", "baseUrl": upstream.URL + "/v1",
			"defaultModel": "agent-model", "apiKey": "model-secret", "enabled": true,
			"default": true, "timeoutSeconds": 5, "maxTokens": 800,
		},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create model channel=%d %s", created.Code, created.Body.String())
	}
	got := request(t, s, http.MethodPost, "/control/v1/agent/chat", map[string]any{
		"chatId": -1001, "message": "请回复本次模型测试", "scenarioId": "console",
	})
	if got.Code != http.StatusOK {
		t.Fatalf("free-form Agent chat=%d %s", got.Code, got.Body.String())
	}
	var payload struct {
		Message string `json:"message"`
		AIUsed  bool   `json:"aiUsed"`
		Model   string `json:"model"`
		Service string `json:"serviceId"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.AIUsed || payload.Model != "agent-model" || payload.Service != "gateway" || payload.Message != "统一模型已响应" || completionCalls != 1 {
		t.Fatalf("Agent chat did not use unified model: payload=%+v calls=%d request=%+v", payload, completionCalls, received)
	}
	if received.Model != "agent-model" || received.MaxToken != 700 {
		t.Fatalf("Agent chat did not apply Harness runtime: request=%+v", received)
	}
}

func TestAgentChatBoundsLargeWordlistContextBeforeModelCall(t *testing.T) {
	s := setupUnifiedModelServer(t)
	wordlists := common.WordlistsFile{
		Version:         1,
		KeywordPatterns: make([]common.WordlistEntry, 2000),
		ShortSensitive:  make([]string, 500),
		FwdProbeWords:   make([]string, 120),
		KnownProbeWords: make([]string, 120),
	}
	for index := range wordlists.KeywordPatterns {
		wordlists.KeywordPatterns[index] = common.WordlistEntry{Pattern: fmt.Sprintf("超长上下文关键词-%04d-用于验证边界", index), Category: "ad", Confidence: .8}
	}
	for index := range wordlists.ShortSensitive {
		wordlists.ShortSensitive[index] = fmt.Sprintf("短词-%04d", index)
	}
	for index := range wordlists.FwdProbeWords {
		wordlists.FwdProbeWords[index] = fmt.Sprintf("试探词-%04d", index)
	}
	for index := range wordlists.KnownProbeWords {
		wordlists.KnownProbeWords[index] = fmt.Sprintf("已知词-%04d", index)
	}
	raw, err := json.Marshal(wordlists)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("WORDLISTS_PATH"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	var systemRunes int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var request struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatalf("decode provider request: %v", err)
		}
		if len(request.Messages) == 0 {
			t.Fatal("Agent did not send a system prompt")
		}
		systemRunes = len([]rune(request.Messages[0].Content))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"message\":\"大上下文仍可正常响应\",\"intent\":\"read\",\"actions\":[],\"suggested_questions\":[]}"}}]}`))
	}))
	defer upstream.Close()
	created := request(t, s, http.MethodPost, "/control/v1/models/channels", map[string]any{
		"expectedVersion": 1,
		"channel": map[string]any{
			"id": "gateway", "name": "统一网关", "baseUrl": upstream.URL + "/v1",
			"defaultModel": "agent-model", "enabled": true, "default": true,
			"timeoutSeconds": 5, "maxTokens": 800,
		},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create model channel=%d %s", created.Code, created.Body.String())
	}
	got := request(t, s, http.MethodPost, "/control/v1/agent/chat", map[string]any{
		"chatId": -1001, "message": "请读取当前群组状态", "scenarioId": "console",
	})
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "大上下文仍可正常响应") {
		t.Fatalf("large context Agent chat=%d %s", got.Code, got.Body.String())
	}
	if systemRunes == 0 || systemRunes > agentPromptMaxRunes {
		t.Fatalf("Agent system prompt exceeded bounded context: %d runes", systemRunes)
	}
}

func TestAgentChatSurfacesUnifiedModelFailure(t *testing.T) {
	s := setupUnifiedModelServer(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()
	created := request(t, s, http.MethodPost, "/control/v1/models/channels", map[string]any{
		"expectedVersion": 1,
		"channel": map[string]any{
			"id": "gateway", "name": "统一网关", "baseUrl": upstream.URL + "/v1",
			"defaultModel": "agent-model", "enabled": true, "default": true,
			"timeoutSeconds": 5, "maxTokens": 800,
		},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create model channel=%d %s", created.Code, created.Body.String())
	}
	got := request(t, s, http.MethodPost, "/control/v1/agent/chat", map[string]any{
		"chatId": -1001, "message": "请回复本次失败测试", "scenarioId": "console",
	})
	if got.Code != http.StatusBadGateway || !strings.Contains(got.Body.String(), `"code":"agent_completion_failed"`) || !strings.Contains(got.Body.String(), `"retryable":true`) {
		t.Fatalf("Agent model failure was silently accepted: %d %s", got.Code, got.Body.String())
	}
}

func TestInterruptedAgentPublishingPlanRequiresRecovery(t *testing.T) {
	setupServer(t)
	plan := AgentPlan{ID: "interrupted-agent", Target: "测试群", ChatID: -1001, CreatedAt: time.Now().UnixMilli(), ExpiresAt: time.Now().Add(5 * time.Minute).UnixMilli(), SettingsVersion: common.GetBotSettings().Version, Risk: "medium", Status: "publishing", Actions: []AgentAction{{Tool: "group_policy_patch", ChatID: -1001, Changes: map[string]any{"moderation": map[string]any{"ai": false}}}}}
	raw, err := json.Marshal(map[string]AgentPlan{plan.ID: plan})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("AGENT_PLANS_PATH"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	restarted := New("127.0.0.1:0", "test-token")
	got := request(t, restarted, http.MethodGet, "/control/v1/agent/plans/"+plan.ID, nil)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"status":"recovery_required"`) || !strings.Contains(got.Body.String(), "需核对 ChangeSet") {
		t.Fatalf("interrupted Agent plan was not quarantined: %d %s", got.Code, got.Body.String())
	}
}

func TestAgentWordlistPlanAcceptsDeterministicStringDelta(t *testing.T) {
	s := setupServer(t)
	created := request(t, s, http.MethodPost, "/control/v1/agent/chat", map[string]any{"chatId": -1001, "message": "添加关键词 阶段三测试词"})
	if created.Code != http.StatusOK {
		t.Fatalf("wordlist Agent chat=%d %s", created.Code, created.Body.String())
	}
	var payload struct {
		Plan *AgentPlan `json:"plan"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &payload); err != nil || payload.Plan == nil || len(payload.Plan.Actions) != 1 || payload.Plan.Actions[0].Tool != "wordlist_patch" {
		t.Fatalf("wordlist plan=%s err=%v", created.Body.String(), err)
	}
	approved := request(t, s, http.MethodPost, "/control/v1/agent/plans/"+payload.Plan.ID+"/approve", map[string]any{"confirm": true})
	if approved.Code != http.StatusOK {
		t.Fatalf("wordlist approval=%d %s", approved.Code, approved.Body.String())
	}
	wordlists := common.LoadWordlistsFile()
	if wordlists == nil || len(wordlists.KeywordPatterns) != 1 || wordlists.KeywordPatterns[0].Pattern != "阶段三测试词" {
		t.Fatalf("wordlist delta not published: %+v", wordlists)
	}
}

func TestSystemChangeSetRollsBackNewWordlistWhenSettingsFail(t *testing.T) {
	s := setupServer(t)
	settings := common.GetBotSettings()
	settings.Punishment.VoteLimit = 0 // force settings validation after wordlist write
	version := settings.Version
	created := request(t, s, http.MethodPost, "/control/v1/change-sets", map[string]any{
		"scope": "system", "expectedVersion": version,
		"patch": map[string]any{
			"wordlists": map[string]any{"keyword_patterns": []map[string]any{{"pattern": "回滚测试", "category": "ad", "confidence": 0.9}}},
			"settings":  settings,
		},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create=%d %s", created.Code, created.Body.String())
	}
	var payload struct {
		Data ChangeSet `json:"data"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	published := request(t, s, http.MethodPost, "/control/v1/change-sets/"+payload.Data.ID+"/publish", map[string]any{"confirm": true})
	if published.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid settings should fail, got %d %s", published.Code, published.Body.String())
	}
	if _, err := os.Stat(os.Getenv("WORDLISTS_PATH")); !os.IsNotExist(err) {
		t.Fatalf("new wordlist file survived failed multi-resource publish: err=%v", err)
	}
	status := request(t, s, http.MethodGet, "/control/v1/change-sets/"+payload.Data.ID, nil)
	if status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"status":"failed"`) {
		t.Fatalf("failed ChangeSet state missing: %d %s", status.Code, status.Body.String())
	}
}

func setupUnifiedModelServer(t *testing.T) *Server {
	t.Helper()
	s := setupServer(t)
	dir := t.TempDir()
	if err := model.Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := model.Load(); err != nil {
		t.Fatal(err)
	}
	if err := agent.ConfigureProfiles(filepath.Join(dir, "agent-profiles.json")); err != nil {
		t.Fatal(err)
	}
	if err := agent.LoadProfiles(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(model.ResetForTest)
	t.Cleanup(agent.ResetProfilesForTest)
	return s
}

func TestSystemChangeSetPublishesWordlistsThroughBotOwner(t *testing.T) {
	s := setupServer(t)
	version := common.GetBotSettings().Version
	created := request(t, s, http.MethodPost, "/control/v1/change-sets", map[string]any{"scope": "system", "expectedVersion": version, "patch": map[string]any{"wordlists": map[string]any{"keyword_patterns": []map[string]any{{"pattern": "测试广告", "category": "ad", "confidence": 0.9}}, "short_sensitive": []string{}, "fwd_probe_words": []string{}, "known_probe_words": []string{}}}})
	if created.Code != 201 {
		t.Fatalf("create=%d %s", created.Code, created.Body.String())
	}
	var payload struct {
		Data ChangeSet `json:"data"`
	}
	_ = json.Unmarshal(created.Body.Bytes(), &payload)
	if got := request(t, s, http.MethodPost, "/control/v1/change-sets/"+payload.Data.ID+"/publish", map[string]any{"confirm": false}); got.Code != 428 {
		t.Fatalf("expected confirmation, got %d", got.Code)
	}
	published := request(t, s, http.MethodPost, "/control/v1/change-sets/"+payload.Data.ID+"/publish", map[string]any{"confirm": true})
	if published.Code != 200 {
		t.Fatalf("publish=%d %s", published.Code, published.Body.String())
	}
	if wl := common.LoadWordlistsFile(); wl == nil || len(wl.KeywordPatterns) != 1 || wl.KeywordPatterns[0].Pattern != "测试广告" {
		t.Fatalf("wordlists not published: %+v", wl)
	}
}

func TestSystemChangeSetPublishesWhitelistThroughBotOwner(t *testing.T) {
	s := setupServer(t)
	whitelist.ResetForTest()
	t.Cleanup(whitelist.ResetForTest)
	if err := whitelist.Configure(filepath.Join(t.TempDir(), "whitelist.json")); err != nil {
		t.Fatal(err)
	}
	version := common.GetBotSettings().Version
	created := request(t, s, http.MethodPost, "/control/v1/change-sets", map[string]any{
		"scope": "system", "expectedVersion": version,
		"patch": map[string]any{"whitelist": map[string]any{"add": []map[string]any{{"userId": 123456789, "name": "值班管理员"}}}},
		"note":  "加入白名单",
	})
	if created.Code != 201 {
		t.Fatalf("create=%d %s", created.Code, created.Body.String())
	}
	var payload struct {
		Data ChangeSet `json:"data"`
	}
	_ = json.Unmarshal(created.Body.Bytes(), &payload)
	if got := request(t, s, http.MethodPost, "/control/v1/change-sets/"+payload.Data.ID+"/publish", map[string]any{"confirm": false}); got.Code != 428 {
		t.Fatalf("expected confirmation, got %d", got.Code)
	}
	if got := request(t, s, http.MethodPost, "/control/v1/change-sets/"+payload.Data.ID+"/publish", map[string]any{"confirm": true}); got.Code != 200 {
		t.Fatalf("publish=%d %s", got.Code, got.Body.String())
	}
	if !whitelist.Is(123456789) {
		t.Fatal("published whitelist entry did not reach bot-owned state")
	}
	profile := request(t, s, http.MethodGet, "/control/v1/system/profile", nil)
	if profile.Code != 200 || !strings.Contains(profile.Body.String(), "123456789") {
		t.Fatalf("system profile should expose whitelist: %d %s", profile.Code, profile.Body.String())
	}
}

func SetReconciliationProviderNilForTest() {
	SetReconciliationProvider(nil)
}

func TestAppealReconciliationEndpointIsReadOnlyByDefaultAndRequiresConfirmation(t *testing.T) {
	s := setupServer(t)
	seen := make([]ReconciliationRequest, 0, 2)
	SetReconciliationProvider(func(_ context.Context, req ReconciliationRequest) (map[string]any, error) {
		seen = append(seen, req)
		return map[string]any{"userId": req.UserID, "chatId": req.ChatID, "dryRun": !req.Apply}, nil
	})

	read := request(t, s, http.MethodGet, "/control/v1/reconciliation/appeals/100000001?chatId=-1001&action=auto&from=10&to=20", nil)
	if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), `"dryRun":true`) {
		t.Fatalf("dry-run reconciliation=%d %s", read.Code, read.Body.String())
	}
	if len(seen) != 1 || seen[0].UserID != 100000001 || seen[0].ChatID != -1001 || seen[0].Action != "auto" || seen[0].FromUnix != 10 || seen[0].ToUnix != 20 || seen[0].Apply || seen[0].Confirm {
		t.Fatalf("unexpected dry-run request: %+v", seen)
	}

	blocked := request(t, s, http.MethodPost, "/control/v1/reconciliation/appeals/100000001", map[string]any{"chatId": -1001, "action": "unban", "apply": true, "confirm": false})
	if blocked.Code != http.StatusPreconditionRequired || len(seen) != 1 {
		t.Fatalf("unconfirmed apply must be rejected before provider: %d calls=%d body=%s", blocked.Code, len(seen), blocked.Body.String())
	}

	applied := request(t, s, http.MethodPost, "/control/v1/reconciliation/appeals/100000001", map[string]any{"chatId": -1001, "action": "unban", "apply": true, "confirm": true})
	if applied.Code != http.StatusOK || len(seen) != 2 || !seen[1].Apply || !seen[1].Confirm {
		t.Fatalf("confirmed apply=%d calls=%d seen=%+v body=%s", applied.Code, len(seen), seen, applied.Body.String())
	}

	unauthorized := httptest.NewRequest(http.MethodGet, "/control/v1/reconciliation/appeals/100000001", nil)
	unauthorizedResponse := httptest.NewRecorder()
	s.http.Handler.ServeHTTP(unauthorizedResponse, unauthorized)
	if unauthorizedResponse.Code != http.StatusUnauthorized {
		t.Fatalf("reconciliation endpoint must require auth, got %d", unauthorizedResponse.Code)
	}
}

func request(t *testing.T, s *Server, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	r := httptest.NewRequest(method, target, bytes.NewReader(raw))
	r.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	s.http.Handler.ServeHTTP(w, r)
	return w
}

func TestCapabilitiesAndProfileShareResourceVersion(t *testing.T) {
	s := setupServer(t)
	cap := request(t, s, http.MethodGet, "/control/v1/capabilities", nil)
	if cap.Code != 200 {
		t.Fatalf("capabilities=%d %s", cap.Code, cap.Body.String())
	}
	profile := request(t, s, http.MethodGet, "/control/v1/groups/-1001/profile", nil)
	if profile.Code != 200 {
		t.Fatalf("profile=%d %s", profile.Code, profile.Body.String())
	}
	var a, b map[string]any
	_ = json.Unmarshal(cap.Body.Bytes(), &a)
	_ = json.Unmarshal(profile.Body.Bytes(), &b)
	if a["resourceVersion"] != b["resourceVersion"] {
		t.Fatalf("versions differ: %v %v", a["resourceVersion"], b["resourceVersion"])
	}
}

func TestConfigReloadRefreshesManagedGroups(t *testing.T) {
	s := setupServer(t)
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"managed_groups":[{"id":-1009,"name":"新接入群"}]}`), 0644); err != nil {
		t.Fatal(err)
	}
	common.SetConfigPath(path)

	resp := request(t, s, http.MethodPost, "/control/v1/config/reload", nil)
	if resp.Code != 200 {
		t.Fatalf("reload=%d %s", resp.Code, resp.Body.String())
	}
	if !common.IsManagedGroup(-1009) || common.IsManagedGroup(-1001) {
		t.Fatalf("reload did not replace in-memory managed groups: %+v", common.GetManagedGroupIDs())
	}
}

func TestCapabilitiesAndSystemProfileExposeScoringContract(t *testing.T) {
	SetScoringProvider(scoringProviderStub{{ID: "keyword.ac", DefaultScore: 50, Description: "关键词置信度映射"}})
	t.Cleanup(func() { SetScoringProvider(nil) })
	s := setupServer(t)

	for _, target := range []string{"/control/v1/capabilities", "/control/v1/system/profile"} {
		response := request(t, s, http.MethodGet, target, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("%s=%d %s", target, response.Code, response.Body.String())
		}
		var payload struct {
			Data struct {
				Scoring struct {
					Version    int `json:"version"`
					WarnAt     int `json:"warnAt"`
					ReviewAt   int `json:"reviewAt"`
					RestrictAt int `json:"restrictAt"`
				} `json:"scoring"`
				ScoringRules []ScoringRule `json:"scoringRules"`
			} `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Data.Scoring.Version != 1 || payload.Data.Scoring.WarnAt != 40 || payload.Data.Scoring.ReviewAt != 50 || payload.Data.Scoring.RestrictAt != 85 {
			t.Fatalf("%s has wrong scoring policy: %+v", target, payload.Data.Scoring)
		}
		if len(payload.Data.ScoringRules) != 1 || payload.Data.ScoringRules[0].ID != "keyword.ac" {
			t.Fatalf("%s has wrong scoring rules: %+v", target, payload.Data.ScoringRules)
		}
	}
}

func TestHealthAndMetricsExposeIndependentComponentAndBusinessProjections(t *testing.T) {
	s := setupServer(t)
	SetTelegramNetworkProvider(func() TelegramNetworkSnapshot {
		return TelegramNetworkSnapshot{
			State: "unavailable", LastFailureMethod: "getChat", LastError: "timeout",
			Methods: map[string]TelegramNetworkMethodSnapshot{
				"getChat": {State: "unavailable", ConsecutiveFailures: 3, LastError: "timeout"},
			},
		}
	})
	t.Cleanup(func() { SetTelegramNetworkProvider(nil) })
	SetComponentHealth("polling", "degraded", "test disconnect")
	health := request(t, s, http.MethodGet, "/control/v1/health", nil)
	if health.Code != http.StatusOK || !strings.Contains(health.Body.String(), `"key":"polling"`) || !strings.Contains(health.Body.String(), `"status":"degraded"`) || !strings.Contains(health.Body.String(), `"key":"telegram-network"`) {
		t.Fatalf("health projection=%d %s", health.Code, health.Body.String())
	}
	var healthEnvelope struct {
		Data HealthProfile `json:"data"`
	}
	if err := json.Unmarshal(health.Body.Bytes(), &healthEnvelope); err != nil {
		t.Fatalf("decode health projection: %v", err)
	}
	var networkCheck *ComponentHealth
	for i := range healthEnvelope.Data.Checks {
		if healthEnvelope.Data.Checks[i].Key == "telegram-network" {
			networkCheck = &healthEnvelope.Data.Checks[i]
			break
		}
	}
	if networkCheck == nil || networkCheck.Status != "degraded" || networkCheck.Blocking {
		t.Fatalf("Telegram network failure must be visible but non-blocking: %+v", networkCheck)
	}
	metrics := request(t, s, http.MethodGet, "/control/v1/metrics", nil)
	if metrics.Code != http.StatusOK || !strings.Contains(metrics.Body.String(), `"business"`) || !strings.Contains(metrics.Body.String(), `"modelFallbackRate"`) || !strings.Contains(metrics.Body.String(), `"telegramNetwork"`) {
		t.Fatalf("metrics projection=%d %s", metrics.Code, metrics.Body.String())
	}
}

func TestLegacyAgentServiceWritesAreMigratedToModelCenter(t *testing.T) {
	s := setupServer(t)
	got := request(t, s, http.MethodGet, "/control/v1/agent/services", nil)
	if got.Code != 200 {
		t.Fatalf("agent services=%d %s", got.Code, got.Body.String())
	}
	var initial struct {
		ResourceVersion int64 `json:"resourceVersion"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &initial); err != nil || initial.ResourceVersion != 1 {
		t.Fatalf("unexpected initial agent version: %s", got.Body.String())
	}
	profile := request(t, s, http.MethodGet, "/control/v1/system/profile", nil)
	if profile.Code != 200 || !strings.Contains(profile.Body.String(), "agent-conversation") || !strings.Contains(profile.Body.String(), "models") {
		t.Fatalf("system profile missing Agent contract: %d %s", profile.Code, profile.Body.String())
	}
	for _, item := range []struct {
		method string
		target string
	}{
		{http.MethodPost, "/control/v1/agent/services"},
		{http.MethodPatch, "/control/v1/agent/services/local"},
		{http.MethodDelete, "/control/v1/agent/services/local"},
		{http.MethodPost, "/control/v1/agent/services/local/test"},
	} {
		// R113（死代码 D17）：410 Gone 兼容 handler 已与控制台迁移一起删除，
		// 这些旧写入路径不再有 handler（404；同路径已注册其它方法时为 405）。
		// 仍需确认不回显请求体中的凭据。
		response := request(t, s, item.method, item.target, map[string]any{"apiKey": "control-secret"})
		if (response.Code != http.StatusNotFound && response.Code != http.StatusMethodNotAllowed) || strings.Contains(response.Body.String(), "control-secret") {
			t.Fatalf("legacy service write must be unregistered: %s %s => %d %s", item.method, item.target, response.Code, response.Body.String())
		}
	}
}

func TestAgentCompleteUsesBotRegistryAndReturnsNormalizedResult(t *testing.T) {
	s := setupServer(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer completion-secret" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":[{"type":"reasoning","text":"hidden"},{"type":"text","text":"Control API 已统一调用"}]}}]}`))
	}))
	defer upstream.Close()
	if _, err := agent.UpsertService(1, agent.ServiceInput{ID: "control", Name: "Control 测试", BaseURL: upstream.URL + "/v1", Model: "control-model", APIKey: "completion-secret", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 64}); err != nil {
		t.Fatal(err)
	}

	got := request(t, s, http.MethodPost, "/control/v1/agent/complete", map[string]any{
		"serviceId": "control",
		"messages":  []map[string]string{{"role": "user", "content": "你好"}},
		"maxTokens": 64,
	})
	if got.Code != http.StatusOK {
		t.Fatalf("complete=%d %s", got.Code, got.Body.String())
	}
	if strings.Contains(got.Body.String(), "completion-secret") || !strings.Contains(got.Body.String(), "Control API 已统一调用") {
		t.Fatalf("unexpected completion response: %s", got.Body.String())
	}
	var payload struct {
		Data struct {
			ServiceID string `json:"serviceId"`
			Model     string `json:"model"`
			Content   string `json:"content"`
			Fallback  bool   `json:"fallback"`
		} `json:"data"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Data.ServiceID != "control" || payload.Data.Model != "control-model" || payload.Data.Content != "Control API 已统一调用" || payload.Data.Fallback {
		t.Fatalf("unexpected completion data: %+v", payload.Data)
	}
}

func TestAgentCompleteRequiresControlAuthentication(t *testing.T) {
	s := setupServer(t)
	r := httptest.NewRequest(http.MethodPost, "/control/v1/agent/complete", strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))
	w := httptest.NewRecorder()
	s.http.Handler.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected unauthorized, got %d %s", w.Code, w.Body.String())
	}
}

func TestUnifiedModelAndAgentProfileControlContract(t *testing.T) {
	s := setupUnifiedModelServer(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"unified-model","owned_by":"test"}]}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":[{"type":"reasoning","text":"hidden"},{"type":"text","text":"统一中心回复"}]}}]}`))
	}))
	defer upstream.Close()
	created := request(t, s, http.MethodPost, "/control/v1/models/channels", map[string]any{"expectedVersion": 1, "channel": map[string]any{"id": "unified", "name": "统一渠道", "baseUrl": upstream.URL + "/v1", "defaultModel": "unified-model", "apiKey": "unified-secret", "enabled": true, "default": true, "timeoutSeconds": 5, "maxTokens": 64}})
	if created.Code != http.StatusCreated || strings.Contains(created.Body.String(), "unified-secret") {
		t.Fatalf("create model channel=%d %s", created.Code, created.Body.String())
	}
	discovered := request(t, s, http.MethodPost, "/control/v1/models/channels/unified/discover", nil)
	if discovered.Code != http.StatusOK || !strings.Contains(discovered.Body.String(), "unified-model") || strings.Contains(discovered.Body.String(), "unified-secret") {
		t.Fatalf("discover model channel=%d %s", discovered.Code, discovered.Body.String())
	}
	profiles := request(t, s, http.MethodGet, "/control/v1/agent/profiles", nil)
	if profiles.Code != http.StatusOK || !strings.Contains(profiles.Body.String(), "telegram-group") || strings.Contains(profiles.Body.String(), "apiKey") {
		t.Fatalf("agent profiles=%d %s", profiles.Code, profiles.Body.String())
	}
	completion := request(t, s, http.MethodPost, "/control/v1/agent/complete", map[string]any{"profileId": "console", "messages": []map[string]string{{"role": "user", "content": "你好"}}, "maxTokens": 64})
	if completion.Code != http.StatusOK || !strings.Contains(completion.Body.String(), "统一中心回复") || strings.Contains(completion.Body.String(), "unified-secret") {
		t.Fatalf("unified completion=%d %s", completion.Code, completion.Body.String())
	}
}

func TestModelRouteUpdateIsVersionedAndKeepsObserverBoundToModeration(t *testing.T) {
	s := setupUnifiedModelServer(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"qwen-primary"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer upstream.Close()
	created := request(t, s, http.MethodPost, "/control/v1/models/channels", map[string]any{"expectedVersion": 1, "channel": map[string]any{"id": "gateway", "name": "gateway", "baseUrl": upstream.URL + "/v1", "defaultModel": "qwen-primary", "apiKey": "secret", "enabled": true, "default": true, "timeoutSeconds": 5, "maxTokens": 64}})
	if created.Code != http.StatusCreated {
		t.Fatalf("create model channel=%d %s", created.Code, created.Body.String())
	}
	discovered := request(t, s, http.MethodPost, "/control/v1/models/channels/gateway/discover", nil)
	if discovered.Code != http.StatusOK {
		t.Fatalf("discover model=%d %s", discovered.Code, discovered.Body.String())
	}
	var profile struct {
		Data struct {
			Version int64 `json:"version"`
		} `json:"data"`
	}
	if err := json.Unmarshal(discovered.Body.Bytes(), &profile); err != nil {
		t.Fatal(err)
	}
	version := profile.Data.Version
	observer := request(t, s, http.MethodPatch, "/control/v1/models/routes/moderation-observer", map[string]any{"expectedVersion": version, "route": map[string]any{"enabled": true, "primary": map[string]any{"channelId": "gateway", "modelId": "qwen-primary"}, "fallback": []any{}}})
	if observer.Code != http.StatusOK {
		t.Fatalf("update observer route=%d %s", observer.Code, observer.Body.String())
	}
	var final struct {
		Data model.Profile `json:"data"`
	}
	if err := json.Unmarshal(observer.Body.Bytes(), &final); err != nil {
		t.Fatal(err)
	}
	for _, route := range final.Data.Routes {
		if route.ID == "moderation-observer" && (!route.Enabled || route.Primary != (model.ModelRef{ChannelID: "gateway", ModelID: "qwen-primary"}) || len(route.Fallback) != 0) {
			t.Fatalf("observer route violated safe-boundary contract: %+v", route)
		}
		if route.ID == "moderation" && len(route.Fallback) != 0 {
			t.Fatalf("moderation route gained semantic fallback: %+v", route)
		}
	}
	stale := request(t, s, http.MethodPatch, "/control/v1/models/routes/moderation-observer", map[string]any{"expectedVersion": version, "route": map[string]any{"enabled": false}})
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale route update should conflict, got %d %s", stale.Code, stale.Body.String())
	}
}

func TestLegacyAgentServiceProjectionFollowsModelCenterSwitch(t *testing.T) {
	s := setupUnifiedModelServer(t)
	created := request(t, s, http.MethodPost, "/control/v1/models/channels", map[string]any{
		"expectedVersion": 1,
		"channel": map[string]any{
			"id": "unified", "name": "统一渠道", "baseUrl": "http://127.0.0.1:19001/v1",
			"defaultModel": "first-model", "enabled": true, "default": true,
			"timeoutSeconds": 5, "maxTokens": 64,
		},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create model channel=%d %s", created.Code, created.Body.String())
	}
	getServices := func() agent.Profile {
		t.Helper()
		got := request(t, s, http.MethodGet, "/control/v1/agent/services", nil)
		if got.Code != http.StatusOK {
			t.Fatalf("agent services=%d %s", got.Code, got.Body.String())
		}
		var payload struct {
			Data agent.Profile `json:"data"`
		}
		if err := json.Unmarshal(got.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload.Data
	}
	profile := getServices()
	if len(profile.Services) != 1 || profile.Services[0].Model != "first-model" {
		t.Fatalf("legacy Agent projection did not expose the model-center model: %+v", profile.Services)
	}
	if _, err := model.UpsertChannel(2, model.ChannelInput{ID: "unified", Name: "统一渠道", BaseURL: "http://127.0.0.1:19001/v1", DefaultModel: "second-model", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 64}); err != nil {
		t.Fatal(err)
	}
	profile = getServices()
	if len(profile.Services) != 1 || profile.Services[0].Model != "second-model" {
		t.Fatalf("legacy Agent projection did not follow the model-center switch: %+v", profile.Services)
	}
}

func TestGlobalAgentScenariosReferenceModelHarnesses(t *testing.T) {
	s := setupUnifiedModelServer(t)
	scenarios := request(t, s, http.MethodGet, "/control/v1/agent/scenarios", nil)
	if scenarios.Code != http.StatusOK {
		t.Fatalf("scenarios=%d %s", scenarios.Code, scenarios.Body.String())
	}
	var scenarioPayload struct {
		ResourceVersion int64 `json:"resourceVersion"`
		Data            struct {
			Scenarios []agent.AgentScenario `json:"scenarios"`
		} `json:"data"`
	}
	if err := json.Unmarshal(scenarios.Body.Bytes(), &scenarioPayload); err != nil {
		t.Fatal(err)
	}
	if len(scenarioPayload.Data.Scenarios) != 3 || scenarioPayload.ResourceVersion != 1 {
		t.Fatalf("unexpected global scenarios: %s", scenarios.Body.String())
	}
	for _, scenario := range scenarioPayload.Data.Scenarios {
		if strings.Contains(scenario.Name, "-100") || scenario.HarnessRef == "" {
			t.Fatalf("scenario contains group state or no Harness: %+v", scenario)
		}
	}

	models := request(t, s, http.MethodGet, "/control/v1/models", nil)
	if models.Code != http.StatusOK || !strings.Contains(models.Body.String(), "console-config") || !strings.Contains(models.Body.String(), "group-chat") {
		t.Fatalf("model center missing built-in Harnesses: %d %s", models.Code, models.Body.String())
	}
	if strings.Contains(models.Body.String(), "apiKey") {
		t.Fatalf("model center exposed a credential field: %s", models.Body.String())
	}

	updated := request(t, s, http.MethodPatch, "/control/v1/agent/scenarios/group-chat", map[string]any{
		"expectedVersion": scenarioPayload.ResourceVersion,
		"scenario":        map[string]any{"id": "group-chat", "name": "全局群聊", "scenario": "group-chat", "mode": "confirm", "enabled": true, "harnessRef": "group-chat"},
	})
	if updated.Code != http.StatusOK || !strings.Contains(updated.Body.String(), "全局群聊") || strings.Contains(updated.Body.String(), "-100") {
		t.Fatalf("scenario update=%d %s", updated.Code, updated.Body.String())
	}
	if deleted := request(t, s, http.MethodDelete, "/control/v1/agent/scenarios/group-chat", map[string]any{"expectedVersion": 2}); deleted.Code != http.StatusUnprocessableEntity {
		t.Fatalf("built-in scenario delete should be rejected: %d %s", deleted.Code, deleted.Body.String())
	}
}

func TestAgentServiceModelSelectionUsesModelCenterChannels(t *testing.T) {
	s := setupUnifiedModelServer(t)
	created := request(t, s, http.MethodPost, "/control/v1/models/channels", map[string]any{
		"expectedVersion": 1,
		"channel": map[string]any{
			"id": "unified", "name": "统一渠道", "baseUrl": "http://127.0.0.1:19001/v1",
			"defaultModel": "agent-model", "enabled": true, "default": true,
			"timeoutSeconds": 5, "maxTokens": 64,
		},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create model channel=%d %s", created.Code, created.Body.String())
	}
	var createdPayload struct {
		ResourceVersion int64 `json:"resourceVersion"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &createdPayload); err != nil {
		t.Fatal(err)
	}
	selected := request(t, s, http.MethodPatch, "/control/v1/agent/services/private-chat/model", map[string]any{
		"expectedVersion": createdPayload.ResourceVersion,
		"selection":       map[string]any{"followDefault": false, "channelId": "unified", "modelId": "agent-model"},
	})
	if selected.Code != http.StatusOK {
		t.Fatalf("select Agent model=%d %s", selected.Code, selected.Body.String())
	}
	var selectedPayload struct {
		ResourceVersion int64         `json:"resourceVersion"`
		Data            model.Profile `json:"data"`
	}
	if err := json.Unmarshal(selected.Body.Bytes(), &selectedPayload); err != nil {
		t.Fatal(err)
	}
	var private model.PublicHarness
	for _, harness := range selectedPayload.Data.Harnesses {
		if harness.ID == "private-chat" {
			private = harness
			break
		}
	}
	if private.RouteID != "agent-harness-private-chat" {
		t.Fatalf("Agent service did not receive a dedicated model-center route: %+v", private)
	}
	found := false
	for _, route := range selectedPayload.Data.Routes {
		if route.ID == private.RouteID {
			if route.Primary.ChannelID != "unified" || route.Primary.ModelID != "agent-model" {
				t.Fatalf("selected route points to the wrong model: %+v", route)
			}
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("selected route was not returned in the model-center profile: %s", selected.Body.String())
	}
	invalid := request(t, s, http.MethodPatch, "/control/v1/agent/services/private-chat/model", map[string]any{
		"expectedVersion": selectedPayload.ResourceVersion,
		"selection":       map[string]any{"followDefault": false, "channelId": "unified", "modelId": "not-in-model-center"},
	})
	if invalid.Code != http.StatusUnprocessableEntity || !strings.Contains(invalid.Body.String(), "模型未在渠道") {
		t.Fatalf("unregistered model selection should be rejected: %d %s", invalid.Code, invalid.Body.String())
	}
}

func TestProfilesExposeNoBanGroupsFromTheSameSource(t *testing.T) {
	common.SetConfig(&common.Config{ManagedGroups: []common.GroupEntry{{ID: -1001223210400, Name: "中国群"}}})
	common.InitForAllGroups([]common.GroupEntry{{ID: -1001223210400, Name: "中国群"}})
	common.SetModeration(-1001223210400, true)
	s := New("127.0.0.1:0", "test-token")
	profile := request(t, s, http.MethodGet, "/control/v1/groups/-1001223210400/profile", nil)
	if profile.Code != 200 {
		t.Fatalf("profile=%d %s", profile.Code, profile.Body.String())
	}
	var p map[string]any
	_ = json.Unmarshal(profile.Body.Bytes(), &p)
	if p["data"].(map[string]any)["noBan"] != true {
		t.Fatalf("group profile should expose noBan=true: %s", profile.Body.String())
	}
	system := request(t, s, http.MethodGet, "/control/v1/system/profile", nil)
	if system.Code != 200 {
		t.Fatalf("system profile=%d %s", system.Code, system.Body.String())
	}
	var sp map[string]any
	_ = json.Unmarshal(system.Body.Bytes(), &sp)
	groups := sp["data"].(map[string]any)["noBanGroups"].([]any)
	if len(groups) != 1 || groups[0].(float64) != -1001223210400 {
		t.Fatalf("system profile noBanGroups mismatch: %s", system.Body.String())
	}
}

func TestChangeSetIsTheOnlyPublishPath(t *testing.T) {
	s := setupServer(t)
	version := common.GetBotSettings().Version
	created := request(t, s, http.MethodPost, "/control/v1/change-sets", map[string]any{"scope": "group", "targetId": -1001, "expectedVersion": version, "patch": map[string]any{"protection": map[string]any{"captcha": map[string]any{"enabled": false}}}, "note": "测试统一发布"})
	if created.Code != 201 {
		t.Fatalf("create=%d %s", created.Code, created.Body.String())
	}
	var payload struct {
		Data ChangeSet `json:"data"`
	}
	_ = json.Unmarshal(created.Body.Bytes(), &payload)
	published := request(t, s, http.MethodPost, "/control/v1/change-sets/"+payload.Data.ID+"/publish", map[string]any{"confirm": false})
	if published.Code != 200 {
		t.Fatalf("publish=%d %s", published.Code, published.Body.String())
	}
	if admin.GetCaptcha(-1001).Enabled {
		t.Fatal("captcha change did not reach bot-owned state")
	}
	if common.GetBotSettings().Version != version+1 {
		t.Fatal("resource version was not advanced")
	}
}

func TestPolicyChangeRequiresConfirmation(t *testing.T) {
	s := setupServer(t)
	version := common.GetBotSettings().Version
	created := request(t, s, http.MethodPost, "/control/v1/change-sets", map[string]any{"scope": "group", "targetId": -1001, "expectedVersion": version, "patch": map[string]any{"policyBinding": map[string]any{"template": "standard", "overrides": map[string]any{}}}})
	var payload struct {
		Data ChangeSet `json:"data"`
	}
	_ = json.Unmarshal(created.Body.Bytes(), &payload)
	published := request(t, s, http.MethodPost, "/control/v1/change-sets/"+payload.Data.ID+"/publish", map[string]any{"confirm": false})
	if published.Code != 428 {
		t.Fatalf("expected 428, got %d: %s", published.Code, published.Body.String())
	}
}

func TestRejectedGroupPolicyChangeDoesNotMutatePublishedSettings(t *testing.T) {
	s := setupServer(t)
	before := common.GetBotSettings()
	beforeBinding, existedBefore := before.Groups["-1001"]

	created := request(t, s, http.MethodPost, "/control/v1/change-sets", map[string]any{
		"scope": "group", "targetId": -1001, "expectedVersion": before.Version,
		"patch": map[string]any{
			"policyBinding": map[string]any{
				"template": "standard",
				"overrides": map[string]any{
					"punishment": map[string]any{"vote_limit": 1},
				},
			},
		},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create=%d %s", created.Code, created.Body.String())
	}
	var payload struct {
		Data ChangeSet `json:"data"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	published := request(t, s, http.MethodPost, "/control/v1/change-sets/"+payload.Data.ID+"/publish", map[string]any{"confirm": true})
	if published.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid policy must be rejected, got %d: %s", published.Code, published.Body.String())
	}

	after := common.GetBotSettings()
	if after.Version != before.Version {
		t.Fatalf("rejected policy advanced version: got=%d want=%d", after.Version, before.Version)
	}
	afterBinding, existedAfter := after.Groups["-1001"]
	if existedAfter != existedBefore || !reflect.DeepEqual(afterBinding, beforeBinding) {
		t.Fatalf("rejected policy leaked into published settings: before=%#v after=%#v", beforeBinding, afterBinding)
	}
}

func TestGroupModerationStateUsesSystemChangeSet(t *testing.T) {
	s := setupServer(t)
	version := common.GetBotSettings().Version
	created := request(t, s, http.MethodPost, "/control/v1/change-sets", map[string]any{
		"scope": "system", "expectedVersion": version,
		"patch": map[string]any{"groupStates": map[string]bool{"-1001": false}},
		"note":  "关闭测试群审核",
	})
	if created.Code != 201 {
		t.Fatalf("create=%d %s", created.Code, created.Body.String())
	}
	var payload struct {
		Data ChangeSet `json:"data"`
	}
	_ = json.Unmarshal(created.Body.Bytes(), &payload)
	if got := request(t, s, http.MethodPost, "/control/v1/change-sets/"+payload.Data.ID+"/publish", map[string]any{"confirm": false}); got.Code != 428 {
		t.Fatalf("expected confirmation, got %d", got.Code)
	}
	if got := request(t, s, http.MethodPost, "/control/v1/change-sets/"+payload.Data.ID+"/publish", map[string]any{"confirm": true}); got.Code != 200 {
		t.Fatalf("publish=%d %s", got.Code, got.Body.String())
	}
	if common.IsModerationEnabled(-1001) {
		t.Fatal("ChangeSet 发布后群审核仍为开启")
	}
	profile := request(t, s, http.MethodGet, "/control/v1/groups/-1001/profile", nil)
	var p map[string]any
	_ = json.Unmarshal(profile.Body.Bytes(), &p)
	if p["data"].(map[string]any)["moderationEnabled"] != false {
		t.Fatalf("群 profile 未反映审核开关: %s", profile.Body.String())
	}
}

func TestGroupModerationStateRejectsUnknownGroup(t *testing.T) {
	s := setupServer(t)
	version := common.GetBotSettings().Version
	created := request(t, s, http.MethodPost, "/control/v1/change-sets", map[string]any{
		"scope": "system", "expectedVersion": version,
		"patch": map[string]any{"groupStates": map[string]bool{"-1999": false}},
	})
	var payload struct {
		Data ChangeSet `json:"data"`
	}
	_ = json.Unmarshal(created.Body.Bytes(), &payload)
	if got := request(t, s, http.MethodPost, "/control/v1/change-sets/"+payload.Data.ID+"/publish", map[string]any{"confirm": true}); got.Code != 422 {
		t.Fatalf("unknown group should be rejected, got %d: %s", got.Code, got.Body.String())
	}
}
