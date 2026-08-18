package tgapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

type callbackRoundTripper func(*http.Request) (*http.Response, error)

func (f callbackRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestAnswerCallbackRetriesTransientFailure(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bottest-token/answerCallbackQuery" {
			t.Fatalf("unexpected callback path: %s", r.URL.Path)
		}
		if attempts.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": false, "description": "temporary failure"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": true})
	}))
	defer server.Close()

	bot := &tgbotapi.BotAPI{Token: "test-token"}
	bot.SetAPIEndpoint(server.URL + "/bot%s/%s")
	if err := AnswerCallback(bot, "callback-1", "已收到"); err != nil {
		t.Fatalf("transient callback error should recover: %v", err)
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("callback attempts=%d, want 2", got)
	}
}

func TestAnswerCallbackReportsTransportCauseWithoutToken(t *testing.T) {
	previous := callbackClient
	callbackClient = &http.Client{Transport: callbackRoundTripper(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("upstream EOF")
	})}
	t.Cleanup(func() { callbackClient = previous })

	bot := &tgbotapi.BotAPI{Token: "test-token"}
	bot.SetAPIEndpoint("https://api.telegram.org/bot%s/%s")
	err := AnswerCallback(bot, "callback-transport", "已收到")
	if err == nil || !strings.Contains(err.Error(), "upstream EOF") {
		t.Fatalf("transport cause should be retained, err=%v", err)
	}
	if strings.Contains(err.Error(), "test-token") {
		t.Fatalf("bot token must not reach the returned error, err=%v", err)
	}
}

func TestAnswerCallbackReportsTelegramRejection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"ok": false, "error_code": 400, "description": "query is too old",
		})
	}))
	defer server.Close()

	bot := &tgbotapi.BotAPI{Token: "test-token"}
	bot.SetAPIEndpoint(server.URL + "/bot%s/%s")
	err := AnswerCallback(bot, "callback-rejected", "已收到")
	if err == nil || !strings.Contains(err.Error(), "query is too old") {
		t.Fatalf("Telegram rejection should be diagnosable, err=%v", err)
	}
}
