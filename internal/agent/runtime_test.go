package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/model"
)

func TestNormalizeProviderResponseVariants(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
		ok   bool
	}{
		{name: "openai string", body: `{"choices":[{"message":{"content":"直接回复"}}]}`, want: "直接回复", ok: true},
		{name: "reasoning parts", body: `{"choices":[{"message":{"content":[{"type":"reasoning","text":"隐藏思考"},{"type":"text","text":"最终回复"}]}}]}`, want: "最终回复", ok: true},
		{name: "choice text", body: `{"choices":[{"text":"旧版回复"}]}`, want: "旧版回复", ok: true},
		{name: "output wrapper", body: `{"output":[{"type":"output_text","text":"包装回复"}]}`, want: "包装回复", ok: true},
		{name: "top output text", body: `{"output_text":"顶层回复"}`, want: "顶层回复", ok: true},
		{name: "reasoning only", body: `{"choices":[{"message":{"content":[{"type":"reasoning","text":"只有思考"}]}}]}`, ok: false},
		{name: "empty choices", body: `{"choices":[]}`, ok: false},
		{name: "invalid json", body: `{`, ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := normalizeProviderResponse([]byte(tt.body))
			if tt.ok && (err != nil || got != tt.want) {
				t.Fatalf("got %q %v, want %q", got, err, tt.want)
			}
			if !tt.ok && err == nil {
				t.Fatalf("expected invalid response, got %q", got)
			}
		})
	}
}

