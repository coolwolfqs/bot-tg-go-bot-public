package blackbox

import (
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestBBHumanSpamFeedbackGeneralizesToNewVariant(t *testing.T) {
	h := newHarness(t)
	h.mock.setAIVerdict("ad", 0.55)
	h.mock.setMember(h.chat, adminU, "administrator")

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
		msg := baseMsg(h.chat, sample.uid, "待审核用户")
		msg.ForwardOrigin = &tgbotapi.MessageOrigin{Type: "channel"}
		msg.ForwardFromChat = &tgbotapi.Chat{ID: -1000000 - sample.uid, Type: "channel", Title: "来源频道"}
		msg.Text = sample.text
		h.dispatch(updateWithMessage(msg))
		if h.waitFor("学习链路处置", 3*time.Second, func() bool { return h.voteMsgID() > 0 || h.mock.called("banChatMember") }) {
			if h.voteMsgID() > 0 {
				h.clickCallback(adminU, "vote_spam", h.voteMsgID(), h.chat)
			}
			if !h.waitFor("垃圾处置完成", 3*time.Second, func() bool { return h.mock.called("banChatMember") }) {
				t.Fatalf("样本 %q 的垃圾处置未完成", sample.text)
			}
		} else {
			t.Fatalf("样本 %q 未进入学习或处置链路", sample.text)
		}
	}

	h.resetCalls()
	msg := baseMsg(h.chat, 9614, "新变体用户")
	msg.ForwardOrigin = &tgbotapi.MessageOrigin{Type: "channel"}
	msg.ForwardFromChat = &tgbotapi.Chat{ID: -1000000 - 9614, Type: "channel", Title: "来源频道"}
	msg.Text = "雪岭长河运营云桥方案Delta"
	h.dispatch(updateWithMessage(msg))
	if !h.waitFor("新变体被学习模型拦截", 3*time.Second, func() bool {
		return h.mock.called("restrictChatMember") && h.mock.called("banChatMember")
	}) {
		t.Fatal("三条人工垃圾样本形成的共享结构，未能举一反三拦截新变体")
	}
	for _, call := range h.mock.callsOf("sendMessage") {
		if contains(call.Params["text"], "内容审核投票") {
			t.Fatal("已具备重复人工证据的新变体不应再次进入投票")
		}
	}
}
