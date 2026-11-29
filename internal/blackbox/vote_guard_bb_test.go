package blackbox

// R114 §1 投票护栏的端到端回归：
//  1) 未验证/无首见记录的新成员不能推动投票裁决（fail-closed）；
//  2) 投票 spam 裁决默认不再跨群永久封禁（仅本群处置）。

import (
	"testing"
	"time"

	"tg-go-bot/internal/moderation"
)

func TestBBVoteEligibilityBlocksNewMember(t *testing.T) {
	h := newHarness(t)
	target := int64(39011) // 未占用的老用户 ID（避免 probe 计数跨用例污染）
	moderation.SeedFirstSeenForTest(target, time.Now().Add(-30*24*time.Hour))
	h.sendGroup(h.chat, target, "老号", voteTriggerText)
	if !h.waitFor("投票发起", 3*time.Second, func() bool { return h.voteMsgID() > 0 }) {
		t.Fatal("老号首次试探应发起投票")
	}
	vid := h.voteMsgID()
	h.resetCalls()

	newcomer := int64(63002) // 未经种子：未验证、无首见记录
	for i := 0; i < 3; i++ {
		h.clickCallback(newcomer, "vote_spam", vid, h.chat)
	}
	h.settle(t)
	if h.calledInChat("banChatMember", h.chat) {
		t.Fatalf("未验证新成员不应能推动投票裁决, banned=%+v", h.callsInChat("banChatMember", h.chat))
	}

	// 护栏不得影响管理员一票定案：管理员仍可立即裁决。
	h.mock.setMember(h.chat, adminU, "administrator")
	h.clickVote(adminU, "vote_spam", vid, h.chat)
	if !h.waitFor("管理员一票仍可定案", 3*time.Second, func() bool { return h.mock.called("banChatMember") }) {
		t.Fatal("投票护栏不应影响管理员一票定案")
	}
}

func TestBBVoteSpamBanDoesNotCrossGroupWithoutConfirmation(t *testing.T) {
	h := newHarness(t)
	target := int64(39012)
	moderation.SeedFirstSeenForTest(target, time.Now().Add(-30*24*time.Hour))
	h.sendGroup(h.chat, target, "老号", voteTriggerText)
	if !h.waitFor("投票发起", 3*time.Second, func() bool { return h.voteMsgID() > 0 }) {
		t.Fatal("老号首次试探应发起投票")
	}
	vid := h.voteMsgID()
	h.resetCalls()
	h.mock.setMember(h.chat, adminU, "administrator")
	h.clickVote(adminU, "vote_spam", vid, h.chat)

	if !h.waitFor("本群封禁", 3*time.Second, func() bool {
		for _, c := range h.mock.callsOf("banChatMember") {
			if c.Params["user_id"] == "39012" {
				return true
			}
		}
		return false
	}) {
		t.Fatal("管理员一票应在本群封禁")
	}
	// 只有 1 名管理员确认（且无实锤证据）→ 不得跨群扇出。
	// settle 会先等跨群扇出入队 + 队列排空，再做"未跨群"的负向断言。
	h.settle(t)
	// 归属判定：只统计**本用例目标用户**的跨群封禁调用（群 A/B/C 为固定共享群）。
	for _, c := range h.callsForUser("banChatMember", target) {
		switch c.Params["chat_id"] {
		case "-1001001", "-1001002", "-1001003":
			t.Fatalf("单管理员确认不应跨群永久封禁: %+v", c)
		}
	}
}
