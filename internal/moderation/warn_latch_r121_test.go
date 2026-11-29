package moderation

// R121 P3：警告升级闩锁 —— "每累计到阈值只升级一次"（生产：519 次升级来自 36 个用户，
// 单人最多 60 次；NoBan 群永不封禁导致计数长期 ≥ 阈值）。

import (
	"testing"

	"tg-go-bot/internal/punish"
)

func TestWarnEscalationLatchEscalatesOncePerThreshold(t *testing.T) {
	punish.ResetWarnForTest()
	resetWarnEscalationForTest()
	t.Cleanup(func() {
		punish.ResetWarnForTest()
		resetWarnEscalationForTest()
	})

	const threshold = 2
	userID := int64(990020)
	// 第 1 次警告：低于阈值，不升级。
	if warnEscalationDue(userID, punish.BumpWarnCount(userID), threshold) {
		t.Fatal("第 1 次警告（低于阈值）不应升级")
	}
	// 第 2 次：达到阈值 → 升级，且计数归零。
	if !warnEscalationDue(userID, punish.BumpWarnCount(userID), threshold) {
		t.Fatal("第 2 次警告（达到阈值）应升级")
	}
	if got := punish.WarnCount(userID); got != 0 {
		t.Fatalf("升级后警告计数应归零（每累计到阈值只升级一次）, got %d", got)
	}
	// 冷却窗口内继续收到警告（计数再次 ≥ 阈值）也不得重复升级。
	for i := 0; i < 4; i++ {
		if warnEscalationDue(userID, punish.BumpWarnCount(userID), threshold) {
			t.Fatalf("冷却窗口内不应重复升级（第 %d 次累计）", i+3)
		}
	}
	// 冷却到期（测试用钩子清闩锁）→ 已达阈值，应再升级一次（并再次归零）。
	resetWarnEscalationForTest()
	if !warnEscalationDue(userID, punish.BumpWarnCount(userID), threshold) {
		t.Fatal("冷却到期后应再次升级")
	}
	if got := punish.WarnCount(userID); got != 0 {
		t.Fatalf("第二次升级后计数应再次归零, got %d", got)
	}

	// 低于阈值永不升级；非法阈值（0/负）视为关闭。
	if warnEscalationDue(990021, 1, threshold) {
		t.Fatal("低于阈值不应升级")
	}
	if warnEscalationDue(990022, 99, 0) {
		t.Fatal("阈值 <= 0 不应升级")
	}
}
