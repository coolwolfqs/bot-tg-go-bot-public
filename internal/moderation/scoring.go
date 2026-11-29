package moderation

import (
	"fmt"
	"html"
	"log"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/admission"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
	"tg-go-bot/internal/risk"
	"tg-go-bot/internal/telemetry"
	"tg-go-bot/internal/tgapi"
)

// noBanHandling controls only how an otherwise high-confidence automatic
// score is rendered in a NoBan group.  It is deliberately not a score rule:
// NoBan is a group-policy gate owned by common.
type noBanHandling uint8

const (
	// noBanDeleteNotice preserves the existing high-confidence behavior: delete
	// the message and explain the decision without consuming the warning budget.
	noBanDeleteNotice noBanHandling = iota
	// noBanWarn converts a review path to the existing delete-and-warn flow.
	noBanWarn
)

// scoredDecisionRequest is the only automatic bridge from a rule result to
// Telegram side effects.  Rule detectors populate a pure risk.Signal; this
// executor applies non-score safety gates, then calls punish/tgapi through
// their narrow public APIs.
type scoredDecisionRequest struct {
	bot         *tgbotapi.BotAPI
	msg         *tgbotapi.Message
	chatID      int64
	userID      int64
	userName    string
	text        string
	category    string
	repeatCount int
	signal      risk.Signal
	signals     []risk.Signal
	evidence    moderationEvidence

	// Review context belongs to the moderation/vote domain, not risk.
	voteText            string
	historyLen          int
	usernameRisk        int
	isForward           bool
	tag                 string
	noBan               noBanHandling
	skipProfileContext  bool
	allowTextCache      bool // 仅内容自证型 AI 判定允许写入全局文本缓存，防止账号/上下文信号污染文本缓存
	correlationID       string
	strategyFingerprint string
}

func messageID(msg *tgbotapi.Message) int {
	if msg == nil {
		return 0
	}
	return msg.MessageID
}

// submitScoredDecision is intentionally small: rule scoring decides the
// automatic tier, while admission and group policy decide whether that tier is
// allowed to mutate Telegram state in this chat.
func submitScoredDecision(request scoredDecisionRequest) bool {
	if request.correlationID == "" {
		request.correlationID = newModerationCorrelationID()
	}
	if request.strategyFingerprint == "" {
		request.strategyFingerprint = StrategyFingerprint()
	}
	signals := append([]risk.Signal(nil), request.signals...)
	if request.signal.RuleID != "" || request.signal.Points != 0 {
		signals = append(signals, request.signal)
	}
	// R152（P0-2）：将在 NoBan 群（如中国 China）24h 内多次违规的账号风险记忆
	// 共享到其他托管群，作为独立风险信号叠加（不单独触发处置，仅抬高可疑消息的复核/拦截权重）。
	if len(signals) > 0 && !noBanGroup(request.chatID) {
		if cgSig, ok := crossGroupRiskSignal(request.userID, request.chatID, request.category); ok {
			signals = append(signals, cgSig)
		}
	}
	assessment := risk.DefaultPolicy().Assess(signals...)
	telemetry.RecordEvent(telemetry.Event{
		Type: "scoring", Action: "final", Outcome: string(assessment.Disposition),
		ChatID: request.chatID, UserID: request.userID, MessageID: messageID(request.msg),
		CorrelationID: request.correlationID, PolicyVersion: assessment.PolicyVersion,
		StrategyFingerprint: request.strategyFingerprint,
	})
	if assessment.Disposition == risk.Allow {
		return false
	}
	request.evidence = evidenceWithAssessment(request.evidence, assessment)

	// Entry review is not a moderation rule.  It must take precedence over all
	// automatic score outcomes, including a cached high-confidence result.
	if admission.IsPendingForGroup(request.userID, request.chatID) {
		executePendingScoreGate(request, assessment)
		return true
	}

	if noBanGroup(request.chatID) {
		if assessment.Disposition == risk.Restrict && request.noBan == noBanDeleteNotice {
			executeNoBanRestrictionNotice(request, assessment)
			return true
		}
		// Review and warn paths have historically used the warning workflow in a
		// NoBan group.  Keeping that distinction avoids silently changing the
		// warning/escalation semantics while removing direct side-effect branches.
		executeScoredWarning(request, assessment)
		return true
	}

	switch assessment.Disposition {
	case risk.Warn:
		executeScoredWarning(request, assessment)
	case risk.Review:
		executeScoredReview(request, assessment)
	case risk.Restrict:
		executeScoredRestriction(request, assessment)
	}
	return true
}

