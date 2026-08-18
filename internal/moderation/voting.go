package moderation

import (
	"fmt"
	"html"
	"log"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
	"tg-go-bot/internal/telemetry"
	"tg-go-bot/internal/tgapi"
)

// ── 投票状态 ──────────────────────────────────────────────

var (
	votesMu sync.RWMutex
	votes   = make(map[string]*common.VoteState) // key: "chatID:userID"
)

// startVoteFlow 统一的「禁言+投票」执行流（08-07 三线整理：封禁线执行层去重）。
// 此前 handler.go 有 5 处几乎相同的 禁言+拉简介+投票 代码块（转发关键词/短词试探/
// 孤立首条/单字拆分/联合评分 vote），行为细节易漂移——现收敛为单一入口：
//
//	noBan 群 → 降级删+警告；禁言失败 → 安全返回；拿不准 → 拉简介亮证据（bioHint）；
//	简介≥75 → 记冷却防循环。tag 仅用于日志区分触发路径。
//
// 返回 true 表示已处理（调用方直接 return）。
func startVoteFlow(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID, userID int64,
	userName, voteText, text string, histLen, uScore, repeatCount int, isForward bool, tag string) bool {
	if noBanGroup(chatID) {
		handleWarn(bot, msg, chatID, userID, userName, text, "消息疑似垃圾试探内容，已删除并提醒。")
		return true
	}
	// 08-09 复查修复：禁言失败**不再提前返回**——投票是社区裁决主体（可判封禁），
	// 禁言只是临时防护；此前 RestrictUser 网络失败时投票被静默跳过 → 消息不删、不禁言、
	// 不投票，试探消息溜走（面附/瘾大 式漏网重演）。失败仅记日志，继续发起投票。
	// 禁言属于 Telegram 外部副作用，进入持久化动作队列；投票状态不再等待
	// 网络请求，网络抖动时仍能立即展示投票并由队列补偿禁言。
	tgapi.EnqueueRestrict(bot, chatID, userID, tag)
	// 拿不准 → 拉简介辅助群友判断（08-07 用户规则：无法判断才拉）
	_, bScore, bReasons := resolveBioForUncertain(bot, userID, text, histLen, uScore, repeatCount, isForward)
	if bScore >= 75 {
		markBioAction(userID)
	}
	log.Printf("[%s] %s(%d) in %s -> 禁言+投票 | %s", tag, userName, userID, common.GetGroupName(chatID), truncate(text, 30))
	telemetry.RecordEvent(telemetry.Event{Type: "decision", ChatID: chatID, UserID: userID, Action: "vote", Outcome: "queued", Detail: tag})
	StartVote(bot, chatID, userID, userName, msg.MessageID, voteText, bioHint(bScore, bReasons))
	return true
}

// voteThresholdAction 投票凑满票数的裁决（纯逻辑，便于单测）：
// 返回 "spam" / "clean" / ""（未达阈值）。管理员一票定案在 adminVoteAction。
func voteThresholdAction(spamCount, cleanCount int) string {
	if spamCount >= common.CurrentVoteLimit() {
		return "spam"
	}
	if cleanCount >= common.CurrentVoteLimit() {
		return "clean"
	}
	return ""
}

func voteThresholdActionForChat(chatID int64, spamCount, cleanCount int) string {
	limit := common.GetEffectiveSettings(chatID).Punishment.VoteLimit
	if spamCount >= limit {
		return "spam"
	}
	if cleanCount >= limit {
		return "clean"
	}
	return ""
}

// canVote 校验某用户能否对投票投票（纯逻辑，便于单测）：
// 返回 (拒绝提示, 是否允许)。已投过/被审人本人 → 拒绝。
func canVote(v *common.VoteState, userID int64) (string, bool) {
	if v.SpamVotes[userID] || v.CleanVotes[userID] {
		return "你已经投过票了", false
	}
	if userID == v.UserID {
		return "你不能对自己投票", false
	}
	return "", true
}

// voteKey 生成投票键
func voteKey(chatID int64, userID int64) string {
	return fmt.Sprintf("%d:%d", chatID, userID)
}

