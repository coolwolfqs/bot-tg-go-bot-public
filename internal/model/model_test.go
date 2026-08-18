package model

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChannelSecretsStayOutOfPublicRegistry(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	dir := t.TempDir()
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	profile, err := UpsertChannel(1, ChannelInput{ID: "gateway", Name: "测试网关", BaseURL: "http://127.0.0.1:19001/v1?token=bad"})
	if err == nil {
		// Keep the compiler honest if the input shape changes; the actual
		// validation assertion below uses the supported request.
		t.Fatal("expected invalid input")
	}
	profile, err = UpsertChannel(1, ChannelInput{ID: "gateway", Name: "测试网关", BaseURL: "http://127.0.0.1:19001/v1", DefaultModel: "model-a", APIKey: "secret-token", Enabled: true, Default: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(profile.Channels) != 1 || !profile.Channels[0].APIKeyConfigured {
		t.Fatalf("unexpected public profile: %+v", profile)
	}
	publicRaw, err := os.ReadFile(filepath.Join(dir, "model-registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(publicRaw), "secret-token") || strings.Contains(string(publicRaw), "api_key") {
		t.Fatalf("public registry leaked secret: %s", publicRaw)
	}
	secretRaw, err := os.ReadFile(filepath.Join(dir, "model-secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(secretRaw), "secret-token") {
		t.Fatalf("secret store did not contain key: %s", secretRaw)
	}
	var public map[string]any
	if err := json.Unmarshal(publicRaw, &public); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoveryAndCentralFallback(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	calls := make([]string, 0)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"primary-model","owned_by":"test"},{"id":"backup-model"}]}`))
			return
		}
		var request struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&request)
		calls = append(calls, request.Model)
		w.Header().Set("Content-Type", "application/json")
		if request.Model == "primary-model" {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":null,"reasoning_content":"hidden"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"central success"}}]}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	first, err := UpsertChannel(1, ChannelInput{ID: "primary", Name: "主渠道", BaseURL: server.URL + "/v1", DefaultModel: "primary-model", APIKey: "secret", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 64})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertChannel(first.Version, ChannelInput{ID: "backup", Name: "备用渠道", BaseURL: server.URL + "/v1", DefaultModel: "backup-model", APIKey: "secret", Enabled: true, Default: false, TimeoutSeconds: 5, MaxTokens: 64}); err != nil {
		t.Fatal(err)
	}
	profile, err := Discover(context.Background(), "primary")
	if err != nil || len(profile.Models) != 2 {
		t.Fatalf("discovery failed: err=%v profile=%+v", err, profile)
	}
	result, err := Complete(context.Background(), CompletionRequest{ChannelID: "primary", Messages: []Message{{Role: "user", Content: "hello"}}, MaxTokens: 64})
	if err != nil {
		t.Fatal(err)
	}
	if result.ChannelID != "backup" || result.ModelID != "backup-model" || !result.Fallback || result.Content != "central success" {
		t.Fatalf("unexpected fallback result: %+v", result)
	}
	if len(calls) != 2 || calls[0] != "primary-model" || calls[1] != "backup-model" {
		t.Fatalf("unexpected provider calls: %v", calls)
	}
	status := RuntimeStatus()
	if status.Requests != 1 || status.Successes != 1 || status.Fallbacks != 1 || status.Failures != 0 || status.InvalidResponses != 1 {
		t.Fatalf("unexpected model runtime status: %+v", status)
	}
}

func TestHarnessUsesCentralRouteAndSurvivesChannelDisable(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	var received providerRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("decode provider request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"Harness 统一调用成功"}}]}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	profile, err := UpsertChannel(1, ChannelInput{ID: "gateway", Name: "统一渠道", BaseURL: server.URL + "/v1", DefaultModel: "central-model", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 64})
	if err != nil {
		t.Fatal(err)
	}
	profile, err = UpsertHarness(profile.Version, HarnessInput{ID: "custom-review", Name: "自定义复核", RouteID: "agent-default", SystemPrompt: "只做审阅", OutputSchema: "JSON object", Tools: []string{"group.read"}, ContextScope: "runtime-context", MaxTurns: 4, MaxTokens: 64, Temperature: .1, RequireConfirmation: true})
	if err != nil {
		t.Fatal(err)
	}
	result, err := Complete(context.Background(), CompletionRequest{HarnessID: "custom-review", Messages: []Message{{Role: "user", Content: "请检查"}}})
	if err != nil {
		t.Fatal(err)
	}
	if result.ChannelID != "gateway" || result.ModelID != "central-model" || result.Content != "Harness 统一调用成功" {
		t.Fatalf("unexpected Harness result: %+v", result)
	}
	if received.Model != "central-model" || received.MaxTokens != 64 || received.Temperature == nil || *received.Temperature != .1 {
		t.Fatalf("Harness runtime defaults were not applied: %+v", received)
	}
	if len(received.Messages) != 2 || !strings.Contains(received.Messages[0].Content, "只做审阅") || !strings.Contains(received.Messages[0].Content, "runtime-context") || !strings.Contains(received.Messages[0].Content, "group.read") || !strings.Contains(received.Messages[0].Content, "JSON object") || !strings.Contains(received.Messages[0].Content, "必须先输出计划") {
		t.Fatalf("Harness contract was not injected: %+v", received.Messages)
	}

	disabled, err := UpsertChannel(profile.Version, ChannelInput{ID: "gateway", Name: "统一渠道", BaseURL: server.URL + "/v1", DefaultModel: "central-model", Enabled: false, Default: false, TimeoutSeconds: 5, MaxTokens: 64})
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range disabled.Routes {
		if route.ID == "moderation" || route.ID == "agent-default" {
			if route.Enabled {
				t.Fatalf("built-in route should be disabled with no enabled channel: %+v", route)
			}
		}
	}
	if _, err := Complete(context.Background(), CompletionRequest{HarnessID: "custom-review", Messages: []Message{{Role: "user", Content: "请检查"}}}); err == nil || !strings.Contains(err.Error(), "路由未启用") {
		t.Fatalf("expected disabled central route error, got %v", err)
	}
}

func TestBuiltInRoutesUseDiscoveredSameChannelFallbacks(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	dir := t.TempDir()
	registry := `{"version":1,"channels":[{"id":"gateway","name":"统一网关","base_url":"http://127.0.0.1:19001/v1","enabled":true,"default":true,"default_model":"mimo-v2.5","timeout_seconds":5,"max_tokens":800}],"catalog":[{"channelId":"gateway","id":"mimo-v2.5","available":true},{"channelId":"gateway","id":"deepseek-v4-flash","available":true},{"channelId":"gateway","id":"Hermes3.6-35B-A3B","available":true}]}`
	if err := os.WriteFile(filepath.Join(dir, "model-registry.json"), []byte(registry), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	for _, routeID := range []string{"moderation", "agent-default"} {
		var route Route
		for _, candidate := range Snapshot().Routes {
			if candidate.ID == routeID {
				route = candidate
				break
			}
		}
		if len(route.Fallback) < 2 || route.Fallback[0].ModelID != "deepseek-v4-flash" || route.Fallback[1].ModelID != "Hermes3.6-35B-A3B" {
			t.Fatalf("built-in route %s missing same-channel fallback order: %+v", routeID, route)
		}
	}
}

func TestLegacyAgentProfilesMigrateIntoModelCenter(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	dir := t.TempDir()
	legacyServices := `{"version":1,"services":[{"id":"legacy","name":"旧服务","provider":"openai-compatible","baseUrl":"http://127.0.0.1:19001/v1","model":"legacy-model","apiKey":"legacy-secret","enabled":true,"default":true,"timeoutSeconds":5,"maxTokens":64}]}`
	legacyProfiles := `{"version":4,"profiles":[{"id":"telegram-private","name":"旧私聊","scenario":"private","mode":"confirm","enabled":true,"model":{"channelId":"legacy","modelId":"legacy-model"},"fallback":[],"harness":{"contextScope":"private-chat","maxTurns":3,"maxTokens":64,"temperature":0.2,"requireConfirmation":true}}]}`
	if err := os.WriteFile(filepath.Join(dir, "agent-services.json"), []byte(legacyServices), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent-profiles.json"), []byte(legacyProfiles), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	private, ok := GetHarness("private-chat")
	if !ok || private.RouteID != "agent-private" || private.ContextScope != "private-chat" {
		t.Fatalf("legacy private Harness was not migrated: %+v ok=%t", private, ok)
	}
	publicRaw, err := os.ReadFile(filepath.Join(dir, "model-registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(publicRaw), "legacy-secret") || strings.Contains(string(publicRaw), "apiKey") {
		t.Fatalf("migration leaked secret into registry: %s", publicRaw)
	}
	secretRaw, err := os.ReadFile(filepath.Join(dir, "model-secrets.json"))
	if err != nil || !strings.Contains(string(secretRaw), "legacy-secret") {
		t.Fatalf("migration did not preserve secret in secret store: err=%v body=%s", err, secretRaw)
	}
}

func TestModelCircuitStopsRepeatedProviderFailures(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"upstream unavailable"}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertChannel(1, ChannelInput{ID: "unstable", Name: "不稳定渠道", BaseURL: server.URL + "/v1", DefaultModel: "unstable-model", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 64}); err != nil {
		t.Fatal(err)
	}
	request := CompletionRequest{ChannelID: "unstable", Messages: []Message{{Role: "user", Content: "hello"}}, MaxTokens: 64}
	for i := 0; i < modelCircuitFailures; i++ {
		if _, err := Complete(context.Background(), request); err == nil {
			t.Fatalf("attempt %d unexpectedly succeeded", i+1)
		}
	}
	if calls != modelCircuitFailures {
		t.Fatalf("expected %d provider calls, got %d", modelCircuitFailures, calls)
	}
	if _, err := Complete(context.Background(), request); err == nil {
		t.Fatal("circuit-open request unexpectedly succeeded")
	}
	if calls != modelCircuitFailures {
		t.Fatalf("circuit should stop provider call, got %d calls", calls)
	}
	status := RuntimeStatus()
	if status.OpenCircuits != 1 || status.Failures != modelCircuitFailures+1 {
		t.Fatalf("unexpected circuit runtime status: %+v", status)
	}
}

func TestModelRuntimeRejectsWhenBoundedQueueIsFull(t *testing.T) {
	ResetForTest()
	t.Cleanup(func() {
		for len(modelRuntime.queue) > 0 {
			<-modelRuntime.queue
		}
		for len(modelRuntime.slots) > 0 {
			<-modelRuntime.slots
		}
		ResetForTest()
	})
	dir := t.TempDir()
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertChannel(1, ChannelInput{ID: "busy", Name: "繁忙渠道", BaseURL: "http://127.0.0.1:19001/v1", DefaultModel: "busy-model", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 64}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < cap(modelRuntime.slots); i++ {
		modelRuntime.slots <- struct{}{}
	}
	for i := 0; i < cap(modelRuntime.queue); i++ {
		modelRuntime.queue <- struct{}{}
	}
	_, err := Complete(context.Background(), CompletionRequest{ChannelID: "busy", Messages: []Message{{Role: "user", Content: "hello"}}, MaxTokens: 64})
	if !IsBusy(err) {
		t.Fatalf("expected bounded runtime busy error, got %v", err)
	}
	if RuntimeStatus().BusyRejects != 1 {
		t.Fatalf("expected one busy rejection, got %+v", RuntimeStatus())
	}
}
