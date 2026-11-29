package moderation

import (
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// ═══ R95（10-07 实锤）资源/能量买卖中介家族 + 外部引用合并 ═══
//
// 用户 22:23 转发：@d8fkf(5803865472) 回复频道 @sohu02「搜狐能量资源收购、批发」的帖子，
// 正文仅「渠道已开，能量资源快速对接！」。10-06 10:09/11:09 北京/上海、10-07 06:30 中国 China
// 同一家族文案全部 [本地放行] 明确正常（journalctl 实锤）。
// 两层根因：
//  1. 外部引用（external_reply）不填 ReplyToMessage，只在 msg.Quote 给片段——广告主体
//     （@SoHuPiFa / 资源经理 / 批发 / 收购）全在 quote 里，只读正文时三层全盲；
//  2. 短正文本身无关键词、无链接、repeat≤1 → localClearlyNormal 静默放行。

func TestCampaignRiskBrokerFamily(t *testing.T) {
	spam := []string{
		"渠道已开，能量资源快速对接！",
		"渠道已开能量资源快速对接！",
		"有能量资源别浪费直接变现！",
		"这个能量收购挺方便啊大家可以关注下",
		"SoHu能量资源批发｜高价收购",
		"资源对接长期合作",
		"资源经理在线接单",
		"货源供应走量稳定",
	}
	for _, s := range spam {
		if !campaignRiskText(s) {
			t.Errorf("资源/能量买卖家族文案应阻止本地放行: %q", s)
		}
	}
	normal := []string{
		"周末去哪里玩比较好",
		"今天天气不错，出来走走",
		"我这边有些学习资源可以分享给大家",
		"渠道对接一下看看能不能合作",
		"大家最近都在忙什么项目",
	}
	for _, s := range normal {
		if campaignRiskText(s) {
			t.Errorf("正常讨论不应命中资源中介结构: %q", s)
		}
	}
}

func TestMergeQuotedTextExternalReply(t *testing.T) {
	quote := &tgbotapi.TextQuote{Text: "🔥 SoHu能量资源批发｜高价收购 资源经理：@SoHuZiYuan"}

	// 外部引用（ReplyToMessage == nil）：被引用片段并入判定
	got := mergeQuotedText("渠道已开，能量资源快速对接！", nil, quote)
	if got != quote.Text+"\n[引用] 渠道已开，能量资源快速对接！" {
		t.Fatalf("外部引用应合并 quote 文本，got=%q", got)
	}
	if !campaignRiskText(got) {
		t.Fatal("合并后的文本应命中资源中介结构（广告主体在 quote 里）")
	}

	// 内部引用（ReplyToMessage != nil）已由 mergeReplyText 处理，不得重复合并
	reply := &tgbotapi.Message{Text: "被回复内容"}
	if got := mergeQuotedText("评论", reply, quote); got != "评论" {
		t.Fatalf("内部引用不应在 mergeQuotedText 重复合并，got=%q", got)
	}

	// 空 quote / nil quote 保持不变
	if got := mergeQuotedText("正文", nil, nil); got != "正文" {
		t.Fatalf("nil quote 应原样返回，got=%q", got)
	}
	if got := mergeQuotedText("正文", nil, &tgbotapi.TextQuote{Text: "  "}); got != "正文" {
		t.Fatalf("空白 quote 应原样返回，got=%q", got)
	}
}

// localClearlyNormal 必须拒绝合并后的资源中介文案（防止再次静默放行）。
func TestLocalClearlyNormalRejectsBrokerQuote(t *testing.T) {
	msg := &tgbotapi.Message{
		Chat: &tgbotapi.Chat{ID: -1001223210400, Type: "supergroup", Title: "中国 China"},
		From: &tgbotapi.User{ID: 5803865472, FirstName: "🔥炎龙之息✧", LastName: "☯", UserName: "d8fkf"},
	}
	quote := &tgbotapi.TextQuote{Text: "🔥 SoHu能量资源批发｜高价收购 资源经理：@SoHuZiYuan"}
	text := mergeQuotedText("渠道已开，能量资源快速对接！", msg.ReplyToMessage, quote)
	campaignRisk := campaignRiskText(text)
	if !campaignRisk {
		t.Fatal("合并后文本应命中 campaignRisk")
	}
	if localClearlyNormal(msg, text, nil, 0, 0, false, 1, false, false, campaignRisk, false, false) {
		t.Fatal("资源中介文案不得本地放行")
	}
}
