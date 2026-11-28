package moderation

import (
	"fmt"
	"html"
	"log"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/admission"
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

func voteTrace(v *common.VoteState) tgapi.ActionTrace {
	if v == nil {
		return tgapi.ActionTrace{}
	}
	return tgapi.ActionTrace{CorrelationID: v.CorrelationID, PolicyVersion: v.PolicyVersion, StrategyFingerprint: v.StrategyFingerprint}
}

// startVoteFlow is the compatibility entry for an automatic review rule.  It
// no longer owns a second action branch: it emits the review score band and
// delegates all gates and effects to submitScoredDecision.  Human vote
// resolution remains separate and is intentionally not re-scored.
//
// The optional evidence preserves the originating rule in the vote card and
// audit trail.  Returning true means the automatic rule was consumed.
func startVoteFlow(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID, userID int64,
	userName, voteText, text string, histLen, uScore, repeatCount int, isForward bool, tag string, reviewEvidence ...moderationEvidence) bool {
	evidence := ruleEvidence("自动复核规则", "规则评分达到人工复核档")
	if len(reviewEvidence) > 0 && reviewEvidence[0].Source != "" {
		evidence = cloneModerationEvidence(reviewEvidence[0])
	}
	return submitScoredDecision(scoredDecisionRequest{
		bot: bot, msg: msg, chatID: chatID, userID: userID, userName: userName,
		text: text, category: "ad", repeatCount: repeatCount, evidence: evidence,
		signal: reviewSignal(evidence, "ad"), voteText: voteText, historyLen: histLen,
		usernameRisk: uScore, isForward: isForward, tag: tag, noBan: noBanWarn,
	})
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
	limit := common.GetEffectivePolicy(chatID).Punishment.VoteLimit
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
// StartVote 开始投票；返回是否**实际发起**（R121 P2：被冷却/突发上限抑制时返回 false，
// 调用方必须走复核档的非投票路径，不得静默丢弃）。
func StartVote(bot *tgbotapi.BotAPI, chatID int64, userID int64, userName string, msgID int, msgText string, bioHint string, reviewEvidence ...moderationEvidence) bool {
	return startVoteWithTrace(bot, chatID, userID, userName, msgID, msgText, bioHint, tgapi.ActionTrace{}, reviewEvidence...)
}

// startVoteWithTrace 发起投票；返回是否实际发起（R121 P2 限流见 voteStartGate）。
func startVoteWithTrace(bot *tgbotapi.BotAPI, chatID int64, userID int64, userName string, msgID int, msgText string, bioHint string, trace tgapi.ActionTrace, reviewEvidence ...moderationEvidence) bool {
	// R121 P2：投票发起点设限（同一目标用户冷却 + 单群突发窗口）。被抑制时**不静默丢弃**，
	// 打一行限频日志并返回 false，由调用方走复核档的既有非投票路径（删除+警告+计入升级）。
	if allowed, reason := voteStartGate(chatID, userID, common.GetEffectivePolicy(chatID).Punishment, userName); !allowed {
		logVoteStartSuppressed(chatID, userID, userName, reason)
		return false
	}
	// 08-09 P10：周期统计
	incStats(&statsVotes)
	startVoteWorkers()
	key := voteKey(chatID, userID)
	var evidence moderationEvidence
	if len(reviewEvidence) > 0 {
		evidence = cloneModerationEvidence(reviewEvidence[0])
	}

	votesMu.Lock()
	// 如果已有投票，先停止旧的
	if old, ok := votes[key]; ok && !old.IsClosed {
		close(old.TickerStopCh)
		removeVoteMessageIndexLocked(key, old.MessageID)
	}
	policy := common.GetEffectivePolicy(chatID).Punishment
	state := &common.VoteState{
		ChatID:        chatID,
		UserID:        userID,
		UserName:      userName,
		MsgText:       msgText,
		ReviewSource:  trimNoticeText(evidence.Source, 80),
		ReviewReason:  trimNoticeText(evidence.Reason, 180),
		CorrelationID: trace.CorrelationID, PolicyVersion: trace.PolicyVersion,
		StrategyFingerprint: trace.StrategyFingerprint,
		SpamVotes:           make(map[int64]bool),
		CleanVotes:          make(map[int64]bool),
		AdminVoters:         make(map[int64]bool),
		ReviewScore:         evidence.Score,
		ExpiresAt:           time.Now().Add(time.Duration(policy.VoteTimeoutMinutes) * time.Minute),
		TickerStopCh:        make(chan struct{}),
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
	return true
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

	waitDur := time.Until(v.ExpiresAt)
	if waitDur < 0 {
		waitDur = 0
	}
	timer := time.NewTimer(waitDur)
	defer timer.Stop()
	select {
	case <-v.TickerStopCh:
		return
	case <-timer.C:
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
	spamVotes := len(v.SpamVotes)
	cleanVotes := len(v.CleanVotes)
	trace := voteTrace(v)
	votesMu.Unlock()

	// R121 P1：超时兜底按票数分级（与重启兜底 CleanExpiredVotes 共用同一实现）。
	resolveExpiredVote(bot, chatID, userID, userName, msgID, spamVotes, cleanVotes, trace, "vote_timeout")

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

// VoteReadyForTest 报告某个投票是否已**登记完成、可以点击**（消息 ID 已回填进状态与索引）。
//
// 为什么需要它（R118 第二轮）：投票状态在 startVoteWithTrace 里同步创建，但
// `state.MessageID` / `voteMsgIndex` 由**发送 lane** 在 Telegram 返回消息 ID 之后回填。
// 因此"看到 sendMessage 就立刻点击"存在竞态：此刻 findVoteKeyByMsg 查不到 → 回调被拒
// "该投票已过期" → 投票永远凑不满票（满载下窗口被放大，表现为 -count 假红）。
// 测试夹具应在点击前等本函数为 true。生产代码从不调用。
func VoteReadyForTest(chatID int64, msgID int) bool {
	return findVoteKeyByMsg(chatID, msgID) != ""
}

// ── R119 测试钩子（仅测试使用，生产代码不调用；均不改变运行行为） ──

var (
	voteBackfillHookMu sync.Mutex
	voteBackfillHook   func()
)

// SetVoteBackfillHookForTest 注入"投票消息 ID 回填完成"回调，用于**确定性**同步：
// 单测/黑盒夹具据此等待回填，而不是轮询或 sleep。传 nil 取消。
func SetVoteBackfillHookForTest(fn func()) {
	voteBackfillHookMu.Lock()
	voteBackfillHook = fn
	voteBackfillHookMu.Unlock()
}

func notifyVoteBackfillForTest() {
	voteBackfillHookMu.Lock()
	fn := voteBackfillHook
	voteBackfillHookMu.Unlock()
	if fn != nil {
		fn()
	}
}

// VoteCountsForTest 返回某投票当前的 (垃圾票, 正常票) 与"投票是否存在且未结束"。
func VoteCountsForTest(chatID, userID int64) (spam, clean int, open bool) {
	votesMu.RLock()
	defer votesMu.RUnlock()
	v, ok := votes[voteKey(chatID, userID)]
	if !ok || v == nil || v.IsClosed {
		return 0, 0, false
	}
	return len(v.SpamVotes), len(v.CleanVotes), true
}

// ResetVotesForTest 清空投票状态与消息索引（测试隔离用；生产代码不调用）。
func ResetVotesForTest() {
	votesMu.Lock()
	// R126 回归修复（测试隔离，非生产行为）：先关闭在途投票的超时通道——否则
	// `-count≥2` 反复运行时，上一轮创建的 voteTimeout goroutine 会等到 ExpiresAt（10 分钟）
	// 才醒来并往队列里补删除/提示/禁言任务，拖慢后续用例的队列排空（实测单包 `-count=10`
	// 超过 Go 默认 600s 超时）。
	for _, v := range votes {
		if v != nil {
			stopVoteTickerForTest(v.TickerStopCh)
		}
	}
	votes = map[string]*common.VoteState{}
	voteMsgIndex = map[string]string{}
	votesMu.Unlock()
	// R124 回归修复（测试隔离，非生产行为）：`voteClaims`（"该用户已投过此票"认领表）
	// 同样是进程级状态。`-count≥2` 时同一 (群,目标用户) 会复用投票 key，残留的认领会让
	// 下一轮点击被 `canVote` 判为重复投票 → 计数不变（R119 用例在 `-count=10` 下偶发失败）。
	voteClaimMu.Lock()
	voteClaims = map[string]map[int64]bool{}
	voteClaimMu.Unlock()
}

// stopVoteTickerForTest 安全关闭投票超时通道（测试专用；已关闭则跳过，避免 double close）。
func stopVoteTickerForTest(ch chan struct{}) {
	if ch == nil {
		return
	}
	select {
	case <-ch:
	default:
		close(ch)
	}
}

// ── R121 P1：投票超时兜底按票数分级 ────────────────────────
//
// 生产证据（4.3 天）：432 次投票超时全部施加 3h hold，其中只有 60 次是人工裁决——
// "零票/未达阈值也处罚"是误伤主因。R121 起两条超时路径（voteTimeout 与重启兜底
// CleanExpiredVotes）**共用本函数**，语义不可能分叉。

// voteExpiryTier 超时时的票况分级。
type voteExpiryTier int

const (
	// voteExpiryNoVotes 零票：无人参与 → 只删消息+提示，不施加任何 hold。
	voteExpiryNoVotes voteExpiryTier = iota
	// voteExpiryMostlySpam spam > clean 但未达裁决阈值 → 缩短为 VotePartialMute（60 分钟）。
	voteExpiryMostlySpam
	// voteExpiryMostlyClean clean >= spam（存疑即不处罚）→ 不施加 hold。
	voteExpiryMostlyClean
)

func voteExpiryTierFor(spam, clean int) voteExpiryTier {
	switch {
	case spam+clean == 0:
		return voteExpiryNoVotes
	case spam > clean:
		return voteExpiryMostlySpam
	default:
		return voteExpiryMostlyClean
	}
}

// voteExpiryHold 返回该分级应施加的禁言时长（0 = 不施加 hold）。
func voteExpiryHold(tier voteExpiryTier) time.Duration {
	if tier == voteExpiryMostlySpam {
		return common.VotePartialMute
	}
	return 0
}

// voteExpiryText 返回该分级的群内提示文案（保留历史 2 参签名兼容测试）。
func voteExpiryText(tier voteExpiryTier, userName string) string {
	return voteExpiryTextWithHold(tier, userName, voteExpiryHold(tier))
}

func voteExpiryTextWithHold(tier voteExpiryTier, userName string, applied time.Duration) string {
	switch tier {
	case voteExpiryNoVotes:
		if applied > 0 {
			return fmt.Sprintf("⏰ 针对 %s 的投票已超时（凌晨无人判定），该消息已删除，将临时禁言 %d 分钟（支持私聊自助申诉）。\n⚠️ 提醒：请勿发送疑似垃圾试探内容。", html.EscapeString(userName), int(applied.Minutes()))
		}
		return fmt.Sprintf("⏰ 针对 %s 的投票已超时（无人判定），该消息已删除，不追加禁言。\n⚠️ 提醒：请勿发送疑似垃圾试探内容。", html.EscapeString(userName))
	case voteExpiryMostlySpam:
		return fmt.Sprintf("⏰ 针对 %s 的投票已超时，部分成员判定为垃圾，该消息已删除，将保持禁言 %d 分钟。\n⚠️ 提醒：请勿发送疑似垃圾试探内容。", html.EscapeString(userName), int(common.VotePartialMute.Minutes()))
	default:
		return fmt.Sprintf("⏰ 针对 %s 的投票已超时，多数成员判定为正常，该消息已删除，不追加禁言。", html.EscapeString(userName))
	}
}

var (
	voteExpiryHookMu sync.Mutex
	voteExpiryHook   func(chatID, userID int64, tier voteExpiryTier, hold, appliedHold time.Duration)
)

// SetVoteExpiryHookForTest 注入"超时处置已执行"观察点（测试专用；生产代码不调用）。
// 归一化后由 resolveExpiredVote 调用，用于确定性证明 voteTimeout / CleanExpiredVotes
// 两条路径都走同一实现——不依赖队列投递或 mock。
func SetVoteExpiryHookForTest(fn func(chatID, userID int64, tier voteExpiryTier, hold, appliedHold time.Duration)) {
	voteExpiryHookMu.Lock()
	voteExpiryHook = fn
	voteExpiryHookMu.Unlock()
}

func notifyVoteExpiryHook(chatID, userID int64, tier voteExpiryTier, hold, appliedHold time.Duration) {
	voteExpiryHookMu.Lock()
	fn := voteExpiryHook
	voteExpiryHookMu.Unlock()
	if fn != nil {
		fn(chatID, userID, tier, hold, appliedHold)
	}
}

var voteNow = time.Now

const voteNightZeroMute = 2 * time.Hour

// isNightQuietHours 判断是否处于凌晨静默时段（00:00 ~ 07:30），该时段群友多在休息、容易出现 0 票超时。
func isNightQuietHours(now time.Time) bool {
	h, m := now.Hour(), now.Minute()
	return h < 7 || (h == 7 && m < 30)
}

// resolveExpiredVote 是**唯一**的投票超时处置实现（R121 P1）：
// voteTimeout（进程内计时）与 CleanExpiredVotes（重启后兜底）都必须调用它，
// 否则两条路径语义会分叉（reviewer 明确指出）。
//
// 语义：
//   - 始终删除投票消息；
//   - 零票 → 不 hold（仅删除+提示）；spam > clean → VotePartialMute（60 分钟）；
//     clean >= spam → 不 hold（存疑即不处罚）；
//   - 验证码审核期（admission.IsPendingForGroup）→ 仍走 QueuePendingMute，保持禁言。
func resolveExpiredVote(bot *tgbotapi.BotAPI, chatID, userID int64, userName string, msgID int, spam, clean int, trace tgapi.ActionTrace, tag string) {
	if msgID > 0 {
		tgapi.EnqueueDelete(bot, chatID, msgID, tgapi.DeleteReasonVote)
	}
	tier := voteExpiryTierFor(spam, clean)
	hold := voteExpiryHold(tier)
	applied := time.Duration(0)
	pending := admission.IsPendingForGroup(userID, chatID)
	if pending {
		// 验证码审核期：保持既有分支，禁言由 admission 负责（不回归）。
		admission.QueuePendingMute(bot, userID, chatID, "captcha-pending-vote-expired")
	} else if hold > 0 {
		if strings.TrimSpace(tag) == "" {
			tag = "vote_timeout"
		}
		punish.HoldUntilWithTrace(bot, chatID, userID, voteNow().Add(hold).Unix(), tag, trace)
		applied = hold
	} else if tier == voteExpiryNoVotes && isNightQuietHours(voteNow()) &&
		(isNewcomerForChat(userID, chatID) || cachedBioNeedsReview(userID) || wasAdJudged(userID)) {
		// R160：凌晨 00:00~07:30 无人投票导致 0 票超时，且账号为新号/高风险画像/有前科时，
		// 施加有界 2 小时短时禁言（非永久、支持自助申诉），防止夜间垃圾号自动复活继续刷屏。
		punish.HoldUntilWithTrace(bot, chatID, userID, voteNow().Add(voteNightZeroMute).Unix(), "vote_night_zero_timeout", trace)
		applied = voteNightZeroMute
		log.Printf("[投票] 凌晨0票超时保守收口(2h禁言) user=%d chat=%d", userID, chatID)
	} else {
		// R138：零票 / 偏正常 → 没有任何违规证据，必须释放开票时的临时禁言。
		// 此前只"不施加新 hold"，而开票时的 HoldForReview 是永久禁言 → 实测有用户
		// 因网络降级/复核档被永久禁言（status=restricted, can_send=false, until=0）。
		tgapi.EnqueueUnrestrict(bot, chatID, userID, "review-timeout-release")
		log.Printf("[投票] 无违规证据，释放临时禁言 user=%d chat=%d tier=%d", userID, chatID, int(tier))
	}
	telemetry.RecordEvent(telemetry.Event{
		Type:    "vote_timeout",
		ChatID:  chatID,
		UserID:  userID,
		Action:  map[bool]string{true: "hold", false: "release"}[applied > 0],
		Outcome: fmt.Sprintf("tier_%d", int(tier)),
		Detail:  fmt.Sprintf("tier=%d;spam=%d;clean=%d;hold=%s", int(tier), spam, clean, applied),
	})
	// 观察点（测试专用）：报告分级与**实际施加**的 hold，供确定性单测断言。
	notifyVoteExpiryHook(chatID, userID, tier, hold, applied)
	tgapi.EnqueueText(bot, chatID, voteExpiryTextWithHold(tier, userName, applied), "", common.DeleteDelay, tgapi.DeleteReasonBotMessage)
	log.Printf("[投票] 超时处置 tier=%d spam=%d clean=%d pending=%v hold=%s user=%d chat=%d",
		int(tier), spam, clean, pending, applied, userID, chatID)
}

// ── R121 P2：投票发起点限流（同一目标用户冷却 + 单群突发窗口） ──

var (
	voteStartMu     sync.Mutex
	voteStartAtUser = map[string]int64{}  // "chat:user" -> 最近一次开票 unix
	voteStartAtChat = map[int64][]int64{} // chatID -> 窗口内开票时间戳
	voteStartLogAt  = map[int64]int64{}   // chatID -> 最近一次抑制日志 unix（限频一行）
)

// ResetVoteStartStateForTest 清空发起点限流状态（测试隔离用；生产代码不调用）。
func ResetVoteStartStateForTest() {
	voteStartMu.Lock()
	voteStartAtUser = map[string]int64{}
	voteStartAtChat = map[int64][]int64{}
	voteStartLogAt = map[int64]int64{}
	voteStartMu.Unlock()
}

// voteStartGate 判断是否允许在该群为目标用户**发起**投票；允许时登记本次开票。
// 被抑制时返回 (false, 原因)；原因用于一行限频日志与非投票兜底路径。
func voteStartGate(chatID, userID int64, policy common.PunishmentSettings, userName string) (bool, string) {
	now := time.Now().Unix()
	key := fmt.Sprintf("%d:%d", chatID, userID)
	voteStartMu.Lock()
	defer voteStartMu.Unlock()

	cooldown := int64(policy.VoteUserCooldownSeconds)
	if cooldown > 0 {
		if last, ok := voteStartAtUser[key]; ok && now-last < cooldown {
			return false, fmt.Sprintf("目标用户冷却中（%ds 内已开过票）", cooldown)
		}
	}
	window := int64(policy.VoteGroupBurstWindowSeconds)
	limit := policy.VoteGroupBurstLimit
	if window > 0 && limit > 0 {
		kept := voteStartAtChat[chatID][:0]
		for _, ts := range voteStartAtChat[chatID] {
			if now-ts < window {
				kept = append(kept, ts)
			}
		}
		if len(kept) >= limit {
			voteStartAtChat[chatID] = kept
			return false, fmt.Sprintf("本群投票突发上限（%d 张 / %ds）", limit, window)
		}
		voteStartAtChat[chatID] = append(kept, now)
	}
	voteStartAtUser[key] = now
	return true, ""
}

// logVoteStartSuppressed 限频打一行日志（同一群最多 60s 一行），说明"因何未开票"。
func logVoteStartSuppressed(chatID, userID int64, userName, reason string) {
	now := time.Now().Unix()
	voteStartMu.Lock()
	last := voteStartLogAt[chatID]
	if now-last < 60 {
		voteStartMu.Unlock()
		return
	}
	voteStartLogAt[chatID] = now
	voteStartMu.Unlock()
	log.Printf("[投票] 未发起投票: %s(%d) in %s | %s（该消息仍走复核档非投票路径）", userName, userID, common.GetGroupName(chatID), reason)
}

// findVoteKeyByMsg 通过消息 ID 查找投票。
//
// R120：本函数**只返回未关闭的投票**——两条路径判据一致（快路径与 O(n) 兜底都检查
// `!v.IsClosed`）。因此"已关闭"的投票一律返回未找到，调用方统一提示「该投票已过期」；
// 「该投票已结束」只在竞态窗口（本函数返回后、再次读取前投票被关闭）出现。
// 这是用户批准的唯一行为变更（R120）。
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
		if v.ChatID == chatID && v.MessageID == msgID && !v.IsClosed {
			// Index writes require the exclusive lock; the fallback is only for
			// legacy/restarted state and the next lookup will still be O(n) if a
			// concurrent writer wins. Correctness is preserved either way.
			// R120：兜底同样跳过已关闭投票，保证与快路径同判据（文案统一为"已过期"）。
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
	facts := voteVerdictFacts{SpamVotes: len(v.SpamVotes), CleanVotes: len(v.CleanVotes), AdminVoters: len(v.AdminVoters)}
	reviewScore := v.ReviewScore
	delete(votes, key)
	removeVoteMessageIndexLocked(key, msgID)
	votesMu.Unlock()
	clearVoteClaims(key)

	// 删除投票消息
	if msgID > 0 {
		tgapi.EnqueueDelete(bot, chatID, msgID, tgapi.DeleteReasonVote)
	}

	// Human verdicts do not re-enter automatic scoring, but their Telegram
	// enforcement now has the same single punishment owner as automatic rules.
	// The owner rechecks the injected admission gate before a permanent ban.
	evidence := voteEvidence(v.MsgText)
	if v.ReviewSource != "" && v.ReviewReason != "" {
		evidence.Reason += fmt.Sprintf("；%s（预审）：%s", v.ReviewSource, v.ReviewReason)
	}
	trace := voteTrace(v)

	// R114 §1 跨群永久封禁护栏：投票 spam 裁决只有满足"实锤证据"或"不同管理员
	// 确认数达标"才扇出跨群；否则仅本群处置，并在事件里记录抑制原因。
	policy := common.GetEffectivePolicy(chatID).Punishment
	hard, hardReason := voteHardEvidence(v)
	// R114 产品决策（2026-10-18）：跨群扇出只走实锤证据（管理员确认数分支不可达，已删除）。
	crossGroup, crossReason := voteCrossGroupDecision(policy.CrossGroupBan, hard, hardReason)
	// R114 §1.4 可追溯性：裁决事件带票数、管理员数、跨群是否被抑制及原因。
	detail := fmt.Sprintf("voteVerdict=spam;spamVotes=%d;cleanVotes=%d;adminVoters=%d;reviewScore=%d;crossGroup=%t;reason=%s",
		facts.SpamVotes, facts.CleanVotes, facts.AdminVoters, reviewScore, crossGroup, crossReason)
	if !crossGroup {
		detail += ";crossGroupSuppressed=true"
	}
	trace.DecisionEventID = telemetry.RecordEvent(telemetry.Event{Type: "decision", ChatID: chatID, UserID: targetUserID, Action: "vote_spam", Outcome: "queued", Detail: detail,
		CorrelationID: trace.CorrelationID, PolicyVersion: trace.PolicyVersion, StrategyFingerprint: trace.StrategyFingerprint,
		Payload: map[string]any{"ruleId": "vote.spam", "label": evidence.Source}})
	pending := punish.EnforceVoteSpamWithOptions(bot, chatID, targetUserID, evidence.Reason, trace,
		punish.VoteEnforcementOptions{CrossGroup: crossGroup}).Pending

	// Vote outcomes include the message's profile/history context. Apply this
	// verdict only to the current reviewed event; do not teach text-only models
	// or cache it by text for unrelated users/messages.
	verdictAction := "已封禁"
	if pending {
		verdictAction = "审核期间已禁言"
	}
	txt := buildModerationNotice("🚨 <b>投票决定</b>", verdictAction, targetName, "ad", evidence, false)
	tgapi.EnqueueText(bot, chatID, txt, "HTML", common.DeleteDelay, tgapi.DeleteReasonBotMessage)
	telemetry.RecordEvent(telemetry.Event{Type: "review_verdict", ChatID: chatID, UserID: targetUserID, Action: "spam", Outcome: "human_confirmed", Detail: detail,
		CorrelationID: trace.CorrelationID, PolicyVersion: trace.PolicyVersion, StrategyFingerprint: trace.StrategyFingerprint})
	if !crossGroup {
		log.Printf("[投票] 跨群扇出已抑制 chat=%d user=%d spamVotes=%d adminVoters=%d reason=%s",
			chatID, targetUserID, facts.SpamVotes, facts.AdminVoters, crossReason)
	}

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
	trace := voteTrace(v)
	delete(votes, key)
	removeVoteMessageIndexLocked(key, msgID)
	votesMu.Unlock()
	clearVoteClaims(key)

	// 删除投票消息
	if msgID > 0 {
		tgapi.EnqueueDelete(bot, chatID, msgID, tgapi.DeleteReasonVote)
	}

	pending := admission.IsPendingForGroup(targetUserID, chatID)
	if pending {
		// 投票判定不能绕过全局入群审核；继续禁言，待任一群验证码通过后
		// admission.MarkVerified 统一解除所有关联群的禁言。
		admission.QueuePendingMute(bot, targetUserID, chatID, "captcha-pending-vote-clean")
	} else {
		// 解除禁言也进入同一动作队列，和封禁/禁言使用统一重试口径。
		tgapi.EnqueueUnrestrictWithTrace(bot, chatID, targetUserID, "vote_clean", trace)
	}

	// A clean vote releases this event's restriction only. It neither creates a
	// text-wide allow rule nor erases independent account-history evidence.

	resultText := "已解除禁言"
	if pending {
		resultText = "审核期间继续禁言，验证通过后自动恢复"
	}
	txt := fmt.Sprintf("✅ <b>投票决定：正常</b>\n\n用户 %s 的消息已删除，%s。\n⚠️ 提醒：此类短词疑似垃圾试探内容，请勿再发送，否则将封禁。", html.EscapeString(targetName), resultText)
	tgapi.EnqueueText(bot, chatID, txt, "HTML", common.DeleteDelay, tgapi.DeleteReasonBotMessage)
	telemetry.RecordEvent(telemetry.Event{Type: "decision", ChatID: chatID, UserID: targetUserID, Action: "vote_clean", Outcome: "queued", Detail: resultText,
		CorrelationID: trace.CorrelationID, PolicyVersion: trace.PolicyVersion, StrategyFingerprint: trace.StrategyFingerprint})
	telemetry.RecordEvent(telemetry.Event{Type: "review_verdict", ChatID: chatID, UserID: targetUserID, Action: "clean", Outcome: "human_confirmed",
		CorrelationID: trace.CorrelationID, PolicyVersion: trace.PolicyVersion, StrategyFingerprint: trace.StrategyFingerprint})
}

// CleanExpiredVotes 清理过期投票（定时任务调用）
func CleanExpiredVotes(bot *tgbotapi.BotAPI) {
	type expired struct {
		chatID   int64
		userID   int64
		userName string
		msgID    int
		spam     int
		clean    int
		trace    tgapi.ActionTrace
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
			toClean = append(toClean, expired{chatID, userID, userName, msgID, len(v.SpamVotes), len(v.CleanVotes), voteTrace(v)})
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
			// R121 P1：与 voteTimeout 共用同一超时处置实现（重启兜底不得回退旧语义）。
			resolveExpiredVote(bot, e.chatID, e.userID, e.userName, e.msgID, e.spam, e.clean, e.trace, "vote_expired")
		}(e)
	}
}
