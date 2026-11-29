package moderation

import (
	"encoding/json"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// ═══ R96（10-07 用户强调「他转发的是广告、评论词正常」）外部引用频道广告 ═══
//
// 广告本体在被引用内容里，评论往往正常。判定必须看「引用的是频道广告」，
// 不能因为评论干净就本地放行。

// JSON 解析：生产 payload 必须能解析出 external_reply.origin（否则线上永远 false）。
func TestExternalReplyJSONParse(t *testing.T) {
	raw := `{"message_id":13457,"text":"渠道已开，能量资源快速对接！",` +
		`"external_reply":{"origin":{"type":"channel","chat":{"id":-1003365866140,"title":"搜狐能量资源收购、批发","username":"sohu02","type":"channel"},"message_id":7,"date":1790046490},` +
		`"chat":{"id":-1003365866140,"type":"channel"},"message_id":7},` +
		`"quote":{"text":"🔥 SoHu能量资源批发｜高价收购","position":0}}`
	var m tgbotapi.Message
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	if !isExternalReplyFromChannel(&m) {
		t.Fatal("external_reply JSON 未解析为引用频道")
	}
	if m.Quote == nil || m.Quote.Text == "" {
		t.Fatal("quote JSON 未解析")
	}
}

func TestIsExternalReplyFromChannel(t *testing.T) {
	// 外部引用 + 频道来源 → true
	channelQuote := &tgbotapi.Message{
		Quote:         &tgbotapi.TextQuote{Text: "🔥 SoHu能量资源批发｜高价收购"},
		ExternalReply: &tgbotapi.MessageExternalReply{Origin: tgbotapi.MessageOrigin{Type: "channel"}},
	}
	if !isExternalReplyFromChannel(channelQuote) {
		t.Fatal("external_reply origin=channel 应识别为引用频道")
	}
	// 兼容路径：无 external_reply，Quote 有值且无 ReplyToMessage
	compat := &tgbotapi.Message{Quote: &tgbotapi.TextQuote{Text: "广告"}}
	if !isExternalReplyFromChannel(compat) {
		t.Fatal("Quote 有值且 ReplyToMessage 为空应识别为外部引用（兼容）")
	}
	// 内部引用（ReplyToMessage != nil）→ false，不误伤正常讨论
	internal := &tgbotapi.Message{
		Quote:          &tgbotapi.TextQuote{Text: "今天天气不错"},
		ReplyToMessage: &tgbotapi.Message{MessageID: 1},
	}
	if isExternalReplyFromChannel(internal) {
		t.Fatal("内部引用不得识别为外部引用")
	}
	// 外部引用但来源是普通会话（非频道）→ false
	chatQuote := &tgbotapi.Message{
		ExternalReply: &tgbotapi.MessageExternalReply{Origin: tgbotapi.MessageOrigin{Type: "chat"}},
	}
	if isExternalReplyFromChannel(chatQuote) {
		t.Fatal("external_reply origin=chat 不应识别为频道引用")
	}
	if isExternalReplyFromChannel(nil) {
		t.Fatal("nil 消息应为 false")
	}
}

// 外部引用频道广告 + 正常评论：即使评论本身无任何本地信号，也不得本地放行。
func TestLocalClearlyNormalRejectsExternalChannelQuote(t *testing.T) {
	msg := &tgbotapi.Message{
		Chat:  &tgbotapi.Chat{ID: -1001223210400, Type: "supergroup", Title: "中国 China"},
		From:  &tgbotapi.User{ID: 95001, FirstName: "路人"},
		Quote: &tgbotapi.TextQuote{Text: "全套服务加我微信 t.me/xxx"},
		ExternalReply: &tgbotapi.MessageExternalReply{
			Origin: tgbotapi.MessageOrigin{Type: "channel", Chat: &tgbotapi.Chat{ID: -100777, Type: "channel", Title: "广告频道"}},
		},
	}
	text := mergeQuotedText("这个看着不错", msg.ReplyToMessage, msg.Quote)
	// 评论本身干净、无本地信号，但引用频道 → 必须阻止本地放行
	if localClearlyNormal(msg, text, nil, 0, 0, false, 1, false, false, false, false, false) {
		t.Fatal("引用频道内容的正常评论不得本地放行（R96）")
	}
	// 对照组：同样的评论，内部引用 → 允许本地放行（防误伤）
	internal := &tgbotapi.Message{
		Chat:           msg.Chat,
		From:           msg.From,
		ReplyToMessage: &tgbotapi.Message{MessageID: 1, Chat: msg.Chat, Text: "今天天气不错"},
	}
	if !localClearlyNormal(internal, "这个看着不错", nil, 0, 0, false, 1, false, false, false, false, false) {
		t.Fatal("内部引用的干净评论应本地放行（防误伤）")
	}
}
