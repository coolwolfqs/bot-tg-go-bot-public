package blackbox

import (
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/admin"
)

func TestBBWelcomeWaitsForCaptchaPass(t *testing.T) {
	h := newHarness(t)
	userID := int64(881001)

	h.dispatch(tgbotapi.Update{ChatMember: &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: h.chat, Type: "supergroup"},
		OldChatMember: tgbotapi.ChatMember{Status: "left", User: &tgbotapi.User{ID: userID}},
		NewChatMember: tgbotapi.ChatMember{Status: "member", User: &tgbotapi.User{ID: userID, FirstName: "待验证用户"}},
	}})

	if !h.waitFor("验证码卡片", 2*time.Second, func() bool {
		return len(h.mock.callsOf("sendMessage")) == 1
	}) {
		t.Fatalf("入群后应只发送验证码，sendMessage=%v", h.mock.callsOf("sendMessage"))
	}
	captcha := h.mock.callsOf("sendMessage")[0]
	if !strings.Contains(captcha.Params["text"], "验证后才能发言") {
		t.Fatalf("首条消息应为验证码，不是欢迎内容: %q", captcha.Params["text"])
	}
	if h.anySendContains("📜 请遵守群规") {
		t.Fatal("验证码通过前不应发送欢迎内容")
	}
	if len(captcha.Buttons) < 3 {
		t.Fatalf("验证码按钮不足: %v", captcha.Buttons)
	}

	// 中间按钮就是随机算式的正确答案。
	h.clickCallback(userID, "captcha_"+captcha.Buttons[2], captcha.RespMsgID, h.chat)
	if !h.waitFor("验证后欢迎", 2*time.Second, func() bool {
		return h.anySendContains("📜 请遵守群规")
	}) {
		t.Fatalf("验证通过后应发送欢迎内容，sendMessage=%v", h.mock.callsOf("sendMessage"))
	}
}

func TestBBWelcomeRemainsImmediateWhenCaptchaDisabled(t *testing.T) {
	h := newHarness(t)
	admin.SetCaptcha(h.chat, false)
	userID := int64(881002)

	h.dispatch(tgbotapi.Update{ChatMember: &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: h.chat, Type: "supergroup"},
		OldChatMember: tgbotapi.ChatMember{Status: "left", User: &tgbotapi.User{ID: userID}},
		NewChatMember: tgbotapi.ChatMember{Status: "member", User: &tgbotapi.User{ID: userID, FirstName: "免验证用户"}},
	}})

	if !h.waitFor("立即欢迎", 2*time.Second, func() bool {
		return h.anySendContains("📜 请遵守群规")
	}) {
		t.Fatalf("关闭验证码后应立即发送欢迎内容，sendMessage=%v", h.mock.callsOf("sendMessage"))
	}
}
