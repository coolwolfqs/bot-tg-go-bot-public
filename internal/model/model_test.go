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

func TestObserverRouteBootstrapAndVersionedSafeUpdate(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	dir := t.TempDir()
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	profile, err := UpsertChannel(1, ChannelInput{ID: "gateway", Name: "gateway", BaseURL: "http://127.0.0.1:19001/v1", DefaultModel: "qwen", APIKey: "secret", Enabled: true, Default: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(profile.Routes) < 2 {
		t.Fatalf("default routes missing observer: %+v", profile.Routes)
	}
	profile, err = UpsertRoute(profile.Version, RouteInput{ID: "moderation", Enabled: true, Primary: ModelRef{ChannelID: "gateway", ModelID: "qwen"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertRoute(profile.Version-1, RouteInput{ID: "moderation-observer", Enabled: true, Primary: ModelRef{ChannelID: "gateway", ModelID: "qwen"}}); err == nil {
		t.Fatal("stale route update must conflict")
	}
	profile, err = UpsertRoute(profile.Version, RouteInput{ID: "moderation-observer", Enabled: true, Primary: ModelRef{ChannelID: "gateway", ModelID: "qwen"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range profile.Routes {
		if route.ID == "moderation-observer" && (!route.Enabled || route.Primary.ModelID != "qwen" || len(route.Fallback) != 0) {
			t.Fatalf("unsafe observer route: %+v", route)
		}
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
	primaryCatalogCount := 0
	for _, item := range profile.Models {
		if item.ChannelID == "primary" {
			primaryCatalogCount++
		}
	}
	if err != nil || primaryCatalogCount != 2 {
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

func TestDiscoveryPreservesMissingConfiguredModelAsUnavailable(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"provider-model","owned_by":"test"}]}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	profile, err := UpsertChannel(1, ChannelInput{ID: "gateway", Name: "统一网关", BaseURL: server.URL + "/v1", DefaultModel: "configured-model", APIKey: "secret", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 128})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Discover(context.Background(), "gateway"); err != nil {
		t.Fatal(err)
	}
	profile = PublicProfile()
	var provider, configured Catalog
	for _, item := range profile.Models {
		if item.ID == "provider-model" {
			provider = item
		}
		if item.ID == "configured-model" {
			configured = item
		}
	}
	if !provider.Available || provider.Source != "provider" {
		t.Fatalf("provider model was not marked as discovered: %+v", provider)
	}
	if configured.Available || configured.Source != "configured" || configured.AvailabilityReason != "provider_did_not_return_model" {
		t.Fatalf("missing configured model was not made explicit: %+v", configured)
	}
	if len(profile.Models) != 2 {
		t.Fatalf("unexpected catalog after discovery: %+v", profile.Models)
	}
	if len(profile.Channels) != 1 || profile.Channels[0].DefaultModel != "configured-model" {
		t.Fatalf("discovery rewrote the configured default model: %+v", profile.Channels)
	}
	var moderation Route
	for _, route := range profile.Routes {
		if route.ID == "moderation" {
			moderation = Route{ID: route.ID, Name: route.Name, Enabled: route.Enabled, Primary: route.Primary, Fallback: append([]ModelRef(nil), route.Fallback...)}
			break
		}
	}
	if len(moderation.Fallback) != 0 {
		t.Fatalf("moderation route must not fall back from an unavailable primary: %+v", profile.Routes)
	}
}

func TestLoadPreservesConfiguredReferenceWhenCatalogIsStale(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	dir := t.TempDir()
	registry := `{"version":7,"channels":[{"id":"gateway","name":"统一网关","base_url":"http://127.0.0.1:19001/v1","enabled":true,"default":true,"default_model":"missing-model","timeout_seconds":5,"max_tokens":128}],"catalog":[{"channelId":"gateway","id":"provider-model","available":true}]}`
	if err := os.WriteFile(filepath.Join(dir, "model-registry.json"), []byte(registry), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	profile := PublicProfile()
	found := false
	for _, item := range profile.Models {
		if item.ID == "missing-model" {
			found = true
			if item.Available || item.Source != "configured" {
				t.Fatalf("stale configured model should be unavailable: %+v", item)
			}
		}
	}
	if !found {
		t.Fatalf("configured model disappeared from public profile: %+v", profile.Models)
	}
	persisted, err := os.ReadFile(filepath.Join(dir, "model-registry.json"))
	if err != nil || !strings.Contains(string(persisted), "provider_did_not_return_model") {
		t.Fatalf("stale reference was not persisted for diagnosis: err=%v body=%s", err, persisted)
	}
}

func TestDiscoveryDoesNotReplaceConfiguredDefaultFromLoadedRegistry(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"provider-model"}]}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	registry := `{"version":4167,"channels":[{"id":"gateway","name":"统一网关","base_url":"PLACEHOLDER","enabled":true,"default":true,"default_model":"configured-model","timeout_seconds":45,"max_tokens":800,"temperature":0.2}],"catalog":[{"channelId":"gateway","id":"old-model","available":true}],"routes":[{"id":"moderation","name":"内容审核","enabled":true,"primary":{"channelId":"gateway","modelId":"configured-model"},"fallback":[]}]}`
	registry = strings.ReplaceAll(registry, "PLACEHOLDER", server.URL+"/v1")
	if err := os.WriteFile(filepath.Join(dir, "model-registry.json"), []byte(registry), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	profile, err := Discover(context.Background(), "gateway")
	if err != nil {
		t.Fatal(err)
	}
	if len(profile.Channels) != 1 || profile.Channels[0].DefaultModel != "configured-model" {
		t.Fatalf("loaded configured default was replaced during discovery: %+v", profile.Channels)
	}
}

func TestChannelTestVerifiesCompletionAfterDiscovery(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	var completionCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"probe-model","owned_by":"test"}]}`))
		case "/v1/chat/completions":
			completionCalls++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"OK"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertChannel(1, ChannelInput{ID: "probe", Name: "探针渠道", BaseURL: server.URL + "/v1", DefaultModel: "probe-model", APIKey: "probe-secret", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 128}); err != nil {
		t.Fatal(err)
	}
	result, err := TestChannel(context.Background(), "probe", "")
	if err != nil {
		t.Fatalf("channel test failed: %v", err)
	}
	if !result.OK || !result.DiscoveryOK || !result.CompletionOK || result.ModelCount != 1 || result.SampleModel != "probe-model" || completionCalls != 1 {
		t.Fatalf("channel test did not verify completion: result=%+v calls=%d", result, completionCalls)
	}
	if status := RuntimeStatus(); status.PrimaryState != "ready" {
		t.Fatalf("successful primary channel test must recover model health: %+v", status)
	}
}

func TestChannelTestPrefersConfiguredDefaultOverCatalogOrder(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	completionCalls := make([]string, 0, 2)
	completionMaxTokens := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			// The first catalog item is intentionally unusable (reasoning-only),
			// while the configured channel default is healthy.
			_, _ = w.Write([]byte(`{"data":[{"id":"reasoning-only"},{"id":"configured-default"}]}`))
		case "/v1/chat/completions":
			var request struct {
				Model     string `json:"model"`
				MaxTokens int    `json:"max_tokens"`
			}
			_ = json.NewDecoder(r.Body).Decode(&request)
			completionCalls = append(completionCalls, request.Model)
			completionMaxTokens = request.MaxTokens
			w.Header().Set("Content-Type", "application/json")
			if request.Model == "reasoning-only" {
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":null,"reasoning":"hidden"}}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"OK"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertChannel(1, ChannelInput{ID: "probe", Name: "探针渠道", BaseURL: server.URL + "/v1", DefaultModel: "configured-default", APIKey: "probe-secret", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 128}); err != nil {
		t.Fatal(err)
	}
	result, err := TestChannel(context.Background(), "probe", "")
	if err != nil {
		t.Fatalf("channel test failed: %v", err)
	}
	if !result.OK || !result.DiscoveryOK || !result.CompletionOK || result.SampleModel != "configured-default" || len(completionCalls) != 1 || completionCalls[0] != "configured-default" || completionMaxTokens != minimumHealthTestTokens {
		t.Fatalf("channel test ignored configured default: result=%+v calls=%v", result, completionCalls)
	}
}

func TestChannelTestReportsFallbackOnlySeparately(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	calls := make([]string, 0, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"primary-model"},{"id":"fallback-model"}]}`))
		case "/v1/chat/completions":
			var request struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&request)
			calls = append(calls, request.Model)
			if request.Model == "primary-model" {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"fallback OK"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertChannel(1, ChannelInput{ID: "probe", Name: "探针渠道", BaseURL: server.URL + "/v1", DefaultModel: "primary-model", APIKey: "probe-secret", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 128}); err != nil {
		t.Fatal(err)
	}
	result, err := TestChannel(context.Background(), "probe", "")
	if err != nil {
		t.Fatalf("channel test failed: %v", err)
	}
	if !result.OK || !result.CompletionOK || result.PrimaryOK || !result.FallbackUsed || !result.FallbackOnly || result.PrimaryModel != "primary-model" || result.SampleModel != "fallback-model" || len(calls) != 2 {
		t.Fatalf("fallback-only health was not distinguished: result=%+v calls=%v", result, calls)
	}
}

func TestPrimaryRuntimeHealthRecoversAfterPrimarySuccess(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	dir := t.TempDir()
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertChannel(1, ChannelInput{ID: "primary", Name: "主渠道", BaseURL: "http://127.0.0.1:19001/v1", DefaultModel: "primary-model", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 800}); err != nil {
		t.Fatal(err)
	}
	ref := firstDefaultRef(Snapshot().Channels)
	resetRuntimeForTest()
	modelRuntime.requests.Store(1)
	modelRuntime.successes.Store(1)
	modelRuntime.fallbacks.Store(1)
	recordHealthFailure(ref, context.DeadlineExceeded)
	if status := RuntimeStatus(); status.PrimaryState != "degraded" {
		t.Fatalf("primary failure with fallback must be degraded: %+v", status)
	}
	recordHealthSuccess(ref)
	modelRuntime.requests.Store(2)
	modelRuntime.successes.Store(2)
	if status := RuntimeStatus(); status.PrimaryState != "ready" {
		t.Fatalf("later primary success must recover health: %+v", status)
	}
}

func TestChannelTestFailsWhenCompletionIsRejected(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"probe-model"}]}`))
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()
	dir := t.TempDir()
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertChannel(1, ChannelInput{ID: "probe", Name: "探针渠道", BaseURL: server.URL + "/v1", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 128}); err != nil {
		t.Fatal(err)
	}
	result, err := TestChannel(context.Background(), "probe", "")
	if err == nil || !strings.Contains(err.Error(), "模型对话测试失败") || result.OK || !result.DiscoveryOK || result.CompletionOK || result.ModelCount != 1 {
		t.Fatalf("completion failure was not surfaced: result=%+v err=%v", result, err)
	}
}

func TestQwen36CompletionDisablesThinkingForBoundedClassification(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	var received providerRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = providerRequest{}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("decode provider request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\\\"category\\\":\\\"normal\\\",\\\"confidence\\\":0.99}"}}]}`))
	}))
	defer server.Close()
	channel := Channel{BaseURL: server.URL + "/v1", TimeoutSeconds: 5, MaxTokens: 800}
	content, err := completeOnce(context.Background(), channel, "qwen3.6-35b-a3b", CompletionRequest{
		Messages: []Message{{Role: "user", Content: "classify"}}, MaxTokens: 800,
	})
	if err != nil || content == "" {
		t.Fatalf("Qwen completion failed: content=%q err=%v", content, err)
	}
	if enabled, ok := received.ChatTemplateKwargs["enable_thinking"]; !ok || enabled {
		t.Fatalf("Qwen classification must disable thinking: %+v", received)
	}
	content, err = completeOnce(context.Background(), channel, "deepseek-v4.1-flash", CompletionRequest{
		Messages: []Message{{Role: "user", Content: "classify"}}, MaxTokens: 800,
	})
	if err != nil || content == "" {
		t.Fatalf("non-Qwen completion failed: content=%q err=%v", content, err)
	}
	if received.ChatTemplateKwargs != nil {
		t.Fatalf("Qwen-specific template options leaked to another model: %+v", received)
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
		if routeID == "moderation" {
			if len(route.Fallback) != 0 {
				t.Fatalf("moderation must be primary-only: %+v", route)
			}
			continue
		}
		if len(route.Fallback) < 2 || route.Fallback[0].ModelID != "deepseek-v4-flash" || route.Fallback[1].ModelID != "Hermes3.6-35B-A3B" {
			t.Fatalf("built-in route %s missing same-channel fallback order: %+v", routeID, route)
		}
	}
}

