package moderation

import (
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// ═══ 转发消息回复者监测测试（08-08 用户规则） ═══

func TestIsReplyToForward(t *testing.T) {
	// 被回复的消息是转发（垃圾号回帖转发广告顶帖）
	fwdQuoted := &tgbotapi.Message{
		ForwardOrigin: &tgbotapi.MessageOrigin{Type: "channel", Date: 1700000000},
	}
	replyToFwd := &tgbotapi.Message{ReplyToMessage: fwdQuoted}
	if !isReplyToForward(replyToFwd) {
		t.Error("回复转发消息应判为转发相关回复")
	}

	// 回复内容本身是转发（垃圾号把广告转发进回复位置）
	normalQuoted := &tgbotapi.Message{Text: "正常消息"}
	replyAsFwd := &tgbotapi.Message{
		Text:           "转发内容",
		ForwardFrom:    &tgbotapi.User{ID: 123, FirstName: "x"},
		ReplyToMessage: normalQuoted,
	}
	if !isReplyToForward(replyAsFwd) {
		t.Error("以转发作为回复内容应判为转发相关回复")
	}

	// 非回复 / 回复普通消息 → 不触发
	if isReplyToForward(nil) {
		t.Error("nil 消息不应判为转发相关回复")
	}
	plain := &tgbotapi.Message{Text: "普通消息"}
	if isReplyToForward(plain) {
		t.Error("非回复消息不应判为转发相关回复")
	}
	replyToNormal := &tgbotapi.Message{Text: "回帖", ReplyToMessage: normalQuoted}
	if isReplyToForward(replyToNormal) {
		t.Error("回复普通消息不应判为转发相关回复")
	}
}

func TestReplyToForwardViolationBanDecision(t *testing.T) {
	// 违规线复用 R30 试探词实锤线（昵称≥60 / 简介≥75）——审计决策直接复用 probeViolation
	cases := []struct {
		nickName string
		bio      string
		wantBan  bool
	}{
		{"小明", "", false},    // 正常昵称 + 无简介
		{"女大同城约课", "", true}, // 招嫖昵称（女大+同城+约）
		{"正常用户", "私聊大号：@xxx 我的课表 @xxx 双向机器人点：@xxx", true}, // R27 卖淫签名
		{"阿强", "喜欢旅行摄影", false},                           // 正常简介
	}
	for _, c := range cases {
		uScore, _ := usernameScore(c.nickName)
		bScore, _ := bioScore(c.bio)
		if got := probeViolation(uScore, bScore); got != c.wantBan {
			t.Errorf("昵称[%s](U=%d) 简介[%s](B=%d) probeViolation=%v, want %v",
				c.nickName, uScore, c.bio, bScore, got, c.wantBan)
		}
	}
}
