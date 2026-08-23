package controlapi

import (
	"bytes"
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

func TestHealthAndMetricsExposeIndependentComponentAndBusinessProjections(t *testing.T) {
	s := setupServer(t)
	SetComponentHealth("polling", "degraded", "test disconnect")
	health := request(t, s, http.MethodGet, "/control/v1/health", nil)
	if health.Code != http.StatusOK || !strings.Contains(health.Body.String(), `"key":"polling"`) || !strings.Contains(health.Body.String(), `"status":"degraded"`) {
		t.Fatalf("health projection=%d %s", health.Code, health.Body.String())
	}
	metrics := request(t, s, http.MethodGet, "/control/v1/metrics", nil)
	if metrics.Code != http.StatusOK || !strings.Contains(metrics.Body.String(), `"business"`) || !strings.Contains(metrics.Body.String(), `"modelFallbackRate"`) {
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
		response := request(t, s, item.method, item.target, map[string]any{"apiKey": "control-secret"})
		if response.Code != http.StatusGone || strings.Contains(response.Body.String(), "control-secret") {
			t.Fatalf("legacy service write should be migrated: %s %s => %d %s", item.method, item.target, response.Code, response.Body.String())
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
