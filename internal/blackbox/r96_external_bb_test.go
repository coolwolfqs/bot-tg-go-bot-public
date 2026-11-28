package blackbox

import (
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// ═══ R96（10-07 用户强调「他转发的是广告、评论词正常」）端到端 ═══
//
// 用户规则：引用/转发频道广告时，广告本体在被引用内容里，评论往往正常。
// 必须阻止本地放行并进入处置链，而不是因为评论干净就静默放行。

func TestBBExternalChannelQuoteAdBan(t *testing.T) {
	h := newHarness(t)
	h.mock.setAIVerdict("ad", 0.95)

	msg := baseMsg(h.chat, 95003, "中介号")
	msg.Text = "这个看着不错" // 评论本身完全正常
	msg.ExternalReply = &tgbotapi.MessageExternalReply{
		Origin: tgbotapi.MessageOrigin{Type: "channel", Chat: &tgbotapi.Chat{ID: -100777, Type: "channel", Title: "广告频道"}},
	}
	msg.Quote = &tgbotapi.TextQuote{Text: "全套服务加我微信 t.me/xxx"}
	h.dispatch(updateWithMessage(msg))

	if !h.waitFor("外部引用频道广告处置", 3*time.Second, func() bool {
		return h.mock.called("deleteMessage") && h.mock.called("restrictChatMember")
	}) {
		t.Fatal("引用频道广告 + 正常评论应被删除并处置（R96）")
	}
}

// 负例：内部引用的正常讨论 → 本地放行，不误伤。
func TestBBInternalReplyCleanPass(t *testing.T) {
	h := newHarness(t)
	msg := baseMsg(h.chat, 95004, "路人")
	msg.Text = "我也这么觉得"
	msg.ReplyToMessage = &tgbotapi.Message{
		MessageID: 1, Chat: &tgbotapi.Chat{ID: h.chat},
		From: &tgbotapi.User{ID: 111, FirstName: "群友"}, Text: "今天天气不错",
	}
	h.dispatch(updateWithMessage(msg))
	h.settle(t)
	if h.calledInChat("deleteMessage", h.chat) || h.calledInChat("restrictChatMember", h.chat) || h.calledInChat("banChatMember", h.chat) {
		t.Fatal("内部引用的正常讨论不应被删除/处置")
	}
}
