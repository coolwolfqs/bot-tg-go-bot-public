package admin

import (
	"fmt"
	"log"
	"math/rand"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/admission"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

// ── 验证码状态（内存） ─────────────────────────────────────

type captchaState struct {
	UserID    int64
	ChatID    int64 // 目标群（验证通过后解除禁言的群）
	UserName  string
	Answer    int
	MessageID int
	ExpiresAt time.Time
	// R135：验证卡片改走私聊。CardChatID 记录卡片实际所在会话（私聊=用户 ID），
	// ViaDM 标记私聊卡片；A/B 保存题面，便于 /start 后补发同一道题。
	CardChatID int64
	ViaDM      bool
	A          int
	B          int
	// Attempts 已答错次数（R113 B6）。答错达 CaptchaMaxAttempts 即结束挑战，
	// 避免"5 选 1 无限重试"被脚本穷举通过。
	Attempts int
}

// CaptchaMaxAttempts 单次验证允许的答错次数上限。超过后挑战立即结束：
// 用户仍留在群内但保持禁言，需走私聊申诉恢复发言。
// R141：2 → 3（7 天内 captcha-wrong-answers 限制 96 次、其中多例申诉成功，
// 5 选 1 给 3 次机会可显著降低"点错两次被永久禁言"的误杀）。
const CaptchaMaxAttempts = 3

var (
	captchaMu     sync.Mutex
	captchaStates = make(map[string]*captchaState) // "chatID:userID" -> state
	// captchaTimeoutDuration 是验证窗口；测试会改小以走超时路径。
	// R141：8 → 20 分钟。7 天实测 5,526 次超时 / 5,243 次通过（约 50% 超时），
	// 其中多例申诉成功；延长窗口降低"没来得及点"的误杀，期间用户本就禁言、无垃圾暴露。
	captchaTimeoutDuration = 20 * time.Minute
	// R162：24h 私聊不可达负缓存——同一用户短时连续进多个群时跳过必然 403 的私聊尝试，
	// 直接发群内验证卡片；用户一旦私聊 /start 立即清除该标记。
	dmUnreachableMu    sync.Mutex
	dmUnreachableUntil = map[int64]time.Time{}
)

const dmUnreachableTTL = 24 * time.Hour

func isDMUnreachableCached(userID int64) bool {
	dmUnreachableMu.Lock()
	defer dmUnreachableMu.Unlock()
	until, ok := dmUnreachableUntil[userID]
	if !ok {
		return false
	}
	if time.Now().After(until) {
		delete(dmUnreachableUntil, userID)
		return false
	}
	return true
}

func markDMUnreachable(userID int64) {
	dmUnreachableMu.Lock()
	defer dmUnreachableMu.Unlock()
	now := time.Now()
	if len(dmUnreachableUntil) >= 4096 {
		for uid, until := range dmUnreachableUntil {
			if now.After(until) {
				delete(dmUnreachableUntil, uid)
			}
		}
		if len(dmUnreachableUntil) >= 4096 {
			dmUnreachableUntil = map[int64]time.Time{}
		}
	}
	dmUnreachableUntil[userID] = now.Add(dmUnreachableTTL)
}

// ClearDMUnreachable 在用户私聊 /start 后立即清除私聊不可达负缓存。
func ClearDMUnreachable(userID int64) {
	dmUnreachableMu.Lock()
	delete(dmUnreachableUntil, userID)
	dmUnreachableMu.Unlock()
}

func captchaKey(chatID, userID int64) string {
	return fmt.Sprintf("%d:%d", chatID, userID)
}

// captchaOptionButtons 生成 5 个候选按钮（含正确答案）并打乱顺序。此前按钮恒为
// answer-2 … answer+2，正确答案永远是中间那个，脚本点中间即可通过（R113 B6）。
func captchaOptionButtons(answer int) []tgbotapi.InlineKeyboardButton {
	options := []int{answer - 2, answer - 1, answer, answer + 1, answer + 2}
	rand.Shuffle(len(options), func(i, j int) { options[i], options[j] = options[j], options[i] })
	buttons := make([]tgbotapi.InlineKeyboardButton, 0, len(options))
	for _, opt := range options {
		buttons = append(buttons, tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("%d", opt), fmt.Sprintf("captcha_%d", opt)))
	}
	return buttons
}

