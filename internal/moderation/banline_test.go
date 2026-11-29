package moderation

import (
	"fmt"
	"testing"
	"time"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
)

// ═══ 封禁线：投票裁决 + 封禁冷却 + 警告升级 完整测试（08-07 三线整理） ═══
//
// 封禁线 = 检测命中后到用户被限制的链路：直接封禁（handleSpam）→ 投票裁决
// （StartVote → HandleVote → handleVoteSpamWin/CleanWin/超时）→ 封禁冷却（recordBan）
// → 警告升级（3 次删+警告 → 封禁）。解封线（appeal）依赖本线的冷却机制。

// ── 投票凑满票数裁决 ──

func TestVoteThresholdAction(t *testing.T) {
	cases := []struct {
		name        string
		spam, clean int
		want        string
	}{
		{"3 票垃圾 → 封禁", 3, 0, "spam"},
		{"3 票正常 → 解禁", 0, 3, "clean"},
		{"2/2 未达阈值", 2, 2, ""},
		{"1 票未达阈值", 1, 0, ""},
		{"0 票未达阈值", 0, 0, ""},
		{"4 票垃圾 → 封禁", 4, 1, "spam"},
	}
	for _, c := range cases {
		if got := voteThresholdAction(c.spam, c.clean); got != c.want {
			t.Errorf("%s: voteThresholdAction(%d,%d) = %q, want %q", c.name, c.spam, c.clean, got, c.want)
		}
	}
}

// ── 投票资格校验 ──

func TestCanVote(t *testing.T) {
	v := &common.VoteState{
		UserID:     100,
		SpamVotes:  map[int64]bool{1: true},
		CleanVotes: map[int64]bool{2: true},
	}
	// 未投票的第三方 → 允许
	if _, ok := canVote(v, 99); !ok {
		t.Error("第三方应可投票")
	}
	// 已投过 → 拒绝
	if deny, ok := canVote(v, 1); ok {
		t.Error("已投过 🚫 不应再投")
	} else if deny != "你已经投过票了" {
		t.Errorf("拒绝提示错误: %q", deny)
	}
	if deny, ok := canVote(v, 2); ok {
		t.Error("已投过 ✅ 不应再投")
	} else if deny != "你已经投过票了" {
		t.Errorf("拒绝提示错误: %q", deny)
	}
	// 被审人本人 → 拒绝
	if deny, ok := canVote(v, 100); ok {
		t.Error("被审人不能投自己")
	} else if deny != "你不能对自己投票" {
		t.Errorf("拒绝提示错误: %q", deny)
	}
}

// ── 封禁冷却（封禁线 → 解封线衔接的关键机制） ──
// handleSpam / handleVoteSpamWin 封禁时 recordBan → appeal.preAppealCheck 据此
// 拒绝 30 分钟内的自动解封（封了秒解 = 形同虚设）。

func TestBanCooldownMechanism(t *testing.T) {
	const uid = 20260807
	// 清理可能残留的冷却（R38：状态归一到 punish 包）
	punish.ClearBanCooldownForTest(uid)

	// 未记录 → 无冷却（可申诉）
	if rem := punish.BanCooldownRemaining(uid); rem != 0 {
		t.Fatalf("未记录时冷却应 0, got %v", rem)
	}
	// 封禁后 → 30 分钟内冷却生效
	punish.RecordBan(uid)
	if rem := punish.BanCooldownRemaining(uid); rem <= 0 || rem > punish.BanAppealCooldown {
		t.Fatalf("封禁后冷却应在 (0, 30min], got %v", rem)
	}
	// 不同用户隔离
	if rem := punish.BanCooldownRemaining(uid + 1); rem != 0 {
		t.Errorf("不同用户不应共享冷却: %v", rem)
	}
	// 冷却过期自动清除 → 恢复可申诉
	punish.SeedBanCooldownForTest(uid, time.Now().Add(-punish.BanAppealCooldown-time.Minute).Unix())
	if rem := punish.BanCooldownRemaining(uid); rem != 0 {
		t.Errorf("过期冷却应清除, got %v", rem)
	}
	// 清理
	punish.ClearBanCooldownForTest(uid)
}

// ── 封禁冷却防膨胀 ──