func executePendingScoreGate(request scoredDecisionRequest, assessment risk.Assessment) {
	if id := messageID(request.msg); id > 0 {
		deleteMessageWithRetry(request.bot, request.chatID, id)
	}
	admission.QueuePendingMute(request.bot, request.userID, request.chatID, "captcha-pending-score")
	txt := fmt.Sprintf("⏳ 用户 %s 尚未完成入群验证，审核期间仅保持禁言；任一关联群验证通过后将自动恢复。", html.EscapeString(request.userName))
	tgapi.EnqueueText(request.bot, request.chatID, txt, "", common.DeleteDelay, tgapi.DeleteReasonBotMessage)
	telemetry.RecordEvent(telemetry.Event{
		Type: "decision", ChatID: request.chatID, UserID: request.userID, MessageID: messageID(request.msg),
		Action: "restrict", Outcome: "queued", Detail: "captcha_pending_score:" + string(assessment.Disposition),
		CorrelationID: request.correlationID, PolicyVersion: assessment.PolicyVersion,
		StrategyFingerprint: request.strategyFingerprint,
		Payload:             scoredPayloadWithContext(request, assessment),
	})
}

func executeNoBanRestrictionNotice(request scoredDecisionRequest, assessment risk.Assessment) {
	deleteMessageWithRetry(request.bot, request.chatID, messageID(request.msg))
	warnTxt := buildModerationNotice("⚠️ <b>自动审核</b>", "消息已删除", request.userName, request.category, request.evidence, true)
	tgapi.EnqueueText(request.bot, request.chatID, warnTxt, "HTML", common.DeleteDelay, tgapi.DeleteReasonBotMessage)
	log.Printf("[评分审核] %s(%d) in %s -> %s(score=%d, repeat=%d, NoBan) | %s",
		request.userName, request.userID, common.GetGroupName(request.chatID), request.category,
		assessment.Score, request.repeatCount, truncate(request.text, 80))
	telemetry.RecordEvent(telemetry.Event{
		Type: "decision", ChatID: request.chatID, UserID: request.userID, MessageID: messageID(request.msg),
		Action: "warn", Outcome: "queued", Detail: scoredDetail(request.evidence, assessment),
		CorrelationID: request.correlationID, PolicyVersion: assessment.PolicyVersion,
		StrategyFingerprint: request.strategyFingerprint,
		Payload:             scoredPayloadWithContext(request, assessment),
	})
	recordWordPatternHits(request.evidence.MatchedTerms)
	recordFamilySpamHit(request.userID, request.userName)
	maybeApplyNoBanCooldownMute(request, assessment, true)
}

// ── R121 P3：警告升级闩锁 ──────────────────────────────────
//
// 生产证据：4.3 天内 519 次升级来自 36 个用户（单人最多 60 次）；NoBan 群永不封禁 →
// 计数长期 ≥ 阈值 → 每条 warn 档消息都再触发一次升级，并把本应走复核/投票的 score=50
// 证据抢跑成"删+警告"（241/254）。R121 起：升级一次后把计数归零并加冷却，
// 保证"每累计到阈值只升级一次"。

const warnEscalationCooldown = 10 * time.Minute

var (
	warnEscalationMu sync.Mutex
	warnEscalationAt = map[int64]int64{} // userID -> 最近一次升级 unix
)

// warnEscalationLatched 报告该用户是否仍在升级冷却中。
func warnEscalationLatched(userID int64) bool {
	warnEscalationMu.Lock()
	defer warnEscalationMu.Unlock()
	last, ok := warnEscalationAt[userID]
	return ok && time.Since(time.Unix(last, 0)) < warnEscalationCooldown
}

// warnEscalationDue 判断本次是否应升级：计数达阈值且不在冷却中。
// 为 true 时**同时**落闩锁并把警告计数归零（每累计到阈值只升级一次）。
func warnEscalationDue(userID int64, count, threshold int) bool {
	if threshold <= 0 || count < threshold {
		return false
	}
	if warnEscalationLatched(userID) {
		return false
	}
	warnEscalationMu.Lock()
	warnEscalationAt[userID] = time.Now().Unix()
	warnEscalationMu.Unlock()
	punish.ClearWarnCount(userID)
	return true
}

