package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/registry"
)

func TestNewBotAPIWithRetrySurvivesTransientGetMeFailures(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt := attempts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if attempt < 3 {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"ok": false, "description": "temporary upstream failure",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"ok": true,
			"result": map[string]interface{}{
				"id": 990001, "is_bot": true, "first_name": "retrybot", "username": "retrybot",
			},
		})
	}))
	defer server.Close()

	bot := newBotAPIWithRetry(
		"990000:test",
		server.URL+"/bot%s/%s",
		server.Client(),
		func(time.Duration) {},
	)
	if bot == nil || bot.Self.UserName != "retrybot" {
		t.Fatalf("retry startup did not return a healthy bot: %#v", bot)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("getMe attempts=%d, want 3", got)
	}
}

func TestNewBotAPIWithRetryContextCanCancelBackoff(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":false,"description":"temporary failure"}`))
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bot, err := newBotAPIWithRetryContext(ctx, "990000:test", server.URL+"/bot%s/%s", server.Client(), func(time.Duration) { cancel() })
	if bot != nil || err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("cancelled startup returned bot=%#v err=%v", bot, err)
	}
}

func TestHandleUpdateReturnsPanicForBoundedRetry(t *testing.T) {
	previous := router
	router = registry.New()
	t.Cleanup(func() { router = previous })
	router.Register(&registry.Handler{
		Name:  "panic-test",
		Stage: registry.StageContent,
		Match: func(tgbotapi.Update) bool { return true },
		Handle: func(*tgbotapi.BotAPI, tgbotapi.Update) bool {
			panic("test panic")
		},
	})
	if err := handleUpdate(nil, tgbotapi.Update{UpdateID: 99}); err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("panic was not returned to retry layer: %v", err)
	}
}

func TestProcessUpdateRetriesAndDeadLettersPoisonUpdate(t *testing.T) {
	previous := router
	router = registry.New()
	t.Cleanup(func() { router = previous; initializeUpdateOffset(0) })
	router.Register(&registry.Handler{
		Name:  "poison-test",
		Stage: registry.StageContent,
		Match: func(tgbotapi.Update) bool { return true },
		Handle: func(*tgbotapi.BotAPI, tgbotapi.Update) bool {
			panic("poison update")
		},
	})
	initializeUpdateOffset(100)
	trackDispatchedUpdate(101)
	path := t.TempDir() + "/update-dlq.jsonl"
	t.Setenv("UPDATE_DLQ_PATH", path)
	processUpdateContext(context.Background(), nil, tgbotapi.Update{UpdateID: 101})
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), `"attempts":3`) || lastUpdateID != 101 {
		t.Fatalf("poison update was not retried/DLQ committed: err=%v last=%d raw=%s", err, lastUpdateID, raw)
	}
}

func TestAppendUpdateDeadLetterPersistsSanitizedRecord(t *testing.T) {
	path := t.TempDir() + "/update-dlq.jsonl"
	t.Setenv("UPDATE_DLQ_PATH", path)
	appendUpdateDeadLetter(tgbotapi.Update{UpdateID: 100, Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: -1001}}}, 3, os.ErrClosed)
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), `"updateId":100`) || !strings.Contains(string(raw), `"attempts":3`) {
		t.Fatalf("dead-letter record missing: err=%v raw=%s", err, raw)
	}
}

func TestUpdateShardPreservesChatOrdering(t *testing.T) {
	chat := &tgbotapi.Chat{ID: -100123456}
	want := updateShard(tgbotapi.Update{Message: &tgbotapi.Message{Chat: chat}}, 4)
	for i := 1; i <= 100; i++ {
		u := tgbotapi.Update{UpdateID: i, Message: &tgbotapi.Message{Chat: chat}}
		if got := updateShard(u, 4); got != want {
			t.Fatalf("同群更新被路由到不同 worker: got=%d want=%d", got, want)
		}
	}
}

func TestUpdateShardFallbacks(t *testing.T) {
	if got := updateShard(tgbotapi.Update{UpdateID: 7}, 4); got != 3 {
		t.Fatalf("update ID fallback shard=%d, want 3", got)
	}
	if got := updateShard(tgbotapi.Update{UpdateID: 7}, 1); got != 0 {
		t.Fatalf("single worker shard=%d, want 0", got)
	}
}

func TestPollingAllowedUpdatesIncludesBotMembershipEvents(t *testing.T) {
	updates := pollingAllowedUpdates()
	want := map[string]bool{
		"message":        true,
		"edited_message": true,
		"callback_query": true,
		"my_chat_member": true,
		"chat_member":    true,
	}
	if len(updates) != len(want) {
		t.Fatalf("allowed update set changed unexpectedly: %v", updates)
	}
	for _, updateType := range updates {
		if !want[updateType] {
			t.Fatalf("unexpected allowed update type %q", updateType)
		}
		delete(want, updateType)
	}
	if len(want) != 0 {
		t.Fatalf("missing allowed update types: %v", want)
	}
}

func TestUpdateOffsetCommitsOnlyContiguousCompletedUpdates(t *testing.T) {
	initializeUpdateOffset(100)
	t.Cleanup(func() { initializeUpdateOffset(0) })

	trackDispatchedUpdate(101)
	trackDispatchedUpdate(102)
	markUpdateProcessed(102)
	if lastUpdateID != 100 {
		t.Fatalf("out-of-order completion advanced offset to %d", lastUpdateID)
	}

	markUpdateProcessed(101)
	if lastUpdateID != 102 {
		t.Fatalf("contiguous completion advanced offset to %d, want 102", lastUpdateID)
	}
	if len(dispatchedOrder) != 0 || len(dispatched) != 0 || len(completed) != 0 {
		t.Fatalf("commit window not drained: order=%v dispatched=%v completed=%v", dispatchedOrder, dispatched, completed)
	}
}

func TestDispatchUpdateDropsUnsentUpdateDuringShutdown(t *testing.T) {
	initializeUpdateOffset(200)
	t.Cleanup(func() { initializeUpdateOffset(0) })

	queue := make(chan tgbotapi.Update)
	shutdown := make(chan struct{})
	close(shutdown)
	if dispatchUpdate(tgbotapi.Update{UpdateID: 201}, queue, shutdown) {
		t.Fatal("shutdown dispatch should not report success")
	}
	if lastUpdateID != 200 || len(dispatchedOrder) != 0 || len(dispatched) != 0 {
		t.Fatalf("unsent update remained in commit state: offset=%d order=%v dispatched=%v", lastUpdateID, dispatchedOrder, dispatched)
	}
}
