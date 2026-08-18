package admin

import (
	"fmt"
	"log"
	"math/rand"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/tgapi"
)

// ── 验证码状态（内存） ─────────────────────────────────────

type captchaState struct {
	UserID    int64
	ChatID    int64
	UserName  string
	Answer    int
	MessageID int
	ExpiresAt time.Time
}

var (
	captchaMu     sync.Mutex
	captchaStates = make(map[string]*captchaState) // "chatID:userID" -> state
)

func captchaKey(chatID, userID int64) string {
	return fmt.Sprintf("%d:%d", chatID, userID)
}

// startCaptcha 开始验证流程
func startCaptcha(bot *tgbotapi.BotAPI, chatID, userID int64, userName string) {
	a := rand.Intn(10) + 1
	b := rand.Intn(10) + 1
	answer := a + b

	// 禁言用户直到验证通过
	if err := tgapi.RestrictUser(bot, chatID, userID, tgapi.MutePermissions()); err != nil {
		log.Printf("[验证码] 禁言用户失败: %v", err)
		return
	}

	kb := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("%d", answer-2), fmt.Sprintf("captcha_%d", answer-2)),
			tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("%d", answer-1), fmt.Sprintf("captcha_%d", answer-1)),
			tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("%d", answer), fmt.Sprintf("captcha_%d", answer)),
			tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("%d", answer+1), fmt.Sprintf("captcha_%d", answer+1)),
			tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("%d", answer+2), fmt.Sprintf("captcha_%d", answer+2)),
		),
	)

	txt := fmt.Sprintf("👋 欢迎 %s！\n请点击等于 %d + %d 的按钮完成验证，验证后才能发言。", userName, a, b)
	msg := tgbotapi.NewMessage(chatID, txt)
	msg.ReplyMarkup = kb

	sent, err := bot.Send(msg)
	if err != nil {
		log.Printf("[验证码] 发送验证消息失败: %s", tgapi.SanitizeError(err))
		return
	}
	// 验证卡片即使进程重启也必须可清理，避免群里残留过期按钮。
	tgapi.TrackBotMessage(bot, sent.Chat.ID, sent.MessageID, 3*time.Minute, tgapi.DeleteReasonSystem)

	captchaMu.Lock()
	captchaStates[captchaKey(chatID, userID)] = &captchaState{
		UserID: userID, ChatID: chatID, UserName: userName, Answer: answer,
		MessageID: sent.MessageID, ExpiresAt: time.Now().Add(3 * time.Minute),
	}
	captchaMu.Unlock()

	// 3 分钟后超时
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[验证码] goroutine panic 已恢复: %v", r)
			}
		}()
		time.Sleep(3 * time.Minute)
		captchaMu.Lock()
		s, ok := captchaStates[captchaKey(chatID, userID)]
		if ok && s.Answer == answer {
			delete(captchaStates, captchaKey(chatID, userID))
			captchaMu.Unlock()
			// 超时未验证，踢出
			tgapi.BanUser(bot, chatID, userID)
			tgapi.UnbanUser(bot, chatID, userID)
			sendThenDel(bot, chatID, fmt.Sprintf("⏰ %s 验证超时，已被移出群组。", userName))
		} else {
			captchaMu.Unlock()
		}
	}()
}

// HandleCaptchaCallback 处理验证码回调
func HandleCaptchaCallback(bot *tgbotapi.BotAPI, cq *tgbotapi.CallbackQuery) bool {
	data := cq.Data
	if len(data) < 9 || data[:8] != "captcha_" {
		return false
	}

	userID := cq.From.ID
	chatID := cq.Message.Chat.ID

	var answer int
	fmt.Sscanf(data[8:], "%d", &answer)

	captchaMu.Lock()
	state, ok := captchaStates[captchaKey(chatID, userID)]
	if !ok || state.ChatID != chatID {
		captchaMu.Unlock()
		tgapi.SafeAnswerCallback(bot, cq.ID, "验证已过期")
		return true
	}

	if state.Answer == answer {
		// 验证通过
		delete(captchaStates, captchaKey(chatID, userID))
		captchaMu.Unlock()

		if err := tgapi.RestrictUser(bot, chatID, userID, tgapi.UnmutePermissions()); err != nil {
			log.Printf("[验证码] 解除禁言失败: %v", err)
		}

		tgapi.EnqueueDelete(bot, chatID, cq.Message.MessageID, tgapi.DeleteReasonSystem)

		tgapi.SafeAnswerCallback(bot, cq.ID, "✅ 验证通过，可以发言了！")
		// 验证开启时，欢迎内容必须在答题通过后才发送，避免未验证成员
		// 先看到群规/群组导航并造成入群噪声。
		sendWelcome(bot, chatID, userID, state.UserName)

		log.Printf("[验证码] %d 通过验证 in %d", userID, chatID)
	} else {
		captchaMu.Unlock()
		tgapi.SafeAnswerCallback(bot, cq.ID, "❌ 答案错误，请重试")
	}

	return true
}

// ── /captcha ──────────────────────────────────────────────

func cmdCaptcha(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID int64) bool {
	if len(parts) < 2 {
		cfg := GetCaptcha(chatID)
		status := "🟢 已开启"
		if !cfg.Enabled {
			status = "🔴 已关闭"
		}
		sendThenDel(bot, chatID, fmt.Sprintf("📊 **入群验证**\n\n状态: %s\n\n/captcha on - 开启\n/captcha off - 关闭", status))
		return true
	}

	switch parts[1] {
	case "on":
		SetCaptcha(chatID, true)
		sendThenDel(bot, chatID, "✅ 入群验证已开启，新人需完成算术题才能发言")
	case "off":
		SetCaptcha(chatID, false)
		sendThenDel(bot, chatID, "🛑 入群验证已关闭")
	default:
		sendThenDel(bot, chatID, "用法：/captcha on 或 /captcha off")
	}
	return true
}
