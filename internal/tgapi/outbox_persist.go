package tgapi

// R113 B3：outbox 的"已持久化"承诺不能静默失效。
//
// action_outbox.jsonl / delete_outbox.jsonl 是重启后重放副作用的唯一依据。
// 此前追加写用 `_, _ = f.Write(...)`，磁盘满 / IO 错误 / 短写都不会被感知，
// 调用方仍然认为"已入队"——进程重启后这些封禁/删除永久丢失。
//
// 现在追加函数返回 error，并在失败时限频打日志 + telemetry 计数，
// 让"耐久队列不可用"在运维面可见。

import (
	"log"
	"sync/atomic"
	"time"

	"tg-go-bot/internal/telemetry"
)

// outboxPersistFailLogAt 上次告警的 unix 秒（单进程共享限频，≥30s 一条）。
var outboxPersistFailLogAt atomic.Int64

// reportOutboxPersistFailure 记录一次 outbox 追加失败。queue 用于区分
// action/delete 两条账本，stage 说明失败阶段（open/write/close/mkdir/marshal）。
func reportOutboxPersistFailure(queue, stage string, err error) {
	now := time.Now().Unix()
	if last := outboxPersistFailLogAt.Load(); now-last >= 30 && outboxPersistFailLogAt.CompareAndSwap(last, now) {
		log.Printf("[%s] outbox 持久化失败(%s)：任务可能仅存在于内存，进程重启会丢失: %v", queue, stage, err)
	}
	telemetry.ObserveAction(queue, "failure", "persist_failed")
}
