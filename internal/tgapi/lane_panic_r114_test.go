package tgapi

// R114 §2：panic 与"可重试错误"分离。
//
// 不变式（必须由测试证明）：
//  1. 任何一次 panic 都不会让同一条任务产生第二次副作用；
//  2. panic 后 lane 仍能继续消费（lane_panic_test.go 的既有断言保留）；
//  3. transient 网络错误仍按退避重试。

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/telemetry"
)

// readDeadLetterLines 读取 DLQ 文件里的 JSON 行。
func readDeadLetterLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("DLQ 行不是合法 JSON: %v (%s)", err, line)
		}
		out = append(out, m)
	}
	return out
}

func panicIsolatedCount() int64 {
	snap := telemetry.Snapshot()
	// ObserveAction 只是计数，没有单独读取器：通过 Actions.ByKind 读取。
	if snap.Actions.ByKind == nil {
		return 0
	}
	total := 0
	for kind, n := range snap.Actions.ByKind {
		if strings.HasSuffix(kind, "_panic_isolated") {
			total += n
		}
	}
	return int64(total)
}

// panic 后任务必须进入 DLQ、不再被重试，并在重启重放后依然不被执行。
func TestActionPanicIsDeadLetteredAndNeverRetried(t *testing.T) {
	dir := t.TempDir()
	outbox := filepath.Join(dir, "action_outbox.jsonl")
	dlq := filepath.Join(dir, "action-dlq.jsonl")
	t.Setenv("ACTION_OUTBOX_PATH", outbox)
	t.Setenv("ACTION_DLQ_PATH", dlq)
	resetActionQueueForTest(outbox)

	now := time.Now().Unix()
	key := actionKey(ActionBan, -100, 95001)
	enqueueAction(&tgbotapi.BotAPI{Token: "123:tok"}, &actionTask{
		ChatID: -100, UserID: 95001, Type: ActionBan, Source: "panic-dlq", CreatedAt: now, NextAt: now,
	})
	if _, ok := actionTasks[key]; !ok {
		t.Fatal("任务应已入队")
	}
	before := panicIsolatedCount()

	// 注入 panic（与 lane 内恢复路径同一函数）。
	recoverActionTask(key, "injected panic: duplicated side effect risk")

	if _, ok := actionTasks[key]; ok {
		t.Fatal("panic 后任务不得留在活跃队列（不得再次执行）")
	}
	if ActionQueueMetricsSnapshot().InFlight != 0 {
		t.Fatal("panic 后不得残留 in-flight 认领")
	}
	entries := readDeadLetterLines(t, dlq)
	if len(entries) != 1 {
		t.Fatalf("应写 1 条死信, got %d", len(entries))
	}
	entry := entries[0]
	if entry["queue"] != "action" || entry["key"] != key || entry["type"] != "ban" {
		t.Fatalf("死信内容不完整: %+v", entry)
	}
	if !strings.Contains(entry["panic"].(string), "injected panic") {
		t.Fatalf("死信应保留 panic 摘要: %+v", entry)
	}
	if entry["at"] == nil || entry["at"] == "" {
		t.Fatal("死信应带时间戳")
	}
	if panicIsolatedCount() <= before {
		t.Fatal("telemetry action_panic_isolated 计数应 +1")
	}

	// 重启重放：outbox 里的 dlq 事件必须把该任务终结，不能重新加载执行。
	raw, err := os.ReadFile(outbox)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"op":"dlq"`) {
		t.Fatalf("outbox 应记录 dlq 事件: %s", string(raw))
	}
	actionMu.Lock()
	actionTasks = map[string]*actionTask{}
	actionInflight = map[string]bool{}
	actionLoaded = false
	actionPath = ""
	ensureActionStoreLocked()
	_, replayed := actionTasks[key]
	actionMu.Unlock()
	if replayed {
		t.Fatal("重启后不得重新加载已被死信化的任务")
	}
}

// 删除是幂等操作：允许最多一次重试，第二次 panic 起转入 DLQ。
func TestDeletePanicAllowsSingleIdempotentRetryThenDeadLetter(t *testing.T) {
	dir := t.TempDir()
	outbox := filepath.Join(dir, "delete_outbox.jsonl")
	dlq := filepath.Join(dir, "delete-dlq.jsonl")
	t.Setenv("DELETE_OUTBOX_PATH", outbox)
	t.Setenv("DELETE_DLQ_PATH", dlq)
	resetDeleteQueueForTest(outbox)

	key := deleteKey(-100, 96001)
	enqueueDeleteAt(nil, -100, 96001, DeleteReasonModeration, time.Now())

	// 第一次 panic：保留任务 + PanicRetries=1（允许最后一次幂等重试）。
	recoverDeleteTask(key, "first panic")
	deleteMu.Lock()
	task := deleteTasks[key]
	retries := 0
	if task != nil {
		retries = task.PanicRetries
	}
	deleteMu.Unlock()
	if task == nil || retries != 1 {
		t.Fatalf("首次 panic 应保留任务并允许一次重试: task=%+v retries=%d", task, retries)
	}
	if n := len(readDeadLetterLines(t, dlq)); n != 0 {
		t.Fatalf("首次 panic 不应写死信, got %d", n)
	}

	// 第二次 panic：不得再重试，转入 DLQ。
	recoverDeleteTask(key, "second panic")
	if _, ok := deleteTasks[key]; ok {
		t.Fatal("第二次 panic 后任务必须离开活跃队列（不得第三次执行）")
	}
	entries := readDeadLetterLines(t, dlq)
	if len(entries) != 1 || entries[0]["queue"] != "delete" || entries[0]["key"] != key {
		t.Fatalf("第二次 panic 应写 1 条 delete 死信: %+v", entries)
	}
}

// 发送任务没有重试语义：panic 只写 DLQ（不含消息正文）并继续消费。
func TestSendPanicDeadLetterHasNoMessageText(t *testing.T) {
	dir := t.TempDir()
	dlq := filepath.Join(dir, "delete-dlq.jsonl")
	t.Setenv("DELETE_DLQ_PATH", dlq)

	appendQueueDeadLetter(deleteDeadLetterPath(), queueDeadLetter{
		Queue: "send", Key: "-100", Type: string(DeleteReasonBotMessage), ChatID: -100, Panic: "boom",
	})
	entries := readDeadLetterLines(t, dlq)
	if len(entries) != 1 || entries[0]["queue"] != "send" {
		t.Fatalf("应写 1 条 send 死信: %+v", entries)
	}
	if _, hasText := entries[0]["text"]; hasText {
		t.Fatal("死信不得包含消息正文")
	}
	if !strings.Contains(entries[0]["panic"].(string), "boom") {
		t.Fatalf("死信应保留 panic 摘要: %+v", entries[0])
	}
}

// 回归：transient 网络错误仍按退避重试（不得被 panic 语义影响）。
func TestTransientErrorStillRetriesAfterR114(t *testing.T) {
	dir := t.TempDir()
	outbox := filepath.Join(dir, "action_outbox.jsonl")
	t.Setenv("ACTION_OUTBOX_PATH", outbox)
	resetActionQueueForTest(outbox)

	now := time.Now().Unix()
	key := actionKey(ActionRestrict, -100, 97001)
	enqueueAction(nil, &actionTask{ChatID: -100, UserID: 97001, Type: ActionRestrict, Source: "transient", CreatedAt: now, NextAt: now})

	outcome, _, attempts := applyActionResult(nil, key, errors.New("context deadline exceeded"))
	if outcome != actionOutcomeRetry {
		t.Fatalf("transient 错误应重试, got %v", outcome)
	}
	if attempts != 1 {
		t.Fatalf("首次重试 attempts=1, got %d", attempts)
	}
	actionMu.Lock()
	task := actionTasks[key]
	actionMu.Unlock()
	if task == nil || task.NextAt <= now {
		t.Fatalf("transient 失败后任务应按退避保留: %+v", task)
	}
}
