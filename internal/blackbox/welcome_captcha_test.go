package blackbox

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/admin"
	"tg-go-bot/internal/admission"
	"tg-go-bot/internal/tgapi"
)

func hasCaptchaPermissionCall(calls []tgCall, chatID, userID int64, canSend bool) bool {
	for _, call := range calls {
		if call.Params["chat_id"] != strconv.FormatInt(chatID, 10) || call.Params["user_id"] != strconv.FormatInt(userID, 10) {
			continue
		}
		var permissions map[string]bool
		if json.Unmarshal([]byte(call.Params["permissions"]), &permissions) == nil && permissions["can_send_messages"] == canSend {
			return true
		}
	}
	return false
}

// captchaExpr 解析验证码文案中的算式（"请点击等于 3 + 4 的按钮…"）。
var captchaExpr = regexp.MustCompile(`等于\s*(\d+)\s*\+\s*(\d+)`)

// captchaAnswerFromCard 从卡片文案解析算式并返回正确答案的按钮文案。
// R113 B6 起按钮顺序被打乱，不能再假设中间按钮就是答案。
func captchaAnswerFromCard(t *testing.T, call tgCall) string {
	t.Helper()
	m := captchaExpr.FindStringSubmatch(call.Params["text"])
	if len(m) != 3 {
		t.Fatalf("无法解析验证码算式: %q", call.Params["text"])
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	want := strconv.Itoa(a + b)
	for _, label := range call.Buttons {
		if label == want {
			return want
		}
	}
	t.Fatalf("验证码按钮应包含正确答案 %s: %v", want, call.Buttons)
	return ""
}

// captchaWrongButton 返回一个必然错误的候选按钮文案。
func captchaWrongButton(t *testing.T, call tgCall) string {
	t.Helper()
	correct := captchaAnswerFromCard(t, call)
	for _, label := range call.Buttons {
		if label != correct {
			return label
		}
	}
	t.Fatalf("验证码没有错误候选按钮: %v", call.Buttons)
	return ""
}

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

	// R113 B6：按钮顺序已打乱，必须按卡片文案计算正确答案。
	h.clickCallback(userID, "captcha_"+captchaAnswerFromCard(t, captcha), captcha.RespMsgID, h.chat)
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

func TestBBCaptchaSynchronizesMuteAndAdmissionAcrossGroups(t *testing.T) {
	h := newHarness(t)
	userID := int64(881003)
	// The user is already present in the other managed groups.  The mock
	// defaults to member, but make the cross-group membership explicit so the
	// test remains meaningful if the fixture default changes.
	h.mock.setMember(groupA, userID, "member")
	h.mock.setMember(groupB, userID, "member")
	h.mock.setMember(groupC, userID, "member")

	h.dispatch(tgbotapi.Update{ChatMember: &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: h.chat, Type: "supergroup"},
		OldChatMember: tgbotapi.ChatMember{Status: "left", User: &tgbotapi.User{ID: userID}},
		NewChatMember: tgbotapi.ChatMember{Status: "member", User: &tgbotapi.User{ID: userID, FirstName: "跨群审核用户"}},
	}})

	if !h.waitFor("其他群同步禁言", 3*time.Second, func() bool {
		calls := h.mock.callsOf("restrictChatMember")
		return hasCaptchaPermissionCall(calls, groupB, userID, false) && hasCaptchaPermissionCall(calls, groupC, userID, false)
	}) {
		t.Fatalf("审核期间 B/C 群都应同步禁言，restrict=%v", h.mock.callsOf("restrictChatMember"))
	}
	if admission.IsPending(userID) == false {
		t.Fatal("验证码卡片发送后用户应处于全局待审核状态")
	}

	// A message delivered before the mute request is observed must still be
	// consumed by the admission gate and must not enter the ban pipeline.
	h.sendGroup(groupB, userID, "跨群审核用户", "可疑试探词")
	if !h.waitFor("待审核消息删除", 2*time.Second, func() bool {
		for _, call := range h.mock.callsOf("deleteMessage") {
			if call.Params["chat_id"] == "-1001002" {
				return true
			}
		}
		return false
	}) {
		t.Fatalf("待审核用户消息应被删除，delete=%v", h.mock.callsOf("deleteMessage"))
	}

	var captcha tgCall
	if !h.waitFor("验证码卡片", 2*time.Second, func() bool {
		for _, call := range h.mock.callsOf("sendMessage") {
			if strings.Contains(call.Params["text"], "验证后才能发言") {
				captcha = call
				return true
			}
		}
		return false
	}) {
		t.Fatalf("应发送验证码卡片，sendMessage=%v", h.mock.callsOf("sendMessage"))
	}
	if len(captcha.Buttons) < 3 {
		t.Fatalf("验证码按钮不足: %v", captcha.Buttons)
	}
	h.clickCallback(userID, "captcha_"+captchaAnswerFromCard(t, captcha), captcha.RespMsgID, h.chat)

	if !h.waitFor("跨群自动通过", 3*time.Second, func() bool {
		calls := h.mock.callsOf("restrictChatMember")
		return hasCaptchaPermissionCall(calls, h.chat, userID, true) &&
			hasCaptchaPermissionCall(calls, groupA, userID, true) &&
			hasCaptchaPermissionCall(calls, groupB, userID, true) &&
			hasCaptchaPermissionCall(calls, groupC, userID, true) && !admission.IsPending(userID)
	}) {
		t.Fatalf("任一群验证通过后应解除所有关联群禁言，unrestrict=%v pending=%v", h.mock.callsOf("unrestrictChatMember"), admission.IsPending(userID))
	}
	for _, call := range h.mock.callsOf("banChatMember") {
		if call.Params["user_id"] == "881003" {
			t.Fatalf("审核期间不应调用 banChatMember: %+v", call)
		}
	}

	// Within the bounded trust window a later join is auto-admitted and must
	// not create a second captcha card.
	captchaCount := 0
	welcomeCount := 0
	for _, call := range h.mock.callsOf("sendMessage") {
		if strings.Contains(call.Params["text"], "验证后才能发言") {
			captchaCount++
		}
		if strings.Contains(call.Params["text"], "📜 请遵守群规") {
			welcomeCount++
		}
	}
	h.dispatch(tgbotapi.Update{ChatMember: &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: groupC, Type: "supergroup"},
		OldChatMember: tgbotapi.ChatMember{Status: "left", User: &tgbotapi.User{ID: userID}},
		NewChatMember: tgbotapi.ChatMember{Status: "member", User: &tgbotapi.User{ID: userID, FirstName: "跨群审核用户"}},
	}})
	if !h.waitFor("已验证用户自动欢迎", 2*time.Second, func() bool {
		count := 0
		welcomes := 0
		for _, call := range h.mock.callsOf("sendMessage") {
			if strings.Contains(call.Params["text"], "验证后才能发言") {
				count++
			}
			if strings.Contains(call.Params["text"], "📜 请遵守群规") {
				welcomes++
			}
		}
		return welcomes > welcomeCount && count == captchaCount
	}) {
		t.Fatalf("已验证用户再次入群不应重新出验证码，sendMessage=%v", h.mock.callsOf("sendMessage"))
	}
	if !h.waitFor("动作队列落盘完成", 2*time.Second, func() bool {
		metrics := tgapi.ActionQueueMetricsSnapshot()
		return metrics.Pending == 0 && metrics.InFlight == 0
	}) {
		t.Fatalf("验证同步后的动作队列未排空: %+v", tgapi.ActionQueueMetricsSnapshot())
	}
}