// captchaQuestionText 生成验证题目文本（私聊/群内共用）。
func captchaQuestionText(userName string, a, b int) string {
	return fmt.Sprintf("👋 欢迎 %s！\n请点击等于 %d + %d 的按钮完成验证，验证后才能发言。", userName, a, b)
}

// sendCaptchaCard 把验证卡片发送到 cardChatID（私聊=用户 ID 或群），并登记清理。
func sendCaptchaCard(bot *tgbotapi.BotAPI, cardChatID, groupChatID, userID int64, userName string, a, b, answer int) (*tgbotapi.Message, error) {
	kb := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(captchaOptionButtons(answer)...),
	)
	msg := tgbotapi.NewMessage(cardChatID, captchaQuestionText(userName, a, b))
	msg.ReplyMarkup = kb
	sent, err := tgapi.Send(bot, msg)
	if err != nil {
		return nil, err
	}
	// 卡片即使进程重启也必须可清理：按实际会话登记自动删除。
	tgapi.TrackBotMessage(bot, sent.Chat.ID, sent.MessageID, captchaTimeoutDuration, tgapi.DeleteReasonSystem)
	if groupChatID != 0 {
		admission.RecordChallengeCardIn(userID, groupChatID, sent.Chat.ID, sent.MessageID)
	}
	return &sent, nil
}

// startCaptcha 开始验证流程（R135：验证卡片优先私聊发送；无法私聊时群内给深链引导）。
func startCaptcha(bot *tgbotapi.BotAPI, chatID, userID int64, userName string) {
	// A successful captcha in any managed group admits the user to the other
	// groups for the bounded trust window.  Do this before generating another
	// challenge so a late join cannot briefly re-mute an already verified user.
	if admission.IsVerified(userID) {
		admission.TrackMember(userID, chatID)
		tgapi.EnqueueUnrestrict(bot, chatID, userID, "captcha-synced")
		sendWelcome(bot, chatID, userID, userName)
		log.Printf("[验证码] %d 已在其他群通过验证，自动通过 in %d", userID, chatID)
		return
	}

	a := rand.Intn(10) + 1
	b := rand.Intn(10) + 1
	answer := a + b
	expiresAt := time.Now().Add(captchaTimeoutDuration)
	if admission.BeginPendingWithQuestion(userID, chatID, expiresAt, a, b, answer, userName) {
		admission.TrackMember(userID, chatID)
		tgapi.EnqueueUnrestrict(bot, chatID, userID, "captcha-synced")
		sendWelcome(bot, chatID, userID, userName)
		log.Printf("[验证码] %d 已在其他群通过验证，自动通过 in %d", userID, chatID)
		return
	}

	// 禁言用户直到验证通过
	if err := tgapi.RestrictUser(bot, chatID, userID, tgapi.MutePermissions()); err != nil {
		log.Printf("[验证码] 禁言用户失败: %v", err)
		admission.QueuePendingMute(bot, userID, chatID, "captcha-pending")
	} else if admission.IsVerified(userID) {
		tgapi.EnqueueUnrestrict(bot, chatID, userID, "captcha-synced-race")
	}
	go syncCaptchaMuteAcrossGroups(bot, userID, chatID)

	// 1) 先尝试私聊发送（仅对未命中 24h 不可达负缓存的用户尝试，避免多群连进反复撞 403）。
	var sent *tgbotapi.Message
	var err error
	viaDM := false
	cardChatID := chatID
	if !isDMUnreachableCached(userID) {
		sent, err = sendCaptchaCard(bot, userID, chatID, userID, userName, a, b, answer)
		if err == nil {
			viaDM = true
			cardChatID = userID
		} else {
			errLower := strings.ToLower(err.Error())
			if strings.Contains(errLower, "forbidden") || strings.Contains(errLower, "can't initiate") || strings.Contains(errLower, "blocked") {
				markDMUnreachable(userID)
			}
			// 2) 私聊不可达（Telegram 不允许机器人主动私聊未 /start 的用户）：
			//    回退到群内验证卡片，保证验证流程始终可用。
			log.Printf("[验证码] 私聊不可达，改发群内验证卡片 user=%d chat=%d: %s", userID, chatID, tgapi.SanitizeError(err))
		}
	}
	if !viaDM {
		sent2, err2 := sendCaptchaCard(bot, chatID, chatID, userID, userName, a, b, answer)
		if err2 != nil {
			log.Printf("[验证码] 发送验证消息失败: %s", tgapi.SanitizeError(err2))
			admission.EndChallenge(userID, chatID)
			return
		}
		sent = sent2
		cardChatID = chatID
	}

	state := captchaState{
		UserID: userID, ChatID: chatID, UserName: userName, Answer: answer,
		ExpiresAt: expiresAt, CardChatID: cardChatID, ViaDM: viaDM, A: a, B: b,
	}
	if sent != nil {
		state.MessageID = sent.MessageID
	}

	// 其他群可能在发送过程中已完成共享挑战：不要留下过期卡片或本地状态。
	if admission.IsVerified(userID) {
		if sent != nil {
			tgapi.EnqueueDelete(bot, cardChatID, sent.MessageID, tgapi.DeleteReasonSystem)
		}
		admission.TrackMember(userID, chatID)
		tgapi.EnqueueUnrestrict(bot, chatID, userID, "captcha-synced")
		sendWelcome(bot, chatID, userID, userName)
		return
	}

	captchaMu.Lock()
	captchaStates[captchaKey(chatID, userID)] = &state
	captchaMu.Unlock()

	launchCaptchaTimeout(bot, state)
}