// StartVote 开始投票。bioHint 为投票消息附加的简介提示（可空，08-07 R24：
// 简介评分≥50 时亮出广告证据，帮助群友判断）。
func StartVote(bot *tgbotapi.BotAPI, chatID int64, userID int64, userName string, msgID int, msgText string, bioHint string) {
	// 08-09 P10：周期统计
	incStats(&statsVotes)
	startVoteWorkers()
	key := voteKey(chatID, userID)

	votesMu.Lock()
	// 如果已有投票，先停止旧的
	if old, ok := votes[key]; ok && !old.IsClosed {
		close(old.TickerStopCh)
		removeVoteMessageIndexLocked(key, old.MessageID)
	}
	policy := common.GetEffectiveSettings(chatID).Punishment
	state := &common.VoteState{
		ChatID:       chatID,
		UserID:       userID,
		UserName:     userName,
		MsgText:      msgText,
		SpamVotes:    make(map[int64]bool),
		CleanVotes:   make(map[int64]bool),
		ExpiresAt:    time.Now().Add(time.Duration(policy.VoteTimeoutMinutes) * time.Minute),
		TickerStopCh: make(chan struct{}),
	}
	votes[key] = state
	votesMu.Unlock()

	// 08-06 R21：投票即删除原消息——此前投票流程不删原消息，垃圾文本残留在群里
	// （用户反复转发 兼职/在呢/洗饯/我在 残留实锤），投票消息自带原文，证据不丢失。
	if msgID > 0 {
		deleteMessageWithRetry(bot, chatID, msgID)
	}

	// 投票消息发送是独立有界 lane；同一审核 shard 不再等待 Telegram Send。
	task := &voteSendTask{bot: bot, key: key, state: state, bioHint: bioHint, policy: policy}
	select {
	case voteSendCh <- task:
	default:
		// 队列已满时只在极端突发下同步发送，保证投票不会静默丢失；
		// 正常路径完全不走这里。
		sendVoteMessage(task)
	}

	// 启动超时清理（不依赖投票消息是否已发送）
	go voteTimeout(bot, key)
}

// voteTimeout 超时自动清理
func voteTimeout(bot *tgbotapi.BotAPI, key string) {
	defer common.RecoverGoroutine("voteTimeout")
	votesMu.RLock()
	v, ok := votes[key]
	votesMu.RUnlock()
	if !ok {
		return
	}

	select {
	case <-v.TickerStopCh:
		return
	case <-time.After(time.Until(v.ExpiresAt)):
	}

	votesMu.Lock()
	v, ok = votes[key]
	if !ok || v.IsClosed {
		votesMu.Unlock()
		return
	}
	v.IsClosed = true
	msgID := v.MessageID
	chatID := v.ChatID
	userName := v.UserName
	userID := v.UserID
	votesMu.Unlock()

	// 删除投票消息
	if msgID > 0 {
		tgapi.EnqueueDelete(bot, chatID, msgID, tgapi.DeleteReasonVote)
	}

	// 超时：保持禁言 3 小时（不解除，防止无人投票时垃圾放行）
	until := time.Now().Add(common.VoteTimeoutMute).Unix()
	tgapi.EnqueueRestrictUntil(bot, chatID, userID, until, "vote_timeout")

	txt := fmt.Sprintf("⏰ 针对 %s 的投票已超时，该消息已删除，将保持禁言 %d 小时。\n⚠️ 提醒：请勿发送疑似垃圾试探内容。", html.EscapeString(userName), int(common.VoteTimeoutMute.Hours()))
	tgapi.EnqueueText(bot, chatID, txt, "", common.DeleteDelay, tgapi.DeleteReasonBotMessage)

	votesMu.Lock()
	delete(votes, key)
	removeVoteMessageIndexLocked(key, v.MessageID)
	votesMu.Unlock()
	clearVoteClaims(key)
}

// ── 管理员投票裁决（08-07 用户规则）─────────────────────
// 管理员点击 = 最终确认，立即执行：管理员一票顶群友三票，
// 不等待凑满票数，直接按管理员的点击裁决。
const (
	adminVoteActNone  = iota // 非管理员（或无法验证身份）→ 走普通计数
	adminVoteActSpam         // 管理员判定垃圾 → 立即封禁+跨群同步+学习
	adminVoteActClean        // 管理员判定正常 → 立即解除禁言
)

