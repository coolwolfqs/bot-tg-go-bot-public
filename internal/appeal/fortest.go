package appeal

import "tg-go-bot/internal/common"

// ResetForTest 清空申诉模块的包级运行态（测试专用；生产代码从不调用）。
//
// R117（TEST_FLAKINESS_2026-10-18.md §2.4 补项）：申诉有四处**进程级**状态，黑盒用例
// 复用固定用户 ID（777001/777002/777003）与固定群 A/B/C，跨迭代时会互相污染：
//
//	appeals         进行中的申诉会话（未清 → 第 2 轮拿到上一轮的终态会话）
//	attemptTs       单用户 24h 尝试计数（上限 5 次/日）
//	appealRateTimes 全局 60s 速率窗口（上限 20 次/分 → 超限会 sleep 到最旧记录过期）
//	appealCount     单用户**累计成功解封次数**（上限 MaxSuccessCount/MaxAppealCount）——
//	                这是实测的主因：黑盒两个申诉成功用例每轮各 +1，第 3 轮即达上限，
//	                此后 handleConfirm 在 GetAppealCount 处直接拒绝、连队都不入。
//
// 表现即 flows_test.go 的"确认后应执行解封"超时（3s）。
//
// 刻意**不重置** appealStateOnce / appealStatePath：`sync.Once` 重置会与并发的
// getAppeal 竞争；清空内存表后内存即权威，且每个黑盒用例使用独立 CONFIG_PATH 目录，
// 不存在跨用例读回旧文件的问题。
func ResetForTest() {
	appealsMu.Lock()
	appeals = make(map[int64]*common.UserAppeal)
	appealsMu.Unlock()

	attemptMu.Lock()
	attemptTs = map[int64][]int64{}
	attemptMu.Unlock()

	appealRateMu.Lock()
	appealRateTimes = nil
	appealRateMu.Unlock()

	appealMu.Lock()
	appealCount = map[int64]int{}
	appealStorageDegraded = false
	appealMu.Unlock()

	// R128：/start 受限扫描的进程内缓存/限频状态与可注入时钟，同样是跨用例需要重置的
	// 包级状态（否则同一 userID 会命中其它用例的旧缓存/被限频，看到过期结果）。
	ResetRestrictScanStateForTest()
	SetRestrictScanClockForTest(nil)
}
