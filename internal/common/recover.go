package common

import (
	"log"
	"runtime/debug"
)

// RecoverGoroutine 后台 goroutine 的 panic 兑底，防止整个进程崩溃。
// R38：从 moderation/voting.go 提升到 common，供所有后台 goroutine 复用
// （punish 同步封禁、moderation 投票/超时/AI worker、common 自身的定时任务等）。
func RecoverGoroutine(name string) {
	if r := recover(); r != nil {
		log.Printf("[goroutine] %s panic 已恢复: %v\n%s", name, r, debug.Stack())
	}
}
