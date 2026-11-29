package controlapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"tg-go-bot/internal/agent"
	"tg-go-bot/internal/model"
)

func TestModelHarnessTestEndpointAndPolicySync(t *testing.T) {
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

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = w.Write([]byte(`{"data":[{"id":"test-model","owned_by":"test"},{"id":"compare-model","owned_by":"test"}]}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"category\":\"ad\",\"confidence\":0.96,\"reason\":\"广告引流\"}"}}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	p := model.PublicProfile()
	p, err := model.UpsertChannel(p.Version, model.ChannelInput{
		ID:             "test-gw",
		Name:           "测试网关",
		Provider:       "openai-compatible",
		BaseURL:        upstream.URL + "/v1",
		DefaultModel:   "test-model",
		APIKey:         "sk-test-token",
		Enabled:        true,
		Default:        true,
		TimeoutSeconds: 10,
		MaxTokens:      256,
		Temperature:    0.1,
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err = model.Discover(context.Background(), "test-gw")
	if err != nil {
		t.Fatal(err)
	}
	p, err = model.UpsertRoute(p.Version, model.RouteInput{
		ID:      "moderation",
		Name:    "内容审核",
		Enabled: true,
		Primary: model.ModelRef{ChannelID: "test-gw", ModelID: "test-model"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Test configurable fallback chain via SelectHarnessModel
	p, err = model.SelectHarnessModel(p.Version, "private-chat", model.HarnessModelSelection{
		FollowDefault: false,
		ChannelID:     "test-gw",
		ModelID:       "test-model",
		HasFallback:   true,
		Fallback:      []model.ModelRef{{ChannelID: "test-gw", ModelID: "compare-model"}},
	})
	if err != nil {
		t.Fatalf("SelectHarnessModel with fallback failed: %v", err)
	}
	foundFallback := false
	for _, r := range p.Routes {
		if r.ID == "agent-harness-private-chat" && len(r.Fallback) == 1 && r.Fallback[0].ModelID == "compare-model" {
			foundFallback = true
		}
	}
	if !foundFallback {
		t.Fatalf("expected custom fallback compare-model on private-chat route, got routes=%+v", p.Routes)
	}

	// 2. Test POST /control/v1/models/harnesses/ban-judgement/test with A/B compare
	rec := request(t, s, http.MethodPost, "/control/v1/models/harnesses/ban-judgement/test", map[string]any{
		"message": "加V领福利",
		"compare": map[string]string{"channelId": "test-gw", "modelId": "compare-model"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data struct {
			OK        bool   `json:"ok"`
			HarnessID string `json:"harnessId"`
			ModelID   string `json:"modelId"`
			Output    string `json:"output"`
			Compare   *struct {
				OK      bool   `json:"ok"`
				ModelID string `json:"modelId"`
				Output  string `json:"output"`
			} `json:"compare"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Data.OK || resp.Data.HarnessID != "ban-judgement" || resp.Data.ModelID != "test-model" || !strings.Contains(resp.Data.Output, "ad") {
		t.Fatalf("unexpected harness test response: %+v", resp.Data)
	}
	if resp.Data.Compare == nil || !resp.Data.Compare.OK || resp.Data.Compare.ModelID != "compare-model" {
		t.Fatalf("expected valid A/B compare response, got %+v", resp.Data.Compare)
	}

	// 3. Verify per-harness runtime metrics recorded
	rt := model.RuntimeStatus()
	hm, ok := rt.Harnesses["ban-judgement"]
	if !ok || hm.Requests < 2 || hm.Successes < 2 {
		t.Fatalf("expected per-harness metrics for ban-judgement >=2, got %+v", rt.Harnesses)
	}

	// 4. Test agent.UpdatePolicy single-source sync + quotas & allowed groups
	pol := agent.PublicProfile()
	nextPolicy := pol.Policy
	nextPolicy.Enabled = true
	nextPolicy.PrivateEnabled = true
	nextPolicy.GroupEnabled = false
	nextPolicy.AllowedGroups = []int64{-100123456}
	nextPolicy.UserCooldownSeconds = 15
	nextPolicy.UserDailyLimit = 20
	updatedPol, err := agent.UpdatePolicy(pol.Version, nextPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if updatedPol.Policy.UserCooldownSeconds != 15 || updatedPol.Policy.UserDailyLimit != 20 || len(updatedPol.Policy.AllowedGroups) != 1 {
		t.Fatalf("expected updated quotas/allowedGroups persisted, got %+v", updatedPol.Policy)
	}
	priv, ok := agent.GetAgentScenario(agent.ScenarioPrivateChat)
	if !ok || !priv.Enabled {
		t.Fatalf("expected private-chat scenario enabled after policy sync, got %+v (ok=%v)", priv, ok)
	}
	grp, ok := agent.GetAgentScenario(agent.ScenarioGroupChat)
	if !ok || grp.Enabled {
		t.Fatalf("expected group-chat scenario disabled after policy sync, got %+v (ok=%v)", grp, ok)
	}
}
