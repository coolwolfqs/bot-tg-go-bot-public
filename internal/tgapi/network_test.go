package tgapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func resetTelegramNetworkForTest(t *testing.T) {
	t.Helper()
	telegramNetwork.Lock()
	telegramNetwork.snapshot = NetworkSnapshot{State: NetworkUnknown, Methods: map[string]NetworkMethodSnapshot{}}
	telegramNetwork.Unlock()
	telegramCircuit.Lock()
	delete(telegramCircuit.byMethod, "getChat")
	telegramCircuit.Unlock()
	t.Cleanup(func() {
		telegramNetwork.Lock()
		telegramNetwork.snapshot = NetworkSnapshot{State: NetworkUnknown, Methods: map[string]NetworkMethodSnapshot{}}
		telegramNetwork.Unlock()
		telegramCircuit.Lock()
		delete(telegramCircuit.byMethod, "getChat")
		telegramCircuit.Unlock()
	})
}

func TestGetChatInfoDetailedRetriesTransientFailure(t *testing.T) {
	resetTelegramNetworkForTest(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bottest-token/getChat" {
			http.Error(w, "unexpected path", http.StatusNotFound)
			return
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"ok":true,"result":{"bio":"课表 https://t.me/example","date":123}}`)
	}))
	defer server.Close()
	t.Setenv("TGAPI_ENDPOINT", server.URL)

	result := GetChatInfoDetailed(&tgbotapi.BotAPI{Token: "test-token"}, 1001)
	if result.Status != ChatInfoResolved || result.Bio != "课表 https://t.me/example" || result.CreatedAt != 123 {
		t.Fatalf("unexpected resolved profile: %+v", result)
	}
	if result.Attempts != 2 || calls.Load() != 2 {
		t.Fatalf("transient failure should retry once: result=%+v calls=%d", result, calls.Load())
	}
	snapshot := TelegramNetworkSnapshot()
	if got := snapshot.Methods["getChat"].State; got != NetworkHealthy {
		t.Fatalf("successful retry should recover getChat state, got %q", got)
	}
}

func TestGetChatInfoDetailedSeparatesAPIRejectionFromNetworkFailure(t *testing.T) {
	resetTelegramNetworkForTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"ok":false,"description":"Bad Request: chat not found"}`)
	}))
	defer server.Close()
	t.Setenv("TGAPI_ENDPOINT", server.URL)

	result := GetChatInfoDetailed(&tgbotapi.BotAPI{Token: "test-token"}, 1002)
	if result.Status != ChatInfoRejected || result.Attempts != 1 {
		t.Fatalf("API rejection should be explicit and non-retried: %+v", result)
	}
	if result.Bio != "" || !strings.Contains(result.Error, "chat not found") {
		t.Fatalf("rejection should not become a fake profile: %+v", result)
	}
	snapshot := TelegramNetworkSnapshot()
	if got := snapshot.Methods["getChat"].State; got != NetworkHealthy {
		t.Fatalf("reachable API rejection must keep network healthy, got %q", got)
	}
}

func TestTelegramNetworkTracksMethodFailureAfterAnotherMethodSucceeds(t *testing.T) {
	resetTelegramNetworkForTest(t)
	for i := 0; i < 3; i++ {
		ObserveTelegramNetwork("getChat", 0, fmt.Errorf("timeout"))
	}
	ObserveTelegramNetwork("sendMessage", http.StatusOK, nil)

	snapshot := TelegramNetworkSnapshot()
	if snapshot.State != NetworkUnavailable {
		t.Fatalf("one method outage must remain visible globally, got %q", snapshot.State)
	}
	if snapshot.Methods["getChat"].State != NetworkUnavailable {
		t.Fatalf("getChat outage was overwritten by send success: %+v", snapshot.Methods)
	}
	if snapshot.LastFailureMethod != "getChat" || snapshot.LastMethod != "sendMessage" {
		t.Fatalf("failure and latest methods should remain distinguishable: %+v", snapshot)
	}
}