// resetWarnEscalationForTest 清空升级闩锁（测试隔离用；生产代码不调用）。
func resetWarnEscalationForTest() {
	warnEscalationMu.Lock()
	warnEscalationAt = map[int64]int64{}
	warnEscalationMu.Unlock()
}

func executeScoredWarning(request scoredDecisionRequest, assessment risk.Assessment) {
	started := time.Now()
	incStats(&statsWarns)
	threshold := common.GetEffectivePolicy(request.chatID).Punishment.WarnBanThreshold
	warnCount := punish.BumpWarnCount(request.userID)
	// R121 P3：闩锁判定（达阈值 + 不在冷却）→ 升级并把计数归零；冷却内不再重复升级，
	// 走下方普通警告路径（删除+提示），避免 NoBan 群每条消息都升级。
	if warnEscalationDue(request.userID, warnCount, threshold) {
		escalation := ruleEvidence("累计警告升级规则", fmt.Sprintf("同类违规警告达到 %d 次，升级为禁言", threshold))
		log.Printf("[评分警告升级] %s(%d) in %s 自动警告累计%d次 -> 高置信处置 | %s",
			request.userName, request.userID, common.GetGroupName(request.chatID), threshold, truncate(request.text, 30))
		submitScoredDecision(scoredDecisionRequest{
			bot: request.bot, msg: request.msg, chatID: request.chatID, userID: request.userID,
			userName: request.userName, text: request.text, category: request.category, evidence: escalation,
			signal: restrictSignal(escalation, request.category), noBan: noBanDeleteNotice,
			correlationID:       request.correlationID,
			strategyFingerprint: request.strategyFingerprint,
		})
		return
	}

	deleteMessageWithRetry(request.bot, request.chatID, messageID(request.msg))
	warnTxt := "⚠️ 检测到疑似违规内容，已删除。\n请遵守群规，避免再次发送类似内容。"
	if reason := strings.TrimSpace(request.evidence.Reason); reason != "" {
		warnTxt = "⚠️ " + reason + "\n已删除该消息。请遵守群规，避免再次发送类似内容。"
	}
	tgapi.EnqueueText(request.bot, request.chatID, warnTxt, "", common.DeleteDelay, tgapi.DeleteReasonBotMessage)
	log.Printf("[评分警告] %s(%d) in %s -> score=%d | %s",
		request.userName, request.userID, common.GetGroupName(request.chatID), assessment.Score, truncate(request.text, 30))
	telemetry.RecordEvent(telemetry.Event{
		Type: "decision", ChatID: request.chatID, UserID: request.userID, MessageID: messageID(request.msg),
		Action: "warn", Outcome: "queued", Duration: time.Since(started).Milliseconds(), Detail: scoredDetail(request.evidence, assessment),
		CorrelationID: request.correlationID, PolicyVersion: assessment.PolicyVersion,
		StrategyFingerprint: request.strategyFingerprint,
		Payload:             scoredPayloadWithContext(request, assessment),
	})
	if noBanGroup(request.chatID) {
		maybeApplyNoBanCooldownMute(request, assessment, false)
	}
}

// ── R123 方案 A：弱证据不再发起社区投票 ──────────────────────────────
//
// 生产依据（docs/DEPLOY-RECORD-R121.md §6）：弱证据档（review 档 50 分信号，如
// content.review / ai.classification / ai.fallback）占全部投票 253/391 ≈ 65%，人工裁决
// 率仅 12% 且**无一条 clean 裁决**；R121 上线后超时 hold 已归零 → 这些投票卡片纯噪声。
// R123 起：仅为弱证据时不开票，改走既有「删除 + 警告 + 计入升级」（executeScoredWarning）。

