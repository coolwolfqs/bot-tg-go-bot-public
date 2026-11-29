package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tg-go-bot/internal/common"
)

func TestServiceLifecycleUsesOptimisticVersionAndRedactsPublicKey(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	dir := t.TempDir()
	common.SetConfigPath(filepath.Join(dir, "config.json"))
	common.SetConfig(&common.Config{APIBase: "http://127.0.0.1:19001/v1", APIKey: "env-secret", AIModel: "env-model"})
	if err := Configure(filepath.Join(dir, "agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	first := PublicProfile()
	if first.Version != 1 || len(first.Services) != 1 || !first.Services[0].APIKeyConfigured {
		t.Fatalf("unexpected env service profile: %+v", first)
	}

	created, err := UpsertService(first.Version, ServiceInput{ID: "secondary", Name: "测试服务", Provider: "openai-compatible", BaseURL: "https://example.test/v1", Model: "test-model", APIKey: "persisted-secret", Enabled: true, TimeoutSeconds: 20, MaxTokens: 200, Temperature: .3})
	if err != nil {
		t.Fatal(err)
	}
	if created.Version != 2 || len(created.Services) != 2 {
		t.Fatalf("unexpected created profile: %+v", created)
	}
	raw, err := os.ReadFile(Path())
	if err != nil || !strings.Contains(string(raw), "persisted-secret") {
		t.Fatalf("credential was not persisted in bot-owned file: %v", err)
	}
	publicRaw, _ := json.Marshal(created)
	if strings.Contains(string(publicRaw), "persisted-secret") {
		t.Fatal("public profile leaked API key")
	}

	updated, err := UpsertService(created.Version, ServiceInput{ID: "secondary", Name: "测试服务 2", Provider: "openai-compatible", BaseURL: "https://example.test/v1", Model: "test-model-2", Enabled: true, Default: true, TimeoutSeconds: 20, MaxTokens: 200, Temperature: .3})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Version != 3 {
		t.Fatalf("unexpected update version: %d", updated.Version)
	}
	service, ok := GetService("secondary")
	if !ok || service.APIKey != "persisted-secret" || !service.Default {
		t.Fatalf("empty update key should preserve secret/default: %+v", service)
	}
	if _, err := UpsertService(2, ServiceInput{ID: "secondary", Name: "stale", Provider: "openai-compatible", BaseURL: "https://example.test/v1", Model: "test-model", Enabled: true, TimeoutSeconds: 20, MaxTokens: 200}); err == nil || !strings.Contains(err.Error(), "resource version conflict") {
		t.Fatalf("expected optimistic lock conflict, got %v", err)
	}
}

func TestProviderConnectionTestDoesNotPersistOverrideKey(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	dir := t.TempDir()
	common.SetConfigPath(filepath.Join(dir, "config.json"))
	common.SetConfig(&common.Config{})
	if err := Configure(filepath.Join(dir, "agent-services.json")); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer one-time-key" {
			t.Errorf("unexpected authorization header: %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"连接成功"}}]}`))
	}))
	defer server.Close()
	if _, err := UpsertService(1, ServiceInput{ID: "test", Name: "测试", BaseURL: server.URL + "/v1", Model: "test", Enabled: true, TimeoutSeconds: 5, MaxTokens: 64}); err != nil {
		t.Fatal(err)
	}
	message, err := TestService("test", "one-time-key")
	if err != nil || message != "连接成功" {
		t.Fatalf("connection test failed: %q %v", message, err)
	}
	if got, _ := GetService("test"); got.APIKey != "" {
		t.Fatalf("one-time key was persisted: %q", got.APIKey)
	}
}

func TestConversationHelpers(t *testing.T) {
	if got := truncateRunes("你好世界", 3); got != "你好…" {
		t.Fatalf("truncate=%q", got)
	}
	parts := splitText(strings.Repeat("字", 4001), 3900)
	if len(parts) != 2 || len([]rune(parts[0])) != 3900 {
		t.Fatalf("unexpected split: %d/%d", len(parts), len([]rune(parts[0])))
	}
}