func TestBuiltInRoutesPreserveExplicitFallbacks(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	dir := t.TempDir()
	registry := `{"version":1,"channels":[{"id":"gateway","name":"统一网关","base_url":"http://127.0.0.1:19001/v1","enabled":true,"default":true,"default_model":"qwen","timeout_seconds":5,"max_tokens":800}],"catalog":[{"channelId":"gateway","id":"qwen","available":true},{"channelId":"gateway","id":"deepseek","available":true},{"channelId":"gateway","id":"laya-exp","available":true}],"routes":[{"id":"moderation","name":"内容审核","enabled":true,"primary":{"channelId":"gateway","modelId":"qwen"},"fallback":[{"channelId":"gateway","modelId":"deepseek"}]},{"id":"agent-default","name":"Agent 默认","enabled":true,"primary":{"channelId":"gateway","modelId":"qwen"},"fallback":[{"channelId":"gateway","modelId":"deepseek"}]},{"id":"moderation-observer","name":"内容审核观察","enabled":true,"primary":{"channelId":"gateway","modelId":"deepseek"},"fallback":[]}]}`
	if err := os.WriteFile(filepath.Join(dir, "model-registry.json"), []byte(registry), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	routes := map[string]Route{}
	for _, route := range Snapshot().Routes {
		routes[route.ID] = route
	}
	for _, id := range []string{"agent-default"} {
		route := routes[id]
		if len(route.Fallback) != 1 || route.Fallback[0].ModelID != "deepseek" {
			t.Fatalf("explicit route %s fallback was overwritten: %+v", id, route)
		}
	}
	if len(routes["moderation"].Fallback) != 0 {
		t.Fatalf("moderation route must not retain semantic fallback: %+v", routes["moderation"])
	}
	if len(routes["moderation-observer"].Fallback) != 0 {
		t.Fatalf("observer route must keep empty fallback: %+v", routes["moderation-observer"])
	}
}

func TestModerationRouteUsesOnlyPrimaryWhileAgentFallbackRemains(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	dir := t.TempDir()
	registry := `{"version":1,"channels":[{"id":"gateway","name":"gw","base_url":"http://127.0.0.1:19001/v1","enabled":true,"default":true,"default_model":"qwen","timeout_seconds":5,"max_tokens":800}],"catalog":[{"channelId":"gateway","id":"qwen","available":true},{"channelId":"gateway","id":"deepseek","available":true}],"routes":[{"id":"moderation","name":"审核","enabled":true,"primary":{"channelId":"gateway","modelId":"qwen"},"fallback":[{"channelId":"gateway","modelId":"deepseek"}]},{"id":"agent-default","name":"Agent","enabled":true,"primary":{"channelId":"gateway","modelId":"qwen"},"fallback":[{"channelId":"gateway","modelId":"deepseek"}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "model-registry.json"), []byte(registry), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	routes := map[string]Route{}
	for _, route := range Snapshot().Routes {
		routes[route.ID] = route
	}
	if len(routes["moderation"].Fallback) != 0 {
		t.Fatalf("moderation fallback survived normalization: %+v", routes["moderation"])
	}
	if len(routes["agent-default"].Fallback) != 1 {
		t.Fatalf("Agent fallback was changed: %+v", routes["agent-default"])
	}
	moderationCandidates, err := candidates(CompletionRequest{RouteID: "moderation"})
	if err != nil || len(moderationCandidates) != 1 || moderationCandidates[0].ModelID != "qwen" {
		t.Fatalf("moderation candidates=%+v err=%v", moderationCandidates, err)
	}
	agentCandidates, err := candidates(CompletionRequest{RouteID: "agent-default"})
	if err != nil || len(agentCandidates) != 2 || agentCandidates[1].ModelID != "deepseek" {
		t.Fatalf("Agent candidates=%+v err=%v", agentCandidates, err)
	}
}

func TestConsoleHarnessFollowsUnifiedDefaultAgentRoute(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	dir := t.TempDir()
	registry := `{"version":7,"channels":[{"id":"gateway","name":"统一网关","base_url":"http://127.0.0.1:19001/v1","enabled":true,"default":true,"default_model":"qwen-model","timeout_seconds":5,"max_tokens":800}],"routes":[{"id":"agent-console","name":"旧控制台路由","enabled":true,"primary":{"channelId":"gateway","modelId":"mimo-v2.5"}},{"id":"agent-default","name":"Agent 默认","enabled":true,"primary":{"channelId":"gateway","modelId":"mimo-v2.5"}}],"harnesses":[{"id":"console-config","name":"8099 配置助手","routeId":"agent-console","contextScope":"runtime-context","maxTurns":8,"maxTokens":700,"temperature":0.1,"requireConfirmation":true}]}`
	if err := os.WriteFile(filepath.Join(dir, "model-registry.json"), []byte(registry), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	console, ok := GetHarness(consoleHarnessID)
	if !ok || console.RouteID != legacyConsoleRouteID {
		t.Fatalf("legacy console Harness route was unexpectedly rewritten: %+v ok=%t", console, ok)
	}
	profile := PublicProfile()
	if got := routePrimaryModel(profile, defaultAgentRouteID); got != "qwen-model" {
		t.Fatalf("default Agent route did not follow channel default model: %s", got)
	}
	if got := routePrimaryModel(profile, legacyConsoleRouteID); got != "qwen-model" {
		t.Fatalf("legacy console route did not project the channel default model: %s", got)
	}
	updated, err := UpsertChannel(profile.Version, ChannelInput{ID: "gateway", Name: "统一网关", BaseURL: "http://127.0.0.1:19001/v1", DefaultModel: "next-model", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 800})
	if err != nil {
		t.Fatal(err)
	}
	if got := routePrimaryModel(updated, defaultAgentRouteID); got != "next-model" {
		t.Fatalf("default Agent route did not sync after model switch: %s", got)
	}
	if got := routePrimaryModel(updated, legacyConsoleRouteID); got != "next-model" {
		t.Fatalf("legacy console route did not sync after model switch: %s", got)
	}
	console, ok = GetHarness(consoleHarnessID)
	if !ok || console.RouteID != legacyConsoleRouteID {
		t.Fatalf("legacy console Harness route changed after model switch: %+v ok=%t", console, ok)
	}
	if _, err := UpsertHarness(updated.Version, HarnessInput{ID: consoleHarnessID, Name: "8099 配置助手", RouteID: "agent-console", ContextScope: "runtime-context", MaxTurns: 8, MaxTokens: 700, Temperature: .1, RequireConfirmation: true}); err != nil {
		t.Fatal(err)
	}
	console, ok = GetHarness(consoleHarnessID)
	if !ok || console.RouteID != legacyConsoleRouteID {
		t.Fatalf("console Harness API did not preserve the selected route: %+v ok=%t", console, ok)
	}
	custom, err := SelectHarnessModel(updated.Version+1, consoleHarnessID, HarnessModelSelection{ChannelID: "gateway", ModelID: "next-model"})
	if err != nil {
		t.Fatal(err)
	}
	console, ok = GetHarness(consoleHarnessID)
	if !ok || console.RouteID != customHarnessRouteID(consoleHarnessID) || routePrimaryModel(custom, customHarnessRouteID(consoleHarnessID)) != "next-model" {
		t.Fatalf("custom Agent model selection was not persisted: harness=%+v profile=%+v", console, custom)
	}
	defaultChanged, err := UpsertChannel(custom.Version, ChannelInput{ID: "gateway", Name: "统一网关", BaseURL: "http://127.0.0.1:19001/v1", DefaultModel: "default-again", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 800})
	if err != nil {
		t.Fatal(err)
	}
	if got := routePrimaryModel(defaultChanged, customHarnessRouteID(consoleHarnessID)); got != "next-model" {
		t.Fatalf("custom Agent route was overwritten by a global default switch: %s", got)
	}
	following, err := SelectHarnessModel(defaultChanged.Version, consoleHarnessID, HarnessModelSelection{FollowDefault: true})
	if err != nil {
		t.Fatal(err)
	}
	console, ok = GetHarness(consoleHarnessID)
	if !ok || console.RouteID != defaultAgentRouteID || routePrimaryModel(following, defaultAgentRouteID) != "default-again" {
		t.Fatalf("Agent did not restore follow-default mode: harness=%+v profile=%+v", console, following)
	}
	for _, route := range following.Routes {
		if route.ID == customHarnessRouteID(consoleHarnessID) {
			t.Fatalf("unused custom route was not removed: %+v", route)
		}
	}
}

func routePrimaryModel(profile Profile, routeID string) string {
	for _, route := range profile.Routes {
		if route.ID == routeID {
			return route.Primary.ModelID
		}
	}
	return ""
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

// R94 多模态：Message 带 Images 时序列化为 OpenAI parts；不带时形状不变（回归）。
func TestMessageImageMarshalShape(t *testing.T) {
	plain, err := json.Marshal(Message{Role: "user", Content: "文本"})
	if err != nil {
		t.Fatal(err)
	}
	if string(plain) != `{"role":"user","content":"文本"}` {
		t.Fatalf("纯文本形状回归: %s", plain)
	}

	dataURL := "data:image/jpeg;base64,QUJD"
	multi, err := json.Marshal(Message{Role: "user", Content: "看图", Images: []string{dataURL}})
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Role    string `json:"role"`
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			ImageURL *struct {
				URL string `json:"url"`
			} `json:"image_url"`
		} `json:"content"`
	}
	if err := json.Unmarshal(multi, &decoded); err != nil {
		t.Fatalf("多模态应为 parts 数组: %v", err)
	}
	if len(decoded.Content) != 2 || decoded.Content[0].Type != "text" || decoded.Content[0].Text != "看图" {
		t.Fatalf("第一段应为 text: %+v", decoded.Content)
	}
	if decoded.Content[1].Type != "image_url" || decoded.Content[1].ImageURL == nil || decoded.Content[1].ImageURL.URL != dataURL {
		t.Fatalf("第二段应为 image_url: %+v", decoded.Content[1])
	}
}

// R94 图片校验：张数/体积/data URL 前缀三道闸。
func TestValidateCompletionImages(t *testing.T) {
	ok := CompletionRequest{Messages: []Message{{Role: "user", Content: "看图", Images: []string{"data:image/jpeg;base64,QUJD"}}}}
	if err := ValidateCompletionRequest(ok); err != nil {
		t.Fatalf("合规图片应通过: %v", err)
	}

	tooMany := ok
	tooMany.Messages[0].Images = []string{"data:image/jpeg;base64,QQ", "data:image/jpeg;base64,QQ"}
	if err := ValidateCompletionRequest(tooMany); err == nil {
		t.Fatal("超过张数上限应拒绝")
	}

	notDataURL := ok
	notDataURL.Messages[0].Images = []string{"https://example.com/x.jpg"}
	if err := ValidateCompletionRequest(notDataURL); err == nil {
		t.Fatal("非 data URL 应拒绝（防外链探测）")
	}

	huge := ok
	huge.Messages[0].Images = []string{"data:image/jpeg;base64," + strings.Repeat("A", maxImageURLChars+1)}
	if err := ValidateCompletionRequest(huge); err == nil {
		t.Fatal("超体积应拒绝")
	}
}