// voteMinEvidenceScore 是"值得发起社区投票"的证据下限：低于它的评分一律不开票、
// 改走「删除 + 警告 + 计入升级」（executeScoredWarning）。
//
// R126：60 → 80（用户批准）。依据（R123 上线后 3.85h 生产窗口）：
//   - R123 后全部剩余投票（7 次）都来自 keyword.ac **score=70–78**（唯一投票发动机）；
//   - 历史裁决：score 70 → 62 次投票（11 spam / **0 clean** / 43 超时）；
//     score 78 → 17 次（0 spam / **0 clean** / 12 超时）——该 band **零 clean 裁决**、
//     确认率仅 ≈18%，投票卡片是纯噪声；且这些 case 的即时处置早已由其它规则完成。
//   - 取 80 的依据：策略分档 WarnAt=40 / ReviewAt=50 / RestrictAt=85。80 与 85 之间只隔
//     一个档位，意味着"接近实锤"的证据才值得占用群友的注意力；<80（含 70–79 中置信
//     keyword.ac）统一降级为删除+警告，代价是 mid-confidence 案例不再被禁言（用户明确接受）。
//   - 保留投票：keyword.ac ≥80、content.probe 85 等非弱证据，以及既有"对已封禁用户"等
//     必要投票路径（bio.go 画像网络降级）。
//
// 判定只看分数构成（最终评分 + 各信号 Points），**不硬编码规则名清单**，新增/调整规则
// 无需改本函数。
const voteMinEvidenceScore = 80

// shouldStartVote 依据**最终评分与信号构成**判定复核档是否应发起投票（R123 / R126）：
//   - 最终评分 ≥ voteMinEvidenceScore（含多信号叠加跨档）→ 投票；
//   - 任一单信号 Points ≥ voteMinEvidenceScore（如 keyword.ac ≥80、content.probe 85）→ 投票；
//   - 其余（全部信号都低于 80，含 70–79 中置信档）→ 不投票，改走删除+警告+计入升级。
func shouldStartVote(signals []risk.Signal, score int) bool {
	return shouldStartVoteWithFloor(signals, score, voteMinEvidenceScore)
}

func shouldStartVoteWithFloor(signals []risk.Signal, score int, floor int) bool {
	if floor <= 0 {
		floor = voteMinEvidenceScore
	}
	if score >= floor {
		return true
	}
	for _, signal := range signals {
		if signal.Points >= floor {
			return true
		}
	}
	return false
}

// logWeakEvidenceNoVote 限频记录"弱证据不开票"（同群 60s 一行），便于上线后对账。
func logWeakEvidenceNoVote(request scoredDecisionRequest, assessment risk.Assessment, floor int) {
	logVoteStartSuppressed(request.chatID, request.userID, request.userName,
		fmt.Sprintf("未达投票证据门槛（score=%d < %d 且无更高分信号叠加），已按删除+警告处置", assessment.Score, floor))
}

func executeScoredReview(request scoredDecisionRequest, assessment risk.Assessment) {
	// R123/R149：仅为弱证据时不进入投票流程（不 hold、不发投票卡片、不写"vote"决策事件），
	// 直接走既有警告路径（删除 + 警告 + 计入升级）。门槛可由群级/系统策略 vote_evidence_floor 配置（默认 80）。
	floor := common.GetEffectivePolicy(request.chatID).Punishment.VoteEvidenceFloor
	if floor <= 0 {
		floor = voteMinEvidenceScore
	}
	if !shouldStartVoteWithFloor(assessment.Signals, assessment.Score, floor) {
		logWeakEvidenceNoVote(request, assessment, floor)
		executeScoredWarning(request, assessment)
		return
	}
	tag := strings.TrimSpace(request.tag)
	if tag == "" {
		tag = "score_review"
	}
	trace := scoredActionTrace(request, assessment)
	punish.HoldForReviewWithTrace(request.bot, request.chatID, request.userID, tag, trace)
	var bioScore int
	var bioReasons []string
	if shouldResolveReviewProfile(request) {
		_, bioScore, bioReasons = resolveBioForUncertain(request.bot, request.userID, request.text, request.historyLen, request.usernameRisk, request.repeatCount, request.isForward)
		if bioScore >= 75 {
			markBioAction(request.userID)
		}
	}
	voteText := request.voteText
	if voteText == "" {
		voteText = request.text
	}
	log.Printf("[评分复核] %s(%d) in %s -> score=%d | %s",
		request.userName, request.userID, common.GetGroupName(request.chatID), assessment.Score, truncate(request.text, 30))
	telemetry.RecordEvent(telemetry.Event{
		Type: "decision", ChatID: request.chatID, UserID: request.userID, MessageID: messageID(request.msg),
		Action: "vote", Outcome: "queued", Detail: scoredDetail(request.evidence, assessment),
		CorrelationID: request.correlationID, PolicyVersion: assessment.PolicyVersion,
		StrategyFingerprint: request.strategyFingerprint,
		Payload:             scoredPayloadWithContext(request, assessment),
	})
	// R121 P2：投票发起点被冷却/突发上限抑制时**不得静默丢弃**——改走复核档的既有
	// 非投票路径（删除 + 警告 + 计入升级），限流日志已由 startVoteWithTrace 打出一行。
	if !startVoteWithTrace(request.bot, request.chatID, request.userID, request.userName, messageID(request.msg), voteText, bioHint(bioScore, bioReasons), trace, request.evidence) {
		executeScoredWarning(request, assessment)
	}
}

