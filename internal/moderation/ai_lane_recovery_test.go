package moderation

// R113 A2：AI 降级 lane（aiFallbackLoop）的 panic 隔离测试。
//
// 主 lane（processAITask）本来就有 defer common.RecoverGoroutine，降级 lane 没有：
// 单次 panic 会终止整个进程（systemd 重启期间 13 群失去审核），且 lane 会少一个
// 消费者。本测试用 nil 任务注入确定性 panic（消费闭包内 task.kwHint 必 nil 解引用）。
//
// 设计说明：这里用一个**本地 channel 复刻 lane 循环**，而不是调用 initAIWorkers()
// 启动进程级 worker 池——后者会把 AI worker/降级 lane 提前拉起来，改变同包其它
// 用例的全局时序（进程级状态跨用例泄漏）。被验证的 aiFallbackConsume 正是 lane
// 每轮实际调用的函数。

import "testing"

func TestAIFallbackLaneSurvivesTaskPanic(t *testing.T) {
	ch := make(chan *aiTask, 4)
	ch <- nil // 第 1 条：panic 必须被 aiFallbackConsume 内恢复（未恢复会终止整个测试进程）
	ch <- nil // 第 2 条：恢复后 lane 仍能继续消费
	close(ch)

	consumed := 0
	for task := range ch {
		aiFallbackConsume(task)
		consumed++
	}
	if consumed != 2 {
		t.Fatalf("panic 后降级 lane 应继续消费，实际消费 %d 条", consumed)
	}
}
