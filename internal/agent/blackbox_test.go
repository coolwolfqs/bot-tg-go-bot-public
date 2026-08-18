package agent

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/model"
	"tg-go-bot/internal/registry"
	"tg-go-bot/internal/whitelist"
)

func TestAgentRoutesPrivateAndGroupThroughUnifiedRuntime(t *testing.T) {
	ResetForTest()
	ResetAllForTest()
	model.ResetForTest()
	whitelist.ResetForTest()
	previousConfig := common.GetConfig()
	previousConfigPath := common.GetConfigPath()
	t.Cleanup(func() {
		ResetForTest()
		ResetAllForTest()
		model.ResetForTest()
		whitelist.ResetForTest()
		common.SetConfig(previousConfig)
		common.SetConfigPath(previousConfigPath)
	})

	var modelCalls []string
	var modelMu sync.Mutex
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var request struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		modelMu.Lock()
		modelCalls = append(modelCalls, request.Model)
		modelMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"统一 Agent 回复"}}]}`))
	}))
	defer modelServer.Close()

	dir := t.TempDir()
	if err := model.Configure(filepath.Join(dir, "model-registry.json"), filepath.Join(dir, "model-secrets.json"), filepath.Join(dir, "missing-agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := model.Load(); err != nil {
		t.Fatal(err)
	}
	if _, err := model.UpsertChannel(1, model.ChannelInput{ID: "agent-channel", Name: "Agent 测试渠道", BaseURL: modelServer.URL + "/v1", DefaultModel: "agent-model", Enabled: true, Default: true, TimeoutSeconds: 5, MaxTokens: 128}); err != nil {
		t.Fatal(err)
	}
	if err := Configure(filepath.Join(dir, "agent-services.json")); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if err := ConfigureProfiles(filepath.Join(dir, "agent-profiles.json")); err != nil {
		t.Fatal(err)
	}
	if err := LoadProfiles(); err != nil {
		t.Fatal(err)
	}
	private, ok := GetAgentProfile("telegram-private")
	if !ok {
		t.Fatal("telegram-private profile missing")
	}
	profiles, err := UpsertAgentProfile(1, AgentProfileInput{ID: private.ID, Name: private.Name, Scenario: private.Scenario, Mode: private.Mode, Enabled: true, Model: model.ModelRef{ChannelID: "agent-channel", ModelID: "agent-model"}, Harness: private.Harness})
	if err != nil {
		t.Fatal(err)
	}
	group, ok := GetAgentProfile("telegram-group")
	if !ok {
		t.Fatal("telegram-group profile missing")
	}
	if _, err := UpsertAgentProfile(profiles.Version, AgentProfileInput{ID: group.ID, Name: group.Name, Scenario: group.Scenario, Mode: group.Mode, Enabled: true, Model: model.ModelRef{ChannelID: "agent-channel", ModelID: "agent-model"}, Harness: group.Harness}); err != nil {
		t.Fatal(err)
	}
	common.SetConfig(&common.Config{ManagedGroups: []common.GroupEntry{{ID: -100700, Name: "Agent 测试群"}}})
	// 群聊是显式 opt-in 能力；生产默认关闭，回归测试要明确声明本场景开启。
	current := PublicProfile()
	current.Policy.GroupEnabled = true
	if _, err := UpdatePolicy(current.Version, current.Policy); err != nil {
		t.Fatal(err)
	}

	var responses chan string
	var responseMu sync.Mutex
	responses = make(chan string, 8)
	bot := &tgbotapi.BotAPI{Token: "test-token", Self: tgbotapi.User{ID: 999, UserName: "helperbot"}, Client: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if err := req.ParseForm(); err == nil && req.Form.Get("text") != "" {
			responseMu.Lock()
			responses <- req.Form.Get("text")
			responseMu.Unlock()
		}
		body := `{"ok":true,"result":{"message_id":900,"chat":{"id":1,"type":"private"},"text":"ok"}}`
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
	})}
	bot.SetAPIEndpoint("http://telegram.test/bot%s/%s")
	router := registry.New()
	Register(router)

	router.Dispatch(bot, tgbotapi.Update{Message: &tgbotapi.Message{MessageID: 1, Chat: &tgbotapi.Chat{ID: 700, Type: "private"}, From: &tgbotapi.User{ID: 700}, Text: "私聊问题"}})
	if got := waitAgentResponse(t, responses); got != "统一 Agent 回复" {
		t.Fatalf("private Agent response=%q", got)
	}

	router.Dispatch(bot, tgbotapi.Update{Message: &tgbotapi.Message{MessageID: 2, Chat: &tgbotapi.Chat{ID: -100700, Type: "supergroup"}, From: &tgbotapi.User{ID: 701}, Text: "/chat 群聊问题"}})
	if got := waitAgentResponse(t, responses); got != "统一 Agent 回复" {
		t.Fatalf("group command Agent response=%q", got)
	}

	router.Dispatch(bot, tgbotapi.Update{Message: &tgbotapi.Message{MessageID: 3, Chat: &tgbotapi.Chat{ID: -100700, Type: "supergroup"}, From: &tgbotapi.User{ID: 702}, Text: "@helperbot 再问一次"}})
	if got := waitAgentResponse(t, responses); got != "统一 Agent 回复" {
		t.Fatalf("group mention Agent response=%q", got)
	}

	current = PublicProfile()
	current.Policy.GroupEnabled = false
	if _, err := UpdatePolicy(current.Version, current.Policy); err != nil {
		t.Fatal(err)
	}
	router.Dispatch(bot, tgbotapi.Update{Message: &tgbotapi.Message{MessageID: 4, Chat: &tgbotapi.Chat{ID: -100700, Type: "supergroup"}, From: &tgbotapi.User{ID: 703}, Text: "/chat 不应回复"}})
	select {
	case got := <-responses:
		t.Fatalf("disabled group produced response %q", got)
	case <-time.After(150 * time.Millisecond):
	}

	modelMu.Lock()
	calls := append([]string(nil), modelCalls...)
	modelMu.Unlock()
	if len(calls) != 3 || strings.Join(calls, ",") != "agent-model,agent-model,agent-model" {
		t.Fatalf("unexpected unified model calls: %v", calls)
	}
}

func waitAgentResponse(t *testing.T, responses <-chan string) string {
	t.Helper()
	select {
	case response := <-responses:
		return response
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Agent response")
		return ""
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }
