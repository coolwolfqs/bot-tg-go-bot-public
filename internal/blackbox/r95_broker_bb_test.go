package blackbox

import (
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// ═══ R95（10-07 实锤）外部引用频道广告 + 资源/能量中介家族 ═══
//
// 漏判实锤：@d8fkf 回复频道 @sohu02「搜狐能量资源收购、批发」的帖子，正文仅
// 「渠道已开，能量资源快速对接！」，广告主体全在 msg.Quote 里（external_reply 不填
// ReplyToMessage）。10-06/10-07 多群 [本地放行] 明确正常，用户转发投诉。
// 本测试锁死：quote 合并 + 结构规则后必须进入处置链（先删+AI→封禁）。

func TestBBExternalReplyQuoteBrokerBan(t *testing.T) {
	h := newHarness(t)
	h.mock.setAIVerdict("ad", 0.95)

	msg := baseMsg(h.chat, 95001, "中介号")
	msg.Text = "渠道已开，能量资源快速对接！"
	msg.Quote = &tgbotapi.TextQuote{
		Text: "🔥 SoHu能量资源批发｜高价收购 资源经理：@SoHuZiYuan",
	}
	h.dispatch(updateWithMessage(msg))

	if !h.waitFor("外部引用资源广告封禁", 3*time.Second, func() bool {
		return h.mock.called("deleteMessage") && h.mock.called("restrictChatMember")
	}) {
		t.Fatal("外部引用频道资源广告应被删除并处置（R95：quote 合并 + campaignRisk）")
	}
}

// R95 负例：正常短句 + 干净账号、无 quote → 本地放行，不误伤。
func TestBBPlainShortNormalNoQuotePass(t *testing.T) {
	h := newHarness(t)
	h.sendGroup(h.chat, 95002, "路人", "刚吃完饭出来走走")
	h.settle(t)
	if h.calledInChat("deleteMessage", h.chat) || h.calledInChat("restrictChatMember", h.chat) || h.calledInChat("banChatMember", h.chat) {
		t.Fatal("正常短句不应被删除/处置")
	}
}