func TestBanCooldownEviction(t *testing.T) {
	// 灌入超过上限的旧记录（全部过期），触发清理
	cutoff := time.Now().Add(-2 * punish.BanAppealCooldown).Unix()
	for i := 0; i < 5010; i++ {
		punish.SeedBanCooldownForTest(int64(9000000+i), cutoff)
	}
	// 触发一次记录（内部清理过期项）
	punish.RecordBan(77777)
	n := punish.BanCooldownSizeForTest()
	if n > 5005 {
		t.Errorf("冷却表应清理过期项, 剩余 %d", n)
	}
	// 清理
	for i := 0; i < 5010; i++ {
		punish.ClearBanCooldownForTest(int64(9000000 + i))
	}
	punish.ClearBanCooldownForTest(77777)
}

// ── 警告升级：72h 内 3 次删+警告 → 升级封禁（handleWarn → handleSpam 路径） ──

func TestBanLineWarnEscalation(t *testing.T) {
	const uid = 42424201
	// 重置该用户警告计数（防测试间污染；R38：状态归一到 punish 包）
	punish.SeedWarnForTest(uid, 0)

	for i := 0; i < punish.WarnBanThreshold; i++ {
		n := punish.BumpWarnCount(uid)
		if i < punish.WarnBanThreshold-1 && n != i+1 {
			t.Fatalf("第%d次警告计数 = %d", i+1, n)
		}
		if i == punish.WarnBanThreshold-1 && n < punish.WarnBanThreshold {
			t.Fatalf("第3次警告后计数应 ≥%d, got %d", punish.WarnBanThreshold, n)
		}
	}
	// 升级条件：累计 ≥ WarnBanThreshold → handleWarn 走 handleSpam（封禁线）并 recordBan
	if punish.WarnCount(uid) < punish.WarnBanThreshold {
		t.Fatalf("警告计数 %d < 阈值 %d", punish.WarnCount(uid), punish.WarnBanThreshold)
	}
	// 清理
	punish.SeedWarnForTest(uid, 0)
}

// ── 警告窗口：72h 过期重置（与 warncount_test 的 TestWarnWindowReset 互补：本测试验证封禁线升级条件） ──

func TestBanLineWarnWindowReset(t *testing.T) {
	const uid = 42424202
	punish.SeedWarnForTest(uid, 0)
	punish.BumpWarnCount(uid)
	// 把 LastTs 改到 73h 前 → 过期
	punish.SeedWarnLastTsForTest(uid, time.Now().Add(-73*time.Hour).Unix())
	if n := punish.BumpWarnCount(uid); n != 1 {
		t.Errorf("过期后重新计数应为 1, got %d", n)
	}
	punish.SeedWarnForTest(uid, 0)
}

// ── 试探累计：72h 内 ≥2 次试探 → 封禁（probe_state 持久化） ──

func TestBanLineProbeThreshold(t *testing.T) {
	const uid = 42424203
	probeMu.Lock()
	delete(probeCounts, fmt.Sprint(uid))
	probeMu.Unlock()

	n1 := bumpProbe(uid)
	if n1 != 1 {
		t.Fatalf("首次试探计数 = %d", n1)
	}
	n2 := bumpProbe(uid)
	if n2 < probeBanThreshold() {
		t.Errorf("第2次试探计数 %d 应 ≥ 阈值 %d（封禁条件）", n2, probeBanThreshold())
	}
	probeMu.Lock()
	delete(probeCounts, fmt.Sprint(uid))
	probeMu.Unlock()
}

// ── 管理员一票定案（08-07 用户规则，纯逻辑） ──
// 补充覆盖：管理员点 clean 立即解禁；非管理员/身份验证失败 → 普通计数（voteThresholdAction 兜底）

func TestAdminVoteOverridesThreshold(t *testing.T) {
	// 管理员一票 = 最终确认：无需凑满 VoteLimit（3 票）
	if got := adminVoteAction(true, true, "vote_spam"); got != adminVoteActSpam {
		t.Errorf("管理员点 🚫 应立即封禁, got %d", got)
	}
	if got := adminVoteAction(true, true, "vote_clean"); got != adminVoteActClean {
		t.Errorf("管理员点 ✅ 应立即解禁, got %d", got)
	}
	// 非管理员即使已有 2 票 🚫 也不触发管理员路径（走 voteThresholdAction 到 3 票）
	if got := voteThresholdAction(2, 0); got != "" {
		t.Errorf("2 票不应提前裁决, got %q", got)
	}
}
