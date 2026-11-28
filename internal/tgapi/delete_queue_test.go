package tgapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestDeleteQueueDeduplicatesAndReplays(t *testing.T) {
	path := filepath.Join(t.TempDir(), "delete_outbox.jsonl")
	t.Setenv("DELETE_OUTBOX_PATH", path)
	resetDeleteQueueForTest(path)

	enqueueDeleteAt(nil, -100, 42, DeleteReasonModeration, time.Now())
	enqueueDeleteAt(nil, -100, 42, DeleteReasonVote, time.Now().Add(5*time.Minute))
	if got := len(deleteTasks); got != 1 {
		t.Fatalf("same chat/message must be one durable task, got %d", got)
	}
	if got := DeleteQueueMetricsSnapshot().Pending; got != 1 {
		t.Fatalf("pending metric = %d, want 1", got)
	}

	// Simulate a process restart: rebuild only from the JSONL event stream.
	deleteMu.Lock()
	deleteTasks = map[string]*deleteTask{}
	deleteInflight = map[string]bool{}
	deleteLoaded = false
	ensureDeleteStoreLocked()
	deleteMu.Unlock()
	if _, ok := deleteTasks[deleteKey(-100, 42)]; !ok {
		t.Fatal("pending task was not replayed from outbox")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var event deleteEvent
	firstLine := strings.SplitN(strings.TrimSpace(string(data)), "\n", 2)[0]
	if err := json.Unmarshal([]byte(firstLine), &event); err != nil {
		t.Fatalf("outbox must contain JSONL events: %v", err)
	}
	if event.Op != "upsert" || event.Task == nil {
		t.Fatalf("unexpected outbox event: %+v", event)
	}
}

func TestDeleteTelegramMessageTreatsNotFoundAsSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":false,"description":"Bad Request: message to delete not found"}`))
	}))
	defer server.Close()
	bot := &tgbotapi.BotAPI{Token: "test-token"}
	bot.SetAPIEndpoint(server.URL + "/bot%s/%s")
	if err := deleteTelegramMessage(bot, &deleteTask{ChatID: -100, MessageID: 99}); err != nil {
		t.Fatalf("not-found delete should be idempotent: %v", err)
	}
}

func TestDeleteTaskPriorityKeepsModerationAheadOfBotMessages(t *testing.T) {
	moderation := &deleteTask{ChatID: -100, MessageID: 2, Reason: DeleteReasonModeration, CreatedAt: 20}
	botMessage := &deleteTask{ChatID: -100, MessageID: 1, Reason: DeleteReasonBotMessage, CreatedAt: 1}
	if !deleteTaskBefore(moderation, botMessage) {
		t.Fatal("moderation deletion must outrank older bot-message cleanup")
	}
	if deleteTaskBefore(botMessage, moderation) {
		t.Fatal("bot-message cleanup must not outrank moderation deletion")
	}
}

func TestDeleteModerationRetryBackoffIsBounded(t *testing.T) {
	if deleteModerationMaxBackoff >= deleteMaxBackoff {
		t.Fatalf("moderation backoff=%s must be shorter than generic backoff=%s", deleteModerationMaxBackoff, deleteMaxBackoff)
	}
}

func TestDeleteErrorRetryClassification(t *testing.T) {
	transient := []error{
		errors.New("telegram delete request failed: context deadline exceeded"),
		errors.New("telegram delete transient response: Too Many Requests"),
		errors.New("invalid telegram delete response"),
		errors.New("telegram delete request failed: telegram circuit open"),
	}
	for _, err := range transient {
		if !isTransientDeleteError(err) {
			t.Errorf("%q should be retried", err)
		}
	}
	permanent := []error{
		errors.New("telegram delete rejected: Bad Request: not enough rights"),
		errors.New("telegram delete rejected: Bad Request: message can't be deleted for everyone"),
	}
	for _, err := range permanent {
		if isTransientDeleteError(err) {
			t.Errorf("%q should be dropped instead of retried", err)
		}
	}
}