func TestCompleteFallsBackAfterMalformedProviderResponse(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	dir := t.TempDir()
	common.SetConfigPath(filepath.Join(dir, "config.json"))
	common.SetConfig(&common.Config{})
	if err := Configure(filepath.Join(dir, "agent-services.json")); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var calls []string
	var secondMessages []Message
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Model    string    `json:"model"`
			Messages []Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		calls = append(calls, request.Model)
		if request.Model == "fallback-model" {
			secondMessages = append([]Message(nil), request.Messages...)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if request.Model == "primary-model" {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":null},"reasoning_content":"secret reasoning"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":[{"type":"reasoning","text":"hidden"},{"type":"text","text":"统一 Runtime 成功"}]}}]}`))
	}))
	defer server.Close()

	first, err := UpsertService(1, ServiceInput{ID: "primary", Name: "主服务", BaseURL: server.URL + "/v1", Model: "primary-model", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 64})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertService(first.Version, ServiceInput{ID: "fallback", Name: "备用服务", BaseURL: server.URL + "/v1", Model: "fallback-model", Enabled: true, Default: false, TimeoutSeconds: 5, MaxTokens: 64, SystemPrompt: "只注入一次"}); err != nil {
		t.Fatal(err)
	}

	result, err := Complete(nil, CompletionRequest{ServiceID: "primary", Messages: []Message{{Role: "system", Content: "基础提示"}, {Role: "user", Content: "你好"}}, MaxTokens: 64})
	if err != nil {
		t.Fatal(err)
	}
	if result.ServiceID != "fallback" || result.Model != "fallback-model" || !result.Fallback || result.Content != "统一 Runtime 成功" {
		t.Fatalf("unexpected completion result: %+v", result)
	}
	mu.Lock()
	gotCalls := append([]string(nil), calls...)
	gotMessages := append([]Message(nil), secondMessages...)
	mu.Unlock()
	if strings.Join(gotCalls, ",") != "primary-model,fallback-model" {
		t.Fatalf("unexpected call order: %v", gotCalls)
	}
	count := 0
	for _, message := range gotMessages {
		count += strings.Count(message.Content, "只注入一次")
	}
	if count != 1 {
		t.Fatalf("service prompt should be injected exactly once, count=%d messages=%+v", count, gotMessages)
	}
}

func TestCompleteRejectsInvalidRequestBeforeProviderCall(t *testing.T) {
	err := ValidateCompletionRequest(CompletionRequest{Messages: []Message{{Role: "tool", Content: "not allowed"}}})
	if err == nil || !strings.Contains(err.Error(), "角色") {
		t.Fatalf("expected role validation error, got %v", err)
	}
}

func TestHarnessIncludesScopeToolsAndConfirmation(t *testing.T) {
	messages := withHarness([]Message{{Role: "user", Content: "请给出方案"}}, AgentProfile{
		Mode: "confirm",
		Harness: Harness{
			SystemPrompt:        "只做审阅",
			ContextScope:        "selected-group",
			Tools:               []string{"group.read", "config.diff"},
			RequireConfirmation: true,
			OutputSchema:        "JSON object",
		},
	})
	if len(messages) != 2 || messages[0].Role != "system" {
		t.Fatalf("expected a harness system message, got %+v", messages)
	}
	for _, want := range []string{"只做审阅", "confirm", "selected-group", "group.read", "必须先输出计划", "JSON object"} {
		if !strings.Contains(messages[0].Content, want) {
			t.Fatalf("harness message missing %q: %s", want, messages[0].Content)
		}
	}
}

func TestGlobalScenarioInjectsRuntimeContextWithoutPersistingGroup(t *testing.T) {
	ResetForTest()
	ResetProfilesForTest()
	model.ResetForTest()
	t.Cleanup(func() {
		ResetForTest()
		ResetProfilesForTest()
		model.ResetForTest()
	})
	dir := t.TempDir()
	common.SetConfigPath(filepath.Join(dir, "config.json"))
	common.SetConfig(&common.Config{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Model    string          `json:"model"`
			Messages []model.Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if request.Model != "group-model" || len(request.Messages) == 0 || !strings.Contains(request.Messages[0].Content, "chat_id=-100700") || !strings.Contains(request.Messages[0].Content, "群组是变量") || !strings.Contains(request.Messages[0].Content, "current-group") {
			t.Errorf("runtime context was not injected into global Harness: %+v", request)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"群聊统一回复"}}]}`))
	}))
	defer server.Close()
	if err := model.Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := model.Load(); err != nil {
		t.Fatal(err)
	}
	if _, err := model.UpsertChannel(1, model.ChannelInput{ID: "group-channel", Name: "群聊渠道", BaseURL: server.URL + "/v1", DefaultModel: "group-model", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 64}); err != nil {
		t.Fatal(err)
	}
	if err := ConfigureProfiles(filepath.Join(dir, "agent-profiles.json")); err != nil {
		t.Fatal(err)
	}
	if err := LoadProfiles(); err != nil {
		t.Fatal(err)
	}
	result, err := Complete(context.Background(), CompletionRequest{ScenarioID: ScenarioGroupChat, RuntimeContext: RuntimeContext{ChatID: -100700, UserID: 702, ChatType: "supergroup", Variables: map[string]string{"scope": "selected-group"}}, Messages: []Message{{Role: "user", Content: "群聊问题"}}, MaxTokens: 64})
	if err != nil {
		t.Fatal(err)
	}
	if result.ScenarioID != ScenarioGroupChat || result.Model != "group-model" || result.Content != "群聊统一回复" {
		t.Fatalf("unexpected global scenario result: %+v", result)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "agent-profiles.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "-100700") || strings.Contains(string(raw), "selected-group") {
		t.Fatalf("runtime group leaked into persisted Agent scenarios: %s", raw)
	}
}

func TestClearSessionCancelsActiveTurn(t *testing.T) {
	ResetAllForTest()
	t.Cleanup(ResetAllForTest)
	if _, ok := beginSession(42, 7, 8); !ok {
		t.Fatal("expected session to begin")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if !setSessionCancel(42, 7, cancel) {
		t.Fatal("expected active session cancel function to be registered")
	}
	if !clearSession(42, 7) {
		t.Fatal("expected clearSession to report active turn")
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("clearSession did not cancel active context")
	}
	if sessionActive(42, 7) {
		t.Fatal("cleared session is still active")
	}
}
