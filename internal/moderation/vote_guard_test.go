package moderation

import (
	"strings"
	"testing"
	"time"

	"tg-go-bot/internal/common"
)

// ── R114 §1 投票护栏：资格 ──────────────────────────────

func TestVoteEligibilityRequiresVerificationAndMemberAge(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name string
		in   voteEligibilityInputs
		want bool
	}{
		{"管理员始终可投", voteEligibilityInputs{IsAdmin: true, AdminKnown: true, Verified: false, Now: now}, true},
		{"未验证新成员被拒", voteEligibilityInputs{Verified: false, FirstSeenUnix: now.Add(-30 * 24 * time.Hour).Unix(), Now: now, MinMemberDays: 3}, false},
		{"已验证但入群不足 3 天被拒", voteEligibilityInputs{Verified: true, FirstSeenUnix: now.Add(-2 * 24 * time.Hour).Unix(), Now: now, MinMemberDays: 3}, false},
		{"已验证且满 3 天可投", voteEligibilityInputs{Verified: true, FirstSeenUnix: now.Add(-3 * 24 * time.Hour).Unix(), Now: now, MinMemberDays: 3}, true},
		{"无首见记录 fail-closed 被拒", voteEligibilityInputs{Verified: true, FirstSeenUnix: 0, Now: now, MinMemberDays: 3}, false},
		{"身份未知按普通成员处理", voteEligibilityInputs{IsAdmin: true, AdminKnown: false, Verified: false, Now: now}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg, allowed := voteEligibility(tc.in)
			if allowed != tc.want {
				t.Fatalf("allowed=%v want %v (msg=%q)", allowed, tc.want, msg)
			}
			if !allowed && strings.TrimSpace(msg) == "" {
				t.Fatal("拒绝时必须给出明确提示")
			}
		})
	}
}

// ── R114 §1 投票护栏：速率 ──────────────────────────────

func testPunishment(policy ...func(*common.PunishmentSettings)) common.PunishmentSettings {
	p := common.PunishmentSettings{
		CrossGroupBan: true, VoteLimit: 3, VoteTimeoutMinutes: 10, WarnBanThreshold: 3,
		VoteMinMemberDays: 3, VoteUserCooldownSeconds: 60,
		VoteGroupBurstLimit: 5, VoteGroupBurstWindowSeconds: 300,
	}
	for _, fn := range policy {
		fn(&p)
	}
	return p
}

func TestVoteRateGateUserCooldown(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	gate := newVoteRateGate(func() time.Time { return now })
	policy := testPunishment()

	if deny, ok := gate.allow(-100, 7, policy, false); !ok {
		t.Fatalf("首次投票应放行: %s", deny)
	}
	gate.record(-100, 7, policy)

	if deny, ok := gate.allow(-100, 7, policy, false); ok {
		t.Fatal("60s 内第二次点击应被拒绝")
	} else if !strings.Contains(deny, "频繁") {
		t.Fatalf("节流提示不明确: %q", deny)
	}

	now = now.Add(59 * time.Second)
	if _, ok := gate.allow(-100, 7, policy, false); ok {
		t.Fatal("59s 时仍应被冷却拒绝")
	}
	now = now.Add(1 * time.Second)
	if deny, ok := gate.allow(-100, 7, policy, false); !ok {
		t.Fatalf("冷却结束后应恢复: %s", deny)
	}
	// 另一个用户不受影响（额度按 用户×群 计）。
	if deny, ok := gate.allow(-100, 8, policy, false); !ok {
		t.Fatalf("不同用户不应受同一冷却影响: %s", deny)
	}
}

