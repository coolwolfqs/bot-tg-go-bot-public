package moderation

import (
	"testing"
	"time"
)

func TestR160StripEdgeRandomSalt(t *testing.T) {
	// 现网实锤：中国 China 走私号每次在首尾随机换 1 个字母/数字绕过重复检测
	a := stripEdgeRandomSalt("d走私水果机低至七折寻散户和实体店出货o")
	b := stripEdgeRandomSalt("9走私水果机低至七折寻散户和实体店出货a")
	want := "走私水果机低至七折寻散户和实体店出货"
	if a != want || b != want {
		t.Fatalf("首尾单字节加盐去重失败: a=%q b=%q want=%q", a, b, want)
	}
	// 短文本或纯英文不得被误裁剪
	for _, keep := range []string{"2026年好", "hello world", "a1测试"} {
		if got := stripEdgeRandomSalt(keep); got != keep {
			t.Errorf("正常文本不应被误裁剪: in=%q got=%q", keep, got)
		}
	}
}

func TestR160NoBanTieredSlidingWindowCooldown(t *testing.T) {
	resetNoBanRiskForTest()
	defer resetNoBanRiskForTest()

	const uid = int64(6725144564)
	const noBanChat = int64(-1001223210400) // 中国 China (NoBan)
	if !noBanGroup(noBanChat) {
		t.Skip("测试环境未配置中国 China 为 NoBan 群")
	}

	base := time.Date(2026, 11, 28, 4, 40, 0, 0, time.Local)
	// 模拟脚本每 15 分钟发一次高置信走私广告（刻意避开 10 分钟突发窗）
	noBanRiskNow = func() time.Time { return base }
	cd1, _, _ := recordNoBanViolation(uid, noBanChat, true)
	if cd1 != 0 {
		t.Fatalf("首次违规不应冷却，got %s", cd1)
	}
	noBanRiskNow = func() time.Time { return base.Add(15 * time.Minute) }
	cd2, _, _ := recordNoBanViolation(uid, noBanChat, true)
	if cd2 != 15*time.Minute {
		t.Fatalf("1 小时内卡间隔 2 次高置信违规应触发 15m 持续冷却，got %s", cd2)
	}

	// 2h 后解禁继续刷，24h 内累计第 5 次触发 30m 惯犯冷却
	noBanRiskNow = func() time.Time { return base.Add(3 * time.Hour) }
	_, _, _ = recordNoBanViolation(uid, noBanChat, false)
	noBanRiskNow = func() time.Time { return base.Add(4 * time.Hour) }
	_, _, _ = recordNoBanViolation(uid, noBanChat, false)
	noBanRiskNow = func() time.Time { return base.Add(5 * time.Hour) }
	cd5, _, _ := recordNoBanViolation(uid, noBanChat, false)
	if cd5 != 30*time.Minute {
		t.Fatalf("24 小时内累计 5 次违规应触发 30m 惯犯冷却，got %s", cd5)
	}
}

func TestR160ExplicitIncomeNicknameScore(t *testing.T) {
	score, _ := usernameScore("点我日入一万")
	if score < 40 {
		t.Fatalf("明牌收益引流昵称「点我日入一万」应至少得 40 分，got %d", score)
	}
}

func TestR160NightQuietHours(t *testing.T) {
	if !isNightQuietHours(time.Date(2026, 11, 28, 3, 15, 0, 0, time.Local)) {
		t.Fatal("03:15 应属于凌晨静默时段")
	}
	if !isNightQuietHours(time.Date(2026, 11, 28, 7, 29, 0, 0, time.Local)) {
		t.Fatal("07:29 应属于凌晨静默时段")
	}
	if isNightQuietHours(time.Date(2026, 11, 28, 7, 30, 0, 0, time.Local)) {
		t.Fatal("07:30 不应属于凌晨静默时段")
	}
	if isNightQuietHours(time.Date(2026, 11, 28, 14, 0, 0, 0, time.Local)) {
		t.Fatal("14:00 不应属于凌晨静默时段")
	}
}