func launchCaptchaTimeout(bot *tgbotapi.BotAPI, expected captchaState) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[验证码] goroutine panic 已恢复: %v", r)
			}
		}()
		if delay := time.Until(expected.ExpiresAt); delay > 0 {
			time.Sleep(delay)
		}
		captchaMu.Lock()
		s, ok := captchaStates[captchaKey(expected.ChatID, expected.UserID)]
		if ok && s.Answer == expected.Answer {
			delete(captchaStates, captchaKey(expected.ChatID, expected.UserID))
			captchaMu.Unlock()
			admission.EndChallenge(expected.UserID, expected.ChatID)
			// R142：标记超时，允许用户私聊机器人自助解除禁言（不受申诉累计上限限制）。
			admission.MarkChallengeTimedOut(expected.UserID, expected.ChatID)
			// 超时未验证：保留在群内并确保仍处于禁言状态；不要踢出。
			// If another group completed the shared challenge, QueuePendingMute
			// returns false and the timeout path becomes a no-op.
			if admission.QueuePendingMute(bot, expected.UserID, expected.ChatID, "captcha-timeout") {
				notice := fmt.Sprintf(
					"⏰ %s 未在规定时间内完成验证，仍保留在群内但已被禁言。\n请私聊机器人发送 /start，点击「解除禁言」即可恢复发言。",
					expected.UserName,
				)
				// R135：私聊验证时，超时提示也走私聊，避免群里反复刷屏。
				if expected.ViaDM {
					tgapi.EnqueueText(bot, expected.UserID, notice, "", 0, tgapi.DeleteReasonSystem)
				} else {
					sendThenDel(bot, expected.ChatID, notice)
				}
			}
		} else {
			captchaMu.Unlock()
		}
	}()
}

// syncCaptchaMuteAcrossGroups probes current membership in the other managed
// groups and queues a mute only for groups where the user is actually present.
// Telegram getChatMember is deliberately bounded to four concurrent calls so a
// burst of joins cannot monopolize the shared Telegram transport.
func syncCaptchaMuteAcrossGroups(bot *tgbotapi.BotAPI, userID, sourceChatID int64) {
	if bot == nil || userID == 0 {
		return
	}
	groups := common.GetManagedGroupIDs()
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, chatID := range groups {
		if chatID == sourceChatID {
			continue
		}
		chatID := chatID
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			member, err := tgapi.GetChatMember(bot, tgbotapi.GetChatMemberConfig{
				ChatConfigWithUser: tgbotapi.ChatConfigWithUser{ChatID: chatID, UserID: userID},
			})
			if err != nil {
				log.Printf("[验证码] 查询关联群成员状态失败 chat=%d user=%d: %s", chatID, userID, tgapi.SanitizeError(err))
				return
			}
			switch getMemberStatus(member) {
			case "member", "restricted":
				if admission.QueuePendingMute(bot, userID, chatID, "captcha-pending-cross-group") {
					log.Printf("[验证码] %d 待审核期间同步禁言 in %d", userID, chatID)
				}
			}
		}()
	}
	wg.Wait()
}