// R113 B6：验证码答错次数用尽后必须结束挑战（而不是无限重试），
// 且此后即使点对答案也不得通过；用户保留在群内但保持禁言。
func TestBBCaptchaRepeatedWrongAnswersEndChallenge(t *testing.T) {
	h := newHarness(t)
	userID := int64(881005)

	h.dispatch(tgbotapi.Update{ChatMember: &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: h.chat, Type: "supergroup"},
		OldChatMember: tgbotapi.ChatMember{Status: "left", User: &tgbotapi.User{ID: userID}},
		NewChatMember: tgbotapi.ChatMember{Status: "member", User: &tgbotapi.User{ID: userID, FirstName: "答错用户"}},
	}})

	var captcha tgCall
	if !h.waitFor("验证码卡片", 2*time.Second, func() bool {
		for _, call := range h.mock.callsOf("sendMessage") {
			if strings.Contains(call.Params["text"], "验证后才能发言") {
				captcha = call
				return true
			}
		}
		return false
	}) {
		t.Fatalf("应发送验证码卡片，sendMessage=%v", h.mock.callsOf("sendMessage"))
	}

	wrong := captchaWrongButton(t, captcha)
	for i := 0; i < admin.CaptchaMaxAttempts; i++ {
		h.clickCallback(userID, "captcha_"+wrong, captcha.RespMsgID, h.chat)
	}
	// 挑战已结束：点正确答案也不得通过。
	h.clickCallback(userID, "captcha_"+captchaAnswerFromCard(t, captcha), captcha.RespMsgID, h.chat)
	h.settle(t)

	if h.anySendContains("📜 请遵守群规") {
		t.Fatal("答错超限后即使点击正确答案也不得通过验证")
	}
	if !admission.IsPending(userID) {
		t.Fatal("验证失败后用户应保持待审核（禁言）状态，需私聊申诉")
	}
}

// R135：入群验证卡片必须私聊发送，欢迎消息验证通过后发在群里。
func TestBBCaptchaCardSentPrivately(t *testing.T) {
	h := newHarness(t)
	userID := int64(881007)
	h.dispatch(tgbotapi.Update{ChatMember: &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: h.chat, Type: "supergroup"},
		OldChatMember: tgbotapi.ChatMember{Status: "left", User: &tgbotapi.User{ID: userID}},
		NewChatMember: tgbotapi.ChatMember{Status: "member", User: &tgbotapi.User{ID: userID, FirstName: "私聊验证用户"}},
	}})

	var card tgCall
	if !h.waitFor("验证码卡片", 2*time.Second, func() bool {
		for _, call := range h.mock.callsOf("sendMessage") {
			if strings.Contains(call.Params["text"], "验证后才能发言") {
				card = call
				return true
			}
		}
		return false
	}) {
		t.Fatalf("应发送验证码卡片，sendMessage=%v", h.mock.callsOf("sendMessage"))
	}
	if card.Params["chat_id"] != fmt.Sprintf("%d", userID) {
		t.Fatalf("验证卡片应发到用户私聊（chat_id=%d），实际 chat_id=%q", userID, card.Params["chat_id"])
	}
	for _, call := range h.mock.callsOf("sendMessage") {
		if call.Params["chat_id"] == fmt.Sprintf("%d", h.chat) && strings.Contains(call.Params["text"], "验证后才能发言") {
			t.Fatal("验证题目不应再发到群里")
		}
	}

	// 私聊点正确答案 → 解除禁言 + 群内欢迎
	h.clickCallback(userID, "captcha_"+captchaAnswerFromCard(t, card), card.RespMsgID, userID)
	if !h.waitFor("验证通过", 3*time.Second, func() bool {
		return h.calledInChat("sendMessage", h.chat) && h.anySendContains("请遵守群规")
	}) {
		t.Fatal("私聊验证通过后应在群内发送欢迎消息")
	}
}
