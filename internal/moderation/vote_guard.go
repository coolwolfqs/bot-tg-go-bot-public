package moderation

// R114 §1：投票护栏（REVIEW-BOT A3/B1）。
//
// 背景：R113 之前 canVote 只拦"已投过/被审人本人"，任意群成员（含刚入群、
// 未过验证的账号）凑够 vote_limit 票即可触发跨群永久封禁；同一个人连点、
// 同一群短时间爆发式投票都没有限制。本文件实现三件事：
//
//	1) 投票人资格：管理员（admin_cache 认定）始终可投；普通成员必须已通过入群
//	   验证且入群满 vote_min_member_days 天（按 first_seen 记录）。
//	2) 速率：同一用户同群 vote_user_cooldown_seconds 内只能投 1 票；单群
//	   vote_group_burst_window_seconds 窗口内超过 vote_group_burst_limit 票后
//	   该群进入群级冷却（管理员不受群级突发限制，保证"管理员始终可投"）。
//	3) 跨群扇出护栏：投票产生的 spam 裁决**只有带实锤证据**时才扇出跨群
//	   （R114 产品决策 2026-10-18：管理员一票即定案，确认数门槛不可达，故不引入）；
//	   否则仅本群处置（detail 记录 crossGroupSuppressed + no_hard_evidence）。
//
// 全部判定都是纯逻辑（依赖以参数注入），便于单测；fail-closed：任何"无法确认"
// 的身份一律按普通成员处理。

import (
	"fmt"
	"sync"
	"time"

	"tg-go-bot/internal/admission"
	"tg-go-bot/internal/common"
)

// ── 资格判定 ──────────────────────────────────────────────

// voteEligibilityInputs 资格判定的输入（生产与测试注入不同来源）。
type voteEligibilityInputs struct {
	IsAdmin       bool
	AdminKnown    bool
	Verified      bool
	FirstSeenUnix int64 // 0 = 从未记录
	Now           time.Time
	MinMemberDays int
}

// voteEligibility 返回 (拒绝提示, 是否允许)。管理员始终允许；普通成员必须
// 已验证且入群满 N 天。无法确认身份（AdminKnown=false）时按普通成员处理。
func voteEligibility(in voteEligibilityInputs) (string, bool) {
	if in.AdminKnown && in.IsAdmin {
		return "", true
	}
	if !in.Verified {
		return "新成员需先完成入群验证才能参与裁决", false
	}
	minDays := in.MinMemberDays
	if minDays <= 0 {
		minDays = common.DefaultVoteMinMemberDays
	}
	if in.FirstSeenUnix <= 0 {
		// 没有首见记录（持久化缺失/启动初期）→ 保守拒绝：无法证明入群时长。
		return fmt.Sprintf("尚无法确认你的入群时长，暂不能参与裁决（需入群满 %d 天）", minDays), false
	}
	age := in.Now.Sub(time.Unix(in.FirstSeenUnix, 0))
	if age < time.Duration(minDays)*24*time.Hour {
		return fmt.Sprintf("入群未满 %d 天的成员暂不能参与裁决，请稍后再试", minDays), false
	}
	return "", true
}

// voteEligibilityForChat 生产入口：身份取 admin_cache，验证状态取 admission，
// 入群时长取 first_seen 记录（全部内存查询，不产生 Telegram 请求）。
func voteEligibilityForChat(chatID, userID int64, minMemberDays int) (string, bool) {
	isAdmin, known := IsChatAdminCached(chatID, userID)
	return voteEligibility(voteEligibilityInputs{
		IsAdmin:       isAdmin,
		AdminKnown:    known,
		Verified:      admission.IsVerified(userID),
		FirstSeenUnix: firstSeenTsForChat(userID, chatID),
		Now:           time.Now(),
		MinMemberDays: minMemberDays,
	})
}

// ── 速率护栏 ──────────────────────────────────────────────

// voteRateGate 投票速率状态（内存；进程重启即重置，属于可接受的弱约束）。
type voteRateGate struct {
	mu           sync.Mutex
	now          func() time.Time
	userCooldown time.Duration
	burstLimit   int
	burstWindow  time.Duration

	lastUserVote       map[string]time.Time
	burst              map[int64][]time.Time
	groupCooldownUntil map[int64]time.Time
}

func newVoteRateGate(now func() time.Time) *voteRateGate {
	if now == nil {
		now = time.Now
	}
	return &voteRateGate{
		now:                now,
		lastUserVote:       map[string]time.Time{},
		burst:              map[int64][]time.Time{},
		groupCooldownUntil: map[int64]time.Time{},
	}
}

var voteRate = newVoteRateGate(time.Now)