// adminVoteAction 管理员点击的裁决动作（纯逻辑，便于单测）。
// isAdmin/ok 为 isChatAdmin 返回值：ok=false（网络失败无法验证）→ 不采纳，走普通计数。
func adminVoteAction(isAdmin bool, ok bool, data string) int {
	if !ok || !isAdmin {
		return adminVoteActNone
	}
	if strings.HasSuffix(data, "spam") {
		return adminVoteActSpam
	}
	return adminVoteActClean
}

// findVoteKeyByMsg 通过消息 ID 查找投票
func findVoteKeyByMsg(chatID int64, msgID int) string {
	votesMu.RLock()
	if key := voteMsgIndex[voteMessageKey(chatID, msgID)]; key != "" {
		if v, ok := votes[key]; ok && !v.IsClosed {
			votesMu.RUnlock()
			return key
		}
	}
	defer votesMu.RUnlock()
	for key, v := range votes {
		if v.ChatID == chatID && v.MessageID == msgID {
			// Index writes require the exclusive lock; the fallback is only for
			// legacy/restarted state and the next lookup will still be O(n) if a
			// concurrent writer wins. Correctness is preserved either way.
			return key
		}
	}
	return ""
}

// handleVoteSpamWin 投票判定为垃圾信息
func handleVoteSpamWin(bot *tgbotapi.BotAPI, key string) {
	votesMu.Lock()
	v, ok := votes[key]
	if !ok || v.IsClosed {
		votesMu.Unlock()
		return
	}
	v.IsClosed = true
	close(v.TickerStopCh)
	targetUserID := v.UserID
	targetName := v.UserName
	chatID := v.ChatID
	msgID := v.MessageID
	delete(votes, key)
	removeVoteMessageIndexLocked(key, msgID)
	votesMu.Unlock()
	clearVoteClaims(key)

	// 删除投票消息
	if msgID > 0 {
		tgapi.EnqueueDelete(bot, chatID, msgID, tgapi.DeleteReasonVote)
	}

	// 封禁用户：持久化异步动作，避免 Telegram 网络把投票裁决 worker 卡住。
	tgapi.EnqueueBan(bot, chatID, targetUserID, "vote")
	// 08-07 三线衔接修复：投票/管理员封禁同样记录封禁冷却——
	// 此前只有 handleSpam 路径 recordBan（30 分钟），被投票封禁的用户可立即
	// 私聊自解封绕过冷却（封了秒解 = 形同虚设）。
	punish.RecordBan(targetUserID)

	// 学习闭环：群友投票判垃圾 = 高置信人工确认样本，回灌 AI few-shot / 贝叶斯 / 指纹
	if v.MsgText != "" {
		recordRecentSample(v.MsgText)
		trainBayesOnSpam(v.MsgText)
		addSpamFingerprint(v.MsgText)
		verdictCacheInst.put(v.MsgText, "ad", 0.9)
		log.Printf("[投票封禁] 已回灌学习样本 | %s", truncate(v.MsgText, 40))
	}
	// 08-09 R50 用户指令「投完票裁决结果要更新规则」：判垃圾的文案/账号沉淀为
	// 持久化回灌规则——同文案（轮换账号复用）或同账号（换任何新文案）后续消息
	// 直接封禁，不再发起第二次投票。
	if v.MsgText != "" {
		recordVoteSpamWord(v.MsgText)
	}
	recordVoteSpamUser(targetUserID)

	txt := fmt.Sprintf("🚨 <b>投票决定：封禁</b>\n\n用户 %s 的消息已被删除，已被群友投票判定为垃圾信息，已封禁。", html.EscapeString(targetName))
	tgapi.EnqueueText(bot, chatID, txt, "HTML", common.DeleteDelay, tgapi.DeleteReasonBotMessage)
	telemetry.RecordEvent(telemetry.Event{Type: "decision", ChatID: chatID, UserID: targetUserID, Action: "vote_spam", Outcome: "queued"})

	// 跨群同步封禁
	go punish.SyncBan(bot, targetUserID, chatID, "投票判定为垃圾信息")
}