func shouldResolveReviewProfile(request scoredDecisionRequest) bool {
	return !request.skipProfileContext
}

// shouldCacheRestrictedText 严格限定哪些自动处置文案可以写入全局纯文本 verdictCacheInst（R146 防缓存投毒）：
// 账号签名（profile.account-signature）、简介（profile.bio）、警告升级、短词试探、转发行为、联合评分等
// 均依赖发送者账号或行为上下文，其发送的正文可能是普通日常词（现网实锤：「我在啊」「随时出发」「玩的开」「情绪价值」）；
// 一旦按纯文本写入 0.95 垃圾缓存，1 小时内任何正常群友发同句都会被直接封禁。
// 因此只缓存**内容自证**的高置信规则（关键词/跨用户重复/多机器人提及/贝叶斯/满足条件的纯正文 AI）且正文 ≥6 字。
func shouldCacheRestrictedText(request scoredDecisionRequest, assessment risk.Assessment) bool {
	text := strings.TrimSpace(request.text)
	if utf8.RuneCountInString(text) < 6 {
		return false
	}
	if strings.HasPrefix(text, "[纯图") || strings.HasPrefix(text, "[联系人名片]") {
		return false
	}
	// 若参与评分的信号包含账号/简介/行为升级/试探类规则，说明本次处置并非纯文本自证，不得入纯文本缓存。
	for _, sig := range assessment.Signals {
		switch sig.RuleID {
		case "profile.account-signature", "profile.bio", "context.new-account",
			"content.probe", "behavior.warning-escalation", "behavior.forward",
			"behavior.cross-group-risk", "behavior.noban-cooldown", "behavior.probe-watch",
			"behavior.family-cluster",
			"joint.account-content", "content.contact-card":
			return false
		}
	}
	switch ruleID(request.evidence) {
	case "keyword.ac", "behavior.repeat", "content.bot-invite", "content.bayes", "legacy.automatic":
		return true
	case "ai.classification":
		return request.allowTextCache
	default:
		return false
	}
}

func executeScoredRestriction(request scoredDecisionRequest, assessment risk.Assessment) {
	started := time.Now()
	incStats(&statsBans)
	// Automatic policy outcomes must not train the trusted fingerprint store.
	// Only human-confirmed spam verdicts enter that store; otherwise one false
	// positive can self-reinforce into future automatic restrictions.
	if shouldCacheRestrictedText(request, assessment) {
		verdictCacheInst.put(request.text, request.category, 0.95, request.evidence)
	}
	// R68/R146：恢复账号级前科记忆——曾被自动限制处置为 ad/porn 的账号，后续不再享受本地快放行，
	// 必须重新经过简介与 AI 多信号复核（前科本身不单独封禁，且确认解封时会通过 ReleaseUserAfterUnban 清除）。
	if request.userID > 0 && (request.category == "ad" || request.category == "porn") {
		markAdJudged(request.userID)
	}
	deleteMessageWithRetry(request.bot, request.chatID, messageID(request.msg))
	trace := scoredActionTrace(request, assessment)
	trace.DecisionEventID = telemetry.RecordEvent(telemetry.Event{
		Type: "decision", ChatID: request.chatID, UserID: request.userID, MessageID: messageID(request.msg),
		Action: "restrict", Outcome: "queued", Duration: time.Since(started).Milliseconds(), Detail: scoredDetail(request.evidence, assessment),
		CorrelationID: request.correlationID, PolicyVersion: assessment.PolicyVersion,
		StrategyFingerprint: request.strategyFingerprint,
		Payload:             scoredPayloadWithContext(request, assessment),
	})
	punish.EnforceAutomatic(request.bot, punish.AutomaticEnforcement{
		ChatID: request.chatID, UserID: request.userID, Category: request.category,
		Reason: request.evidence.Reason, Tag: "moderation-score",
		CrossGroup: common.GetEffectivePolicy(request.chatID).Punishment.CrossGroupBan,
		Trace:      trace,
	})
	warnTxt := buildModerationNotice("⚠️ <b>自动审核</b>", "已禁言", request.userName, request.category, request.evidence, false)
	tgapi.EnqueueText(request.bot, request.chatID, warnTxt, "HTML", common.DeleteDelay, tgapi.DeleteReasonBotMessage)
	log.Printf("[评分审核] %s(%d) in %s -> %s(score=%d, repeat=%d) | %s",
		request.userName, request.userID, common.GetGroupName(request.chatID), request.category,
		assessment.Score, request.repeatCount, truncate(request.text, 80))

	recordWordPatternHits(request.evidence.MatchedTerms)
	recordFamilySpamHit(request.userID, request.userName)
	recordGroupBurstRestrict(request.chatID, request.userID)
}

