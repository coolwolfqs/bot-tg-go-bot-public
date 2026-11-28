package blackbox

import (
	"testing"
	"time"

	"tg-go-bot/internal/moderation"
)

func TestBBHumanSpamVoteDoesNotTrainTextOnlyRule(t *testing.T) {
	h := newHarness(t)
	h.mock.setMember(h.chat, adminU, "administrator")

	// R123 方案 A：AI 分类（ai.classification = 50 分）与转发（behavior.forward = 50 分）
	// 都属**弱证据**，不再发起投票；本用例改用**非弱证据**关键词（keyword.ac 0.80）触发
	// 投票，学习语义（人工垃圾票不得变成文本规则）保持不变。
	samples := []struct {
		uid  int64
		text string
	}{
		{9611, "晨星白塔数据云桥方案Alpha"},
		{9612, "落日青石计划云桥方案Beta"},
		{9613, "海风远航项目云桥方案Gamma"},
	}
	for _, sample := range samples {
		h.resetCalls()
		moderation.SeedFirstSeenForTest(sample.uid, time.Now().Add(-30*24*time.Hour)) // 老用户：避免新账号信号叠加
		msg := baseMsg(h.chat, sample.uid, "待审核用户")
		msg.Text = voteTriggerText + " " + sample.text
		h.dispatch(updateWithMessage(msg))
		if h.waitFor("人工裁决处置", 3*time.Second, func() bool { return h.voteMsgID() > 0 || h.mock.called("banChatMember") }) {
			if h.voteMsgID() > 0 {
				h.clickVote(adminU, "vote_spam", h.voteMsgID(), h.chat)
			}
			if !h.waitFor("垃圾处置完成", 3*time.Second, func() bool { return h.mock.called("banChatMember") }) {
				t.Fatalf("样本 %q 的垃圾处置未完成", sample.text)
			}
		} else {
			t.Fatalf("样本 %q 未进入学习或处置链路", sample.text)
		}
	}

	h.resetCalls()
	moderation.SeedFirstSeenForTest(9614, time.Now().Add(-30*24*time.Hour))
	msg := baseMsg(h.chat, 9614, "新变体用户")
	msg.Text = voteTriggerText + " 雪岭长河运营云桥方案Delta"
	h.dispatch(updateWithMessage(msg))
	if !h.waitFor("新变体独立复核", 3*time.Second, func() bool { return h.voteMsgID() > 0 }) {
		t.Fatal("历史投票不得作为文本规则封禁新变体；新消息应重新进入情景审核")
	}
	if h.calledInChat("banChatMember", h.chat) {
		t.Fatal("仅凭其他消息的人工投票不得封禁新发送者")
	}
}