// handleVoteCleanWin 投票判定为正常内容
func handleVoteCleanWin(bot *tgbotapi.BotAPI, key string) {
	votesMu.Lock()
	v, ok := votes[key]
	if !ok || v.IsClosed {
		votesMu.Unlock()
		return
	}
	v.IsClosed = true
	close(v.TickerStopCh)
	targetUserID := v.UserID
	targetName := v.UserName
	chatID := v.ChatID
	msgID := v.MessageID
	delete(votes, key)
	removeVoteMessageIndexLocked(key, msgID)
	votesMu.Unlock()
	clearVoteClaims(key)

	// 删除投票消息
	if msgID > 0 {
		tgapi.EnqueueDelete(bot, chatID, msgID, tgapi.DeleteReasonVote)
	}

	// 解除禁言也进入同一动作队列，和封禁/禁言使用统一重试口径。
	tgapi.EnqueueUnrestrict(bot, chatID, targetUserID, "vote_clean")

	// 08-07 投票判正常也学习：同文案后续不再拦截（管理员判定已单独持久化记录，
	// 此处覆盖群友 3 票共识的内存级学习——同文案 1h 内直接放行，不重复打扰）
	if v.MsgText != "" {
		verdictCacheInst.put(v.MsgText, "normal", 0.95)
	}
	// 08-09 R50：判正常 → 撤销同文案/同账号的垃圾回灌规则（改判生效），
	// 并记入正常文案规则（持久化，同文案后续直接放行不再投票）。
	if v.MsgText != "" {
		removeVoteSpamWord(v.MsgText)
		recordVoteNormalWord(v.MsgText)
	}
	removeVoteSpamUser(targetUserID)

	txt := fmt.Sprintf("✅ <b>投票决定：正常</b>\n\n用户 %s 的消息已删除，已解除禁言。\n⚠️ 提醒：此类短词疑似垃圾试探内容，请勿再发送，否则将封禁。", html.EscapeString(targetName))
	tgapi.EnqueueText(bot, chatID, txt, "HTML", common.DeleteDelay, tgapi.DeleteReasonBotMessage)
	telemetry.RecordEvent(telemetry.Event{Type: "decision", ChatID: chatID, UserID: targetUserID, Action: "vote_clean", Outcome: "queued"})
}

// CleanExpiredVotes 清理过期投票（定时任务调用）
func CleanExpiredVotes(bot *tgbotapi.BotAPI) {
	type expired struct {
		chatID   int64
		userID   int64
		userName string
		msgID    int
	}

	var toClean []expired

	votesMu.Lock()
	now := time.Now()
	for key, v := range votes {
		if v.IsClosed {
			delete(votes, key)
			continue
		}
		if now.After(v.ExpiresAt) {
			chatID := v.ChatID
			userID := v.UserID
			userName := v.UserName
			msgID := v.MessageID
			v.IsClosed = true
			close(v.TickerStopCh)
			delete(votes, key)
			removeVoteMessageIndexLocked(key, msgID)
			toClean = append(toClean, expired{chatID, userID, userName, msgID})
		}
	}
	votesMu.Unlock()
	for _, e := range toClean {
		clearVoteClaims(voteKey(e.chatID, e.userID))
	}

	// 锁外执行网络操作，避免阻塞投票回调
	for _, e := range toClean {
		go func(e expired) {
			defer common.RecoverGoroutine("CleanExpiredVotes")
			// 删除投票消息
			if e.msgID > 0 {
				tgapi.EnqueueDelete(bot, e.chatID, e.msgID, tgapi.DeleteReasonVote)
			}

			// 超时：保持禁言 3 小时
			until := time.Now().Add(common.VoteTimeoutMute).Unix()
			tgapi.EnqueueRestrictUntil(bot, e.chatID, e.userID, until, "vote_expired")

			txt := fmt.Sprintf("⏰ 针对 %s 的投票已过期，该消息已删除，将保持禁言 %d 小时。\n⚠️ 提醒：请勿发送疑似垃圾试探内容。", html.EscapeString(e.userName), int(common.VoteTimeoutMute.Hours()))
			tgapi.EnqueueText(bot, e.chatID, txt, "", common.DeleteDelay, tgapi.DeleteReasonBotMessage)
		}(e)
	}
}