func scoredActionTrace(request scoredDecisionRequest, assessment risk.Assessment) tgapi.ActionTrace {
	return tgapi.ActionTrace{
		CorrelationID:       request.correlationID,
		PolicyVersion:       assessment.PolicyVersion,
		StrategyFingerprint: request.strategyFingerprint,
	}
}

func scoredDetail(evidence moderationEvidence, assessment risk.Assessment) string {
	parts := []string{strings.TrimSpace(evidence.RuleID), fmt.Sprintf("score=%d", assessment.Score), "disposition=" + string(assessment.Disposition)}
	if source := strings.TrimSpace(evidence.Source); source != "" {
		parts = append(parts, source)
	}
	return strings.Join(parts, ";")
}

// scoredPayload builds a privacy-safe structured attribution payload for decision
// telemetry so downstream appeal/audit analytics can correlate ruleID, score, and
// contributing evidenceRefs without parsing free-form strings.
func scoredPayload(evidence moderationEvidence, assessment risk.Assessment) map[string]any {
	primary := strings.TrimSpace(evidence.RuleID)
	seen := map[string]struct{}{}
	refs := make([]string, 0, len(assessment.Signals)+1)
	if primary != "" {
		seen[primary] = struct{}{}
		refs = append(refs, primary)
	}
	for _, sig := range assessment.Signals {
		id := strings.TrimSpace(sig.RuleID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		refs = append(refs, id)
	}
	payload := map[string]any{
		"ruleId":       primary,
		"score":        assessment.Score,
		"disposition":  string(assessment.Disposition),
		"evidenceRefs": refs,
	}
	if source := strings.TrimSpace(evidence.Source); source != "" {
		payload["label"] = source
	}
	if len(evidence.MatchedTerms) > 0 {
		terms := make([]string, len(evidence.MatchedTerms))
		copy(terms, evidence.MatchedTerms)
		payload["matchedTerms"] = terms
	}
	return payload
}

// scoredPayloadWithContext extends scoredPayload with a decision-time context
// snapshot (R174 Phase 1) so offline replay never leaks post-hoc account state.
func scoredPayloadWithContext(request scoredDecisionRequest, assessment risk.Assessment) map[string]any {
	payload := scoredPayload(request.evidence, assessment)
	if txt := strings.TrimSpace(request.text); txt != "" {
		payload["textExcerpt"] = truncate(txt, 240)
	}
	if name := strings.TrimSpace(request.userName); name != "" {
		payload["userName"] = truncate(name, 64)
	}
	if cat := strings.TrimSpace(request.category); cat != "" {
		payload["category"] = cat
	}
	payload["isForward"] = request.isForward || (request.msg != nil && isForwarded(request.msg))
	payload["isEdited"] = request.msg != nil && request.msg.EditDate > 0
	payload["hasPhoto"] = request.msg != nil && len(request.msg.Photo) > 0
	payload["historyLen"] = request.historyLen
	payload["repeatCount"] = request.repeatCount
	return payload
}
