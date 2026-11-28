package appeal

// R124 差分对拍：preAppealCheckWithReason 的判定/顺序/文案。
//
// 本文件刻意只依赖 **R122 已存在** 的符号，因此可以原样放进父提交 868d970 的树上编译：
// 用同一份测试分别在 868d970 与 27cdcb8 上运行，比较 DUMP 输出即可证明 R124
// "precheck 判定与原因码不变"（不止静态 diff）。
//
// 数字统一遮蔽为 N（冷却剩余分钟数依赖当前时间，属非语义波动）。

import (
	"fmt"
	"regexp"
	"testing"
	"time"

	"tg-go-bot/internal/punish"
)

func TestZZR124PrecheckDump(t *testing.T) {
	// 安全护栏：storage.go 在 CONFIG_PATH 为空时回落到生产 /opt/tg-unban-bot。
	// 必须先把计数/状态文件重定向到临时目录，绝不能写到生产路径。
	t.Setenv("CONFIG_PATH", t.TempDir()+"/config.json")

	const uid = int64(883001)
	digits := regexp.MustCompile(`[0-9]+`)
	mask := func(s string) string { return digits.ReplaceAllString(s, "N") }
	dump := func(label string, msg string, ok bool, reason string) {
		fmt.Printf("DUMP|%s|ok=%t|reason=%s|msg=%s\n", label, ok, reason, mask(msg))
	}

	punish.ResetBanCooldownsForTest()
	ResetForTest()
	msg, ok, reason := preAppealCheckWithReason(uid)
	dump("baseline", msg, ok, reason)

	// 累计上限
	for i := 0; i < MaxAppealCount; i++ {
		IncAppealCount(uid)
	}
	msg, ok, reason = preAppealCheckWithReason(uid)
	dump("max_count", msg, ok, reason)

	// 累计上限 + 冷却 → 上限优先
	punish.SeedBanCooldownForTest(uid, time.Now().Add(-time.Minute).Unix())
	msg, ok, reason = preAppealCheckWithReason(uid)
	dump("max_count+cooldown", msg, ok, reason)
	punish.ClearBanCooldownForTest(uid)
	ResetForTest()

	// 封禁冷却
	punish.SeedBanCooldownForTest(uid, time.Now().Add(-time.Minute).Unix())
	msg, ok, reason = preAppealCheckWithReason(uid)
	dump("cooldown", msg, ok, reason)

	// 冷却期间多次被拒不消耗每日次数：清冷却后仍放行
	for i := 0; i < maxAttemptsPerDay+2; i++ {
		preAppealCheckWithReason(uid)
	}
	punish.ClearBanCooldownForTest(uid)
	msg, ok, reason = preAppealCheckWithReason(uid)
	dump("after_cooldown_not_consumed", msg, ok, reason)
	ResetForTest()

	// 封禁冷却 + 每日次数耗尽 → 冷却优先
	punish.SeedBanCooldownForTest(uid, time.Now().Add(-time.Minute).Unix())
	for i := 0; i < maxAttemptsPerDay; i++ {
		allowAppealAttempt(uid)
	}
	msg, ok, reason = preAppealCheckWithReason(uid)
	dump("cooldown+daily", msg, ok, reason)
	punish.ClearBanCooldownForTest(uid)
	msg, ok, reason = preAppealCheckWithReason(uid)
	dump("daily_only", msg, ok, reason)
	ResetForTest()

	// 三个条件同时成立 → 累计上限优先
	for i := 0; i < MaxAppealCount; i++ {
		IncAppealCount(uid)
	}
	punish.SeedBanCooldownForTest(uid, time.Now().Add(-time.Minute).Unix())
	for i := 0; i < maxAttemptsPerDay; i++ {
		allowAppealAttempt(uid)
	}
	msg, ok, reason = preAppealCheckWithReason(uid)
	dump("all_three", msg, ok, reason)
	punish.ClearBanCooldownForTest(uid)
	ResetForTest()
}