func TestVoteRateGateGroupBurstTriggersCooldown(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	gate := newVoteRateGate(func() time.Time { return now })
	policy := testPunishment()

	// 窗口内前 5 票（不同用户）全部放行并计入。
	for i := int64(1); i <= 5; i++ {
		if deny, ok := gate.allow(-100, i, policy, false); !ok {
			t.Fatalf("第 %d 票应放行: %s", i, deny)
		}
		gate.record(-100, i, policy)
	}
	// 第 6 票触发群级冷却，且不消耗该用户额度。
	deny, ok := gate.allow(-100, 6, policy, false)
	if ok {
		t.Fatal("窗口内第 6 票应触发群级冷却")
	}
	if !strings.Contains(deny, "本群投票过于频繁") {
		t.Fatalf("群级冷却提示不明确: %q", deny)
	}
	// 管理员不受群级突发与同人冷却限制（管理员始终可投）。
	if deny, ok := gate.allow(-100, 99, policy, true); !ok {
		t.Fatalf("管理员不应被群级突发限制: %s", deny)
	}
	gate.record(-100, 99, policy)
	if deny, ok := gate.allow(-100, 99, policy, true); !ok {
		t.Fatalf("管理员不应被同人冷却限制: %s", deny)
	}
	// 冷却到期后恢复。
	now = now.Add(time.Duration(policy.VoteGroupBurstWindowSeconds) * time.Second)
	if deny, ok := gate.allow(-100, 6, policy, false); !ok {
		t.Fatalf("群级冷却到期后应恢复: %s", deny)
	}
}

func TestVoteRateGateDeniedClicksDoNotConsumeQuota(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	gate := newVoteRateGate(func() time.Time { return now })
	policy := testPunishment()

	// 先把群级突发额度用满（不同用户各记一票）。
	for i := int64(1); i <= int64(policy.VoteGroupBurstLimit); i++ {
		if _, ok := gate.allow(-200, i, policy, false); !ok {
			t.Fatalf("第 %d 票应放行", i)
		}
		gate.record(-200, i, policy)
	}
	// 用户 7 的点击被群级冷却拒绝（不得消耗其额度）。
	if _, ok := gate.allow(-200, 7, policy, false); ok {
		t.Fatal("群级冷却期间应拒绝")
	}
	// 群级冷却结束后，用户 7 仍应能投票——被拒绝的点击没有写入 user cooldown。
	now = now.Add(time.Duration(policy.VoteGroupBurstWindowSeconds) * time.Second)
	if deny, ok := gate.allow(-200, 7, policy, false); !ok {
		t.Fatalf("被拒绝的点击不应消耗用户额度: %s", deny)
	}
}

// ── R114 §1 跨群扇出护栏 ─────────────────────────────────

func TestVoteCrossGroupDecisionGuardrail(t *testing.T) {
	// R114 产品决策（2026-10-18）：投票 spam 裁决跨群扇出的唯一条件是实锤证据，
	// 且 punishment.cross_group_ban（含 delete_only 模板）优先。
	cases := []struct {
		name          string
		crossGroupBan bool
		hard          bool
		hardReason    string
		want          bool
		wantReason    string
	}{
		{"delete_only 模板：无实锤也永不扇出", false, false, "", false, "policy.cross_group_ban=false"},
		{"delete_only 模板：即使实锤也不扇出", false, true, "local_keyword=ad 0.95", false, "policy.cross_group_ban=false"},
		{"无实锤：仅本群处置", true, false, "", false, "no_hard_evidence"},
		{"实锤：允许跨群", true, true, "local_keyword=ad 0.95", true, "hard_evidence=local_keyword=ad 0.95"},
		{"实锤（预审分数）：允许跨群", true, true, "pre_review_score=90", true, "hard_evidence=pre_review_score=90"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := voteCrossGroupDecision(tc.crossGroupBan, tc.hard, tc.hardReason)
			if got != tc.want {
				t.Fatalf("crossGroup=%v want %v (reason=%s)", got, tc.want, reason)
			}
			if reason != tc.wantReason {
				t.Fatalf("reason=%q want %q", reason, tc.wantReason)
			}
		})
	}
}

func TestVoteHardEvidence(t *testing.T) {
	// 命中高置信本地关键词 → 实锤。
	hit := &common.VoteState{MsgText: "出售TG号接码成品号"}
	if hard, reason := voteHardEvidence(hit); !hard {
		t.Fatalf("高置信关键词命中应视为实锤: %s", reason)
	}
	// 预审分数 ≥85 → 实锤（punish restrict 档）。
	scored := &common.VoteState{MsgText: "普通聊天内容", ReviewScore: 90}
	if hard, reason := voteHardEvidence(scored); !hard {
		t.Fatalf("预审分数 ≥85 应视为实锤: %s", reason)
	}
	// 无关键词、低分 → 非实锤。
	plain := &common.VoteState{MsgText: "今晚八点老地方集合出发去爬山", ReviewScore: 50}
	if hard, reason := voteHardEvidence(plain); hard {
		t.Fatalf("普通内容不应视为实锤: %s", reason)
	}
}
