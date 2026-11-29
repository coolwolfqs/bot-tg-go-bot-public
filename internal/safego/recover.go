// Package safego holds the goroutine panic-recovery primitives shared by
// long-running lanes (tgapi queues, moderation workers, …).
//
// It is deliberately a Leaf 0 package with **zero** internal dependencies: the
// tgapi infrastructure layer is only allowed to depend on telemetry, so the
// recovery helper it needs cannot live in common. Keeping it neutral (instead
// of moving it into telemetry) preserves the layering rule that telemetry is an
// observability sink rather than a control-flow helper.
package safego

import (
	"log"
	"runtime/debug"
)

// RecoverGoroutine 后台 goroutine 的 panic 兑底，防止整个进程崩溃。
// 直接作为 defer 使用：`defer safego.RecoverGoroutine("name")`。
func RecoverGoroutine(name string) {
	if r := recover(); r != nil {
		log.Printf("[goroutine] %s panic 已恢复: %v\n%s", name, r, debug.Stack())
	}
}

// RunRecovered 在后台消费 lane 内执行一次消费，并在 panic 时恢复后继续。
//
// RecoverGoroutine 只适合"整个 goroutine 可以退出"的场景：后台 worker 主循环
// 直接 defer 它会让 lane 永久少一个消费者。RunRecovered 只包住**单次消费**，
// 恢复后主循环继续取下一条；onPanic 用于修复队列状态（例如释放 in-flight
// 认领并把任务转入死信），否则未释放的认领会让该队列项永久卡死。
//
// 注意：recover 必须由本函数内的 defer 闭包直接调用（Go 语义），调用方不得
// 再包一层间接调用，也不得在其它 goroutine 中调用它来"接住"别的 goroutine 的
// panic。
func RunRecovered(name string, onPanic func(panicValue any), fn func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[goroutine] %s panic 已恢复: %v\n%s", name, r, debug.Stack())
			if onPanic != nil {
				onPanic(r)
			}
		}
	}()
	fn()
}