// HandleCaptchaCallback 处理验证码回调（R135：支持私聊卡片与旧的群内卡片）。
func HandleCaptchaCallback(bot *tgbotapi.BotAPI, cq *tgbotapi.CallbackQuery) bool {
	if cq == nil || cq.From == nil || cq.Message == nil || cq.Message.Chat == nil {
		return false
	}
	data := cq.Data
	if len(data) < 9 || data[:8] != "captcha_" {
		return false
	}

	userID := cq.From.ID
	cardChatID := cq.Message.Chat.ID
	private := cardChatID == userID
	groupChatID := cardChatID
	if private {
		groupChatID = 0 // 私聊卡片需要从状态里解析目标群
	}

	var answer int
	fmt.Sscanf(data[8:], "%d", &answer)

	// 找到该用户在当前会话里的待验证状态（私聊按 CardChatID，群内按目标群）。
	captchaMu.Lock()
	var state *captchaState
	var key string
	for k, candidate := range captchaStates {
		if candidate == nil || candidate.UserID != userID {
			continue
		}
		if private {
			if !candidate.ViaDM && candidate.CardChatID != userID {
				continue
			}
		} else if candidate.ChatID != cardChatID {
			continue
		}
		if state == nil || candidate.Answer == answer {
			state, key = candidate, k
			if candidate.Answer == answer {
				break
			}
		}
	}

	if state != nil && state.Answer == answer {
		// 验证通过：清理该用户在内存里的所有卡片，再由 admission 统一解除关联群禁言。
		groupChatID = state.ChatID
		userName := state.UserName
		cards := make([]captchaState, 0, 1)
		for k, candidate := range captchaStates {
			if candidate != nil && candidate.UserID == userID {
				cards = append(cards, *candidate)
				delete(captchaStates, k)
			}
		}
		captchaMu.Unlock()
		completeCaptcha(bot, cq, userID, groupChatID, userName, cards)
		return true
	}

	if state != nil {
		// 答错：按 R113 B6 限制重试次数，避免 5 选 1 被穷举。
		_ = key
		current, stillPending := captchaStates[captchaKey(state.ChatID, userID)]
		attempts := 0
		failed := false
		userName := state.UserName
		if stillPending && current != nil && current.Answer == state.Answer {
			current.Attempts++
			attempts = current.Attempts
			userName = current.UserName
			if attempts >= CaptchaMaxAttempts {
				failed = true
				delete(captchaStates, captchaKey(state.ChatID, userID))
			}
		}
		groupForFailure := state.ChatID
		captchaMu.Unlock()

		if failed {
			admission.EndChallenge(userID, groupForFailure)
			tgapi.SafeAnswerCallback(bot, cq.ID, "❌ 连续答错，验证失败")
			if admission.QueuePendingMute(bot, userID, groupForFailure, "captcha-wrong-answers") {
				notice := fmt.Sprintf(
					"❌ %s 连续 %d 次答错验证，仍保留在群内但已被禁言。\n请私聊机器人发送 /start，选择「解除禁言」或按提示完成验证。",
					userName, attempts,
				)
				if private {
					tgapi.EnqueueText(bot, userID, notice, "", 0, tgapi.DeleteReasonSystem)
				} else {
					sendThenDel(bot, state.ChatID, notice)
				}
			}
			log.Printf("[验证码] %d 连续答错 %d 次，验证失败 in %d", userID, attempts, groupForFailure)
			return true
		}
		if attempts > 0 {
			tgapi.SafeAnswerCallback(bot, cq.ID, fmt.Sprintf("❌ 答案错误，请重试（剩余 %d 次）", CaptchaMaxAttempts-attempts))
		} else {
			tgapi.SafeAnswerCallback(bot, cq.ID, "❌ 答案错误，请重试")
		}
		return true
	}
	captchaMu.Unlock()

	// 重启后内存为空：用 admission 的持久化挑战元数据校验。
	// 注意：群内回调的 groupChatID 初值是回调所在群，不能直接当"校验通过"，
	// 必须由 ValidateChallenge 显式确认（否则超限结束后点正确答案会被误判通过）。
	resolvedGroup := int64(0)
	if private {
		if gc, ok := admission.ValidateChallengeAnyGroup(userID, answer); ok {
			resolvedGroup = gc
		}
	} else if admission.ValidateChallenge(userID, cardChatID, answer) {
		resolvedGroup = cardChatID
	}
	if resolvedGroup != 0 {
		groupChatID = resolvedGroup
		cards := make([]captchaState, 0, 1)
		for _, candidate := range admission.PendingChallenges() {
			if candidate.UserID == userID {
				cards = append(cards, captchaState{
					UserID: candidate.UserID, ChatID: candidate.ChatID, UserName: candidate.UserName,
					Answer: candidate.Answer, MessageID: candidate.MessageID, ExpiresAt: candidate.ExpiresAt,
					CardChatID: candidate.CardChatID, ViaDM: candidate.CardChatID == userID, A: candidate.A, B: candidate.B,
				})
			}
		}
		userName := userDisplayName(cq.From)
		if len(cards) > 0 && cards[0].UserName != "" {
			userName = cards[0].UserName
		}
		completeCaptcha(bot, cq, userID, groupChatID, userName, cards)
		return true
	}

	tgapi.SafeAnswerCallback(bot, cq.ID, "验证已过期")
	return true
}