func TestSystemDeleteFailureIsRetainedForPermissionRecovery(t *testing.T) {
	task := &deleteTask{ChatID: -100, MessageID: 99, Reason: DeleteReasonSystem, CreatedAt: time.Now().Unix()}
	if !shouldRetrySystemDeleteFailure(task, time.Now()) {
		t.Fatal("system delete rejection should remain retryable during the retention window")
	}
	old := &deleteTask{ChatID: -100, MessageID: 99, Reason: DeleteReasonSystem, CreatedAt: time.Now().Add(-deleteMaxAge - time.Minute).Unix()}
	if shouldRetrySystemDeleteFailure(old, time.Now()) {
		t.Fatal("system delete task must expire after the retention window")
	}
	other := &deleteTask{ChatID: -100, MessageID: 99, Reason: DeleteReasonBotMessage, CreatedAt: time.Now().Unix()}
	if shouldRetrySystemDeleteFailure(other, time.Now()) {
		t.Fatal("ordinary bot-message failures must keep the existing drop policy")
	}
}

// ── R115：msglog 遗留登记表删除后，删除行为的守护断言迁到这里 ──
//
// 原 msglog 收敛测试里的"不重复删除 / 去重 / 重启不重复入队 / 终态一致"保证
// 属于 delete_queue（outbox 唯一执行者）的语义，随 msglog 删除保留在此。

// 同一 chat:msg 只删除一次；成功后重启不得重放（done 是终态）。
func TestDeleteQueueSuccessIsTerminalAndNotReplayedAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "delete_outbox.jsonl")
	t.Setenv("DELETE_OUTBOX_PATH", path)
	resetDeleteQueueForTest(path)

	// 同一消息登记两次（不同原因）：去重后只应有一条任务。
	enqueueDeleteAt(nil, -1001, 4242, DeleteReasonModeration, time.Now().Add(-time.Second))
	enqueueDeleteAt(nil, -1001, 4242, DeleteReasonBotMessage, time.Now().Add(time.Minute))
	if got := DeleteQueueMetricsSnapshot().Pending; got != 1 {
		t.Fatalf("同一 chat:msg 只能有一条任务（去重）, got %d", got)
	}

	task, _ := claimDeleteTask()
	if task == nil {
		t.Fatal("应能认领待删任务")
	}
	finishDeleteTask(task, deleteKey(task.ChatID, task.MessageID), nil)
	if got := DeleteQueueMetricsSnapshot().Pending; got != 0 {
		t.Fatalf("删除成功后 outbox 应清空, got %d", got)
	}

	// 重启：重新加载 outbox，已删除任务不得复活（否则会重复删除）。
	deleteMu.Lock()
	deleteTasks = map[string]*deleteTask{}
	deleteInflight = map[string]bool{}
	deleteLoaded = false
	deletePath = ""
	ensureDeleteStoreLocked()
	replayed := len(deleteTasks)
	deleteMu.Unlock()
	if replayed != 0 {
		t.Fatalf("重启后不得复活已删除任务（会重复删除）, got %d", replayed)
	}
}

// 永久失败（不可重试）同样是终态；重启不重放，也不重复删除。
func TestDeleteQueuePermanentFailureIsTerminalAndNotReplayed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "delete_outbox.jsonl")
	t.Setenv("DELETE_OUTBOX_PATH", path)
	resetDeleteQueueForTest(path)

	enqueueDeleteAt(nil, -1002, 777, DeleteReasonModeration, time.Now().Add(-time.Second))
	task, _ := claimDeleteTask()
	if task == nil {
		t.Fatal("应能认领待删任务")
	}
	// 非 transient、非系统消息 → DropUnretryable（永久失败）。
	finishDeleteTask(task, deleteKey(task.ChatID, task.MessageID), errors.New("not enough rights"))
	if got := DeleteQueueMetricsSnapshot().Pending; got != 0 {
		t.Fatalf("永久失败后 outbox 应清空, got %d", got)
	}

	deleteMu.Lock()
	deleteTasks = map[string]*deleteTask{}
	deleteInflight = map[string]bool{}
	deleteLoaded = false
	deletePath = ""
	ensureDeleteStoreLocked()
	replayed := len(deleteTasks)
	deleteMu.Unlock()
	if replayed != 0 {
		t.Fatalf("重启后不得重放已永久失败的任务, got %d", replayed)
	}
}