// allow 检查一次投票点击是否被速率护栏放行。返回 (拒绝提示, 是否放行)。
// isAdmin=true 时**不受任何速率限制**（用户级冷却与群级突发都跳过）——与"管理员
// 一票定案"一致；重复点击的幂等由 claimVote / 投票关闭状态保证。
func (g *voteRateGate) allow(chatID, userID int64, policy common.PunishmentSettings, isAdmin bool) (string, bool) {
	if g == nil {
		return "", true
	}
	now := g.now()
	cooldown := time.Duration(policy.VoteUserCooldownSeconds) * time.Second
	if policy.VoteUserCooldownSeconds <= 0 {
		cooldown = time.Duration(common.DefaultVoteUserCooldownSeconds) * time.Second
	}
	window := time.Duration(policy.VoteGroupBurstWindowSeconds) * time.Second
	if policy.VoteGroupBurstWindowSeconds <= 0 {
		window = time.Duration(common.DefaultVoteGroupBurstWindowSeconds) * time.Second
	}
	limit := policy.VoteGroupBurstLimit
	if limit <= 0 {
		limit = common.DefaultVoteGroupBurstLimit
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	// 管理员始终可投：不受同人冷却与群级突发限制（重复点击由 claimVote/投票
	// 关闭状态保证幂等，不需要速率闸门）。
	if isAdmin {
		return "", true
	}
	if last, ok := g.lastUserVote[voteKey(chatID, userID)]; ok {
		if elapsed := now.Sub(last); elapsed < cooldown {
			return fmt.Sprintf("投票太频繁，请 %d 秒后再试", int((cooldown-elapsed).Seconds())+1), false
		}
	}
	if until, ok := g.groupCooldownUntil[chatID]; ok {
		if now.Before(until) {
			return fmt.Sprintf("本群投票过于频繁，请 %d 秒后再试", int(until.Sub(now).Seconds())+1), false
		}
		delete(g.groupCooldownUntil, chatID)
	}
	recent := g.pruneBurstLocked(chatID, now, window)
	if len(recent) >= limit {
		g.groupCooldownUntil[chatID] = now.Add(window)
		return fmt.Sprintf("本群投票过于频繁，请 %d 秒后再试", int(window.Seconds())), false
	}
	return "", true
}

// record 记录一次"已计入"的投票（被拒绝的点击不记录，因此不消耗额度）。
func (g *voteRateGate) record(chatID, userID int64, policy common.PunishmentSettings) {
	if g == nil {
		return
	}
	now := g.now()
	window := time.Duration(policy.VoteGroupBurstWindowSeconds) * time.Second
	if policy.VoteGroupBurstWindowSeconds <= 0 {
		window = time.Duration(common.DefaultVoteGroupBurstWindowSeconds) * time.Second
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lastUserVote[voteKey(chatID, userID)] = now
	recent := g.pruneBurstLocked(chatID, now, window)
	g.burst[chatID] = append(recent, now)
}

// pruneBurstLocked 丢弃窗口外的突发记录（调用方必须持有 g.mu）。
func (g *voteRateGate) pruneBurstLocked(chatID int64, now time.Time, window time.Duration) []time.Time {
	recent := g.burst[chatID][:0]
	for _, ts := range g.burst[chatID] {
		// 窗口边界上的记录视为已过期：否则冷却到期瞬间旧票仍占满额度，
		// 会立刻再次触发群级冷却（测试 TestVoteRateGateGroupBurstTriggersCooldown）。
		if now.Sub(ts) < window {
			recent = append(recent, ts)
		}
	}
	g.burst[chatID] = recent
	return recent
}

// resetVoteRateForTest 清空速率状态（仅测试使用）。
func resetVoteRateForTest() {
	voteRate = newVoteRateGate(time.Now)
}

// ── 跨群扇出护栏 ──────────────────────────────────────────

// voteHardEvidenceConfidence 实锤关键词阈值：与 MODERATION_RULES §7 的
// "≥0.85 强信号/实锤"口径一致。
const voteHardEvidenceConfidence = 0.85

// voteVerdictFacts 一次投票裁决的可追溯事实（进运行事件 detail）。
type voteVerdictFacts struct {
	SpamVotes   int
	CleanVotes  int
	AdminVoters int
}

// voteHardEvidence 判定裁决是否带实锤证据：消息本身命中 ≥0.85 的本地关键词，
// 或创建投票时的预审证据分数 ≥85（punish 的 restrict 档）。
func voteHardEvidence(v *common.VoteState) (bool, string) {
	if v == nil {
		return false, ""
	}
	if kw := localKeywordMatch(normalizeForDetection(v.MsgText)); kw != nil && kw.Confidence >= voteHardEvidenceConfidence {
		return true, fmt.Sprintf("local_keyword=%s %.2f", kw.Category, kw.Confidence)
	}
	if v.ReviewScore >= 85 {
		return true, fmt.Sprintf("pre_review_score=%d", v.ReviewScore)
	}
	return false, ""
}

// voteCrossGroupDecision 决定投票 spam 裁决是否扇出跨群。
//
// R114 产品决策（用户 2026-10-18）：跨群永久封禁**只走实锤证据**——管理员一票
// 即定案并关闭投票，"多名管理员确认"分支在产品流程里不可达，因此不引入
// vote_admin_confirmations_required 配置，也不保留该分支。
//
// 顺序（fail-closed）：
//  1. 群策略 punishment.cross_group_ban=false（含 delete_only 模板）→ 永不扇出；
//  2. 裁决带实锤证据（关键词 ≥0.85 或预审分数 ≥85）→ 允许跨群；
//  3. 否则抑制，仅本群处置（detail 记 no_hard_evidence）。
//
// 未来若产品要做"管理员确认窗口"（点击后投票保持开放等待更多管理员确认），
// 需重新引入 vote_admin_confirmations_required 并在本函数恢复确认数分支。
func voteCrossGroupDecision(crossGroupBan, hardEvidence bool, hardReason string) (bool, string) {
	if !crossGroupBan {
		return false, "policy.cross_group_ban=false"
	}
	if hardEvidence {
		return true, "hard_evidence=" + hardReason
	}
	return false, "no_hard_evidence"
}