func completeCaptcha(bot *tgbotapi.BotAPI, cq *tgbotapi.CallbackQuery, userID, chatID int64, userName string, cards []captchaState) {
	groups := admission.MarkVerified(bot, userID)
	deleted := map[string]bool{}
	for _, card := range cards {
		if card.MessageID <= 0 {
			continue
		}
		cardChat := card.CardChatID
		if cardChat == 0 {
			cardChat = card.ChatID
		}
		key := fmt.Sprintf("%d:%d", cardChat, card.MessageID)
		if !deleted[key] {
			tgapi.EnqueueDelete(bot, cardChat, card.MessageID, tgapi.DeleteReasonSystem)
			deleted[key] = true
		}
	}
	if cq != nil && cq.Message != nil && cq.Message.MessageID > 0 {
		cardChat := cq.Message.Chat.ID
		key := fmt.Sprintf("%d:%d", cardChat, cq.Message.MessageID)
		if !deleted[key] {
			tgapi.EnqueueDelete(bot, cardChat, cq.Message.MessageID, tgapi.DeleteReasonSystem)
		}
	}

	tgapi.SafeAnswerCallback(bot, cq.ID, "✅ 验证通过，可以发言了！")
	// R135：验证卡片在私聊，欢迎消息始终发在**群内**（验证通过后）。
	sendWelcome(bot, chatID, userID, userName)

	log.Printf("[验证码] %d 通过验证 in %d，已同步通过 %d 个关联群", userID, chatID, len(groups))
}

// RecoverPendingCaptchas restores active captcha cards into memory before the
// polling loop starts.  No new card is sent: Telegram may still have the
// original message, and the durable delete/timeout deadline remains intact.
func RecoverPendingCaptchas(bot *tgbotapi.BotAPI) {
	if bot == nil {
		return
	}
	for _, challenge := range admission.PendingChallenges() {
		if !common.IsManagedGroup(challenge.ChatID) || challenge.Answer <= 0 {
			continue
		}
		cardChat := challenge.CardChatID
		if cardChat == 0 {
			cardChat = challenge.ChatID
		}
		state := &captchaState{
			UserID: challenge.UserID, ChatID: challenge.ChatID, UserName: challenge.UserName,
			Answer: challenge.Answer, MessageID: challenge.MessageID, ExpiresAt: challenge.ExpiresAt,
			CardChatID: cardChat, ViaDM: cardChat == challenge.UserID, A: challenge.A, B: challenge.B,
		}
		captchaMu.Lock()
		if _, exists := captchaStates[captchaKey(state.ChatID, state.UserID)]; !exists {
			captchaStates[captchaKey(state.ChatID, state.UserID)] = state
			launchCaptchaTimeout(bot, *state)
		}
		captchaMu.Unlock()
		log.Printf("[验证码] 已恢复待审核卡片 user=%d chat=%d", challenge.UserID, challenge.ChatID)
	}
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
