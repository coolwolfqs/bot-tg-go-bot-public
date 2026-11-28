package tgapi

// R114 §2：后台 lane panic 的死信（DLQ）记录。
//
// 背景（REVIEW-BOT B5）：panic 若发生在"副作用已发生之后"（Telegram 调用成功、
// 账本尚未更新），按退避重试会**重复执行**同一条处罚/删除。因此 R114 起：
//   - panic 不再进入常规退避重试，而是把任务移出活跃队列并写入 DLQ；
//   - 只有声明为幂等的删除类任务允许"最多一次"重试（见 delete_queue）；
//   - 每次 panic 都计 telemetry `action_panic_isolated` 并保留原始任务体、
//     panic 摘要与时间戳，便于人工核查。
//
// DLQ 文件与 outbox 同目录（`ACTION_DLQ_PATH` / `DELETE_DLQ_PATH` 可覆盖），
// 只追加、不参与重放；同时向 outbox 追加一条 `dlq` 事件，让重启后该任务
// 不会被重新加载执行。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tg-go-bot/internal/telemetry"
)

// queueDeadLetter 一条死信记录（不含消息正文，避免把用户内容写进运维文件）。
type queueDeadLetter struct {
	At       string `json:"at"`
	Queue    string `json:"queue"`
	Key      string `json:"key"`
	Type     string `json:"type,omitempty"`
	ChatID   int64  `json:"chatId,omitempty"`
	UserID   int64  `json:"userId,omitempty"`
	Source   string `json:"source,omitempty"`
	Attempts int    `json:"attempts,omitempty"`
	Panic    string `json:"panic"`
	Detail   string `json:"detail,omitempty"`
}

func actionDeadLetterPath() string {
	if p := strings.TrimSpace(os.Getenv("ACTION_DLQ_PATH")); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("CONFIG_PATH")); p != "" {
		return filepath.Join(filepath.Dir(p), "action-dlq.jsonl")
	}
	return "/opt/tg-unban-bot/action-dlq.jsonl"
}

func deleteDeadLetterPath() string {
	if p := strings.TrimSpace(os.Getenv("DELETE_DLQ_PATH")); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("CONFIG_PATH")); p != "" {
		return filepath.Join(filepath.Dir(p), "delete-dlq.jsonl")
	}
	return "/opt/tg-unban-bot/delete-dlq.jsonl"
}

// appendQueueDeadLetter 追加一条死信记录（best-effort；失败仍会留下限频告警）。
func appendQueueDeadLetter(path string, entry queueDeadLetter) {
	if strings.TrimSpace(path) == "" {
		return
	}
	if entry.At == "" {
		entry.At = time.Now().UTC().Format(time.RFC3339Nano)
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		reportOutboxPersistFailure("死信队列", "marshal", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		reportOutboxPersistFailure("死信队列", "mkdir", err)
		return
	}
	f, err := guardedOpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		reportOutboxPersistFailure("死信队列", "open", err)
		return
	}
	defer f.Close()
	_ = f.Chmod(0o600)
	if _, err := f.Write(append(raw, '\n')); err != nil {
		reportOutboxPersistFailure("死信队列", "write", err)
	}
}

// panicSummary 把 recover() 的值压成一行可读摘要（限长，避免日志/文件膨胀）。
func panicSummary(r any) string {
	text := strings.NewReplacer("\n", " ", "\r", " ").Replace(strings.TrimSpace(toStringPanic(r)))
	return truncateRunes(text, 300)
}

func toStringPanic(r any) string {
	switch v := r.(type) {
	case nil:
		return "unknown panic"
	case string:
		return v
	case error:
		return v.Error()
	default:
		if b, err := json.Marshal(v); err == nil {
			return string(b)
		}
		return "panic value"
	}
}

func truncateRunes(s string, n int) string {
	runes := []rune(s)
	if n <= 0 || len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

// observePanicIsolated 记录一次"panic 已被隔离"的遥测计数与事件。
func observePanicIsolated(queue, detail string) {
	telemetry.ObserveAction(queue+"_panic_isolated", "failure", "panic")
	telemetry.RecordEvent(telemetry.Event{
		Type:    "action",
		Action:  queue + "_panic_isolated",
		Outcome: "dead_letter",
		Detail:  detail,
	})
}
