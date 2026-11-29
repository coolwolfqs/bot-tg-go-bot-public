package moderation

import (
	"fmt"
	"log"
	"sync"
	"time"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
	"tg-go-bot/internal/risk"
	"tg-go-bot/internal/telemetry"
	"tg-go-bot/internal/tgapi"
)

// R152（P0-2）：跨群风险记忆联动 + NoBan 群短时高频复犯轻量冷却禁言。
//
// 背景（61 现网 40,000 条事件画像）：
//   - `中国 China` 为仅删+警告群（处置量全网第一），黑产常在此反复刷屏试探后流窜至
//     北京/深圳/广州等托管群。
//   - 联动策略：
//     1. 对在 NoBan 群 24h 内累计 ≥2 次违规（或 ≥1 次高置信拦截）的账号，在**其他托管群**
//        自动叠加共享风险加权（+20 / +30 分），首条可疑消息即拉高复核/拦截权重；
//        纯正常消息不会单独被封，且申诉解封时通过 ReleaseUserAfterUnban 彻底清除。
//     2. 对在 NoBan 群 10 分钟内短时高频复犯（≥3 次违规或 ≥2 次高置信拦截）的账号，
//        施加轻量冷却禁言（首次 15 分钟、24h 内再次复犯 30 分钟），不永久封禁也不跨群扇出，
//        避免误封同时止血刷屏。

const (
	noBanRiskWindow                 = 24 * time.Hour
	noBanBurstWindow                = 10 * time.Minute
	noBanSustainedWindow            = 1 * time.Hour
	noBanBurstWarnThreshold         = 3
	noBanBurstHighConfThreshold     = 2
	noBanSustainedWarnThreshold     = 3
	noBanSustainedHighConfThreshold = 2
	noBanChronicThreshold           = 5
	noBanCooldownFirst              = 15 * time.Minute
	noBanCooldownRepeat             = 30 * time.Minute
	noBanRiskMaxUsers               = 4096
)

type noBanHit struct {
	at       time.Time
	chatID   int64
	highConf bool
}

type noBanUserRisk struct {
	hits          []noBanHit
	cooldownCount int
	mutedUntil    time.Time
}

var (
	noBanRiskMu  sync.Mutex
	noBanRiskMap = map[int64]*noBanUserRisk{}
	noBanRiskNow = time.Now
)

func resetNoBanRiskForTest() {
	noBanRiskMu.Lock()
	noBanRiskMap = map[int64]*noBanUserRisk{}
	noBanRiskNow = time.Now
	noBanRiskMu.Unlock()
}

func pruneNoBanHitsLocked(rec *noBanUserRisk, now time.Time) {
	cutoff := now.Add(-noBanRiskWindow)
	kept := rec.hits[:0]
	for _, h := range rec.hits {
		if h.at.After(cutoff) {
			kept = append(kept, h)
		}
	}
	rec.hits = kept
	if len(rec.hits) == 0 && !rec.mutedUntil.After(now) {
		rec.cooldownCount = 0
	}
}

// recordNoBanViolation 记录账号在 NoBan 群内的违规触发，并返回是否应施加轻量冷却禁言（>0 表示冷却时长）。
func recordNoBanViolation(userID, chatID int64, highConf bool) (cooldown time.Duration, burstHits int, burstHighConf int) {
	if userID <= 0 || chatID == 0 || !noBanGroup(chatID) {
		return 0, 0, 0
	}
	now := noBanRiskNow()
	noBanRiskMu.Lock()
	defer noBanRiskMu.Unlock()

	if len(noBanRiskMap) >= noBanRiskMaxUsers {
		for uid, rec := range noBanRiskMap {
			pruneNoBanHitsLocked(rec, now)
			if len(rec.hits) == 0 && !rec.mutedUntil.After(now) {
				delete(noBanRiskMap, uid)
			}
		}
		if len(noBanRiskMap) >= noBanRiskMaxUsers {
			noBanRiskMap = map[int64]*noBanUserRisk{}
		}
	}

	rec := noBanRiskMap[userID]
	if rec == nil {
		rec = &noBanUserRisk{}
		noBanRiskMap[userID] = rec
	}
	pruneNoBanHitsLocked(rec, now)
	rec.hits = append(rec.hits, noBanHit{at: now, chatID: chatID, highConf: highConf})
	markRiskMemoryDirty()

	burstCutoff := now.Add(-noBanBurstWindow)
	sustainedCutoff := now.Add(-noBanSustainedWindow)
	hits1h := 0
	high1h := 0
	hits24h := 0
	postMuteHits := 0
	for _, h := range rec.hits {
		if h.chatID != chatID {
			continue
		}
		hits24h++
		isPostMute := rec.mutedUntil.IsZero() || h.at.After(rec.mutedUntil)
		if isPostMute {
			postMuteHits++
			if h.at.After(sustainedCutoff) {
				hits1h++
				if h.highConf {
					high1h++
				}
			}
		}
		if h.at.After(burstCutoff) {
			burstHits++
			if h.highConf {
				burstHighConf++
			}
		}
	}

	// 已处于冷却禁言期则不重复下发，避免刷屏重复调 Telegram API。
	if rec.mutedUntil.After(now) {
		return 0, burstHits, burstHighConf
	}
	// 不同滑窗用于识别复犯，所有路径共用 15/30 分钟冷却上限。
	switch {
	case burstHits >= noBanBurstWarnThreshold || burstHighConf >= noBanBurstHighConfThreshold:
	case hits24h >= noBanChronicThreshold && postMuteHits >= 2:
		burstHits, burstHighConf = hits24h, high1h
	case hits1h >= noBanSustainedWarnThreshold || high1h >= noBanSustainedHighConfThreshold:
		burstHits, burstHighConf = hits1h, high1h
	default:
		return 0, burstHits, burstHighConf
	}
	rec.cooldownCount++
	cooldown = noBanCooldownFirst
	if rec.cooldownCount >= 2 {
		cooldown = noBanCooldownRepeat
	}
	rec.mutedUntil = now.Add(cooldown)
	return cooldown, burstHits, burstHighConf
}

// crossGroupNoBanRiskBoost 查询账号在 NoBan 群的 24h 违规记忆，为其他托管群提供风险加权。
// 在 NoBan 群自身不叠加（返回 0）。
func crossGroupNoBanRiskBoost(userID, chatID int64) (boost int, reason string) {
	if userID <= 0 || noBanGroup(chatID) {
		return 0, ""
	}
	now := noBanRiskNow()
	noBanRiskMu.Lock()
	defer noBanRiskMu.Unlock()
	rec := noBanRiskMap[userID]
	if rec == nil {
		return 0, ""
	}
	pruneNoBanHitsLocked(rec, now)
	if len(rec.hits) == 0 {
		if !rec.mutedUntil.After(now) {
			delete(noBanRiskMap, userID)
		}
		return 0, ""
	}
	totalHits := 0
	highConfHits := 0
	for _, h := range rec.hits {
		if h.chatID != chatID {
			totalHits++
			if h.highConf {
				highConfHits++
			}
		}
	}
	switch {
	case totalHits >= 3 || highConfHits >= 2:
		return 30, fmt.Sprintf("跨群风险记忆(NoBan群24h违规%d次/高置信%d次)", totalHits, highConfHits)
	case totalHits >= 2 || highConfHits >= 1:
		return 20, fmt.Sprintf("跨群风险记忆(NoBan群24h违规%d次/高置信%d次)", totalHits, highConfHits)
	default:
		return 0, ""
	}
}

// clearNoBanRiskMemory 在申诉解封确认后清空账号的 NoBan 跨群风险记忆。
func clearNoBanRiskMemory(userID int64) {
	if userID <= 0 {
		return
	}
	noBanRiskMu.Lock()
	_, existed := noBanRiskMap[userID]
	if existed {
		delete(noBanRiskMap, userID)
	}
	noBanRiskMu.Unlock()
	if existed {
		markRiskMemoryDirty()
	}
}

// maybeApplyNoBanCooldownMute 在 NoBan 群短时高频复犯时施加轻量冷却禁言（不封禁、不跨群扇出）。
func maybeApplyNoBanCooldownMute(request scoredDecisionRequest, assessment risk.Assessment, highConf bool) {
	if !noBanGroup(request.chatID) || request.userID <= 0 {
		return
	}
	cooldown, burstHits, burstHighConf := recordNoBanViolation(request.userID, request.chatID, highConf)
	if cooldown <= 0 {
		return
	}
	untilUnix := noBanRiskNow().Add(cooldown).Unix()
	minutes := int(cooldown / time.Minute)
	trace := scoredActionTrace(request, assessment)
	cooldownEv := ruleEvidence("NoBan高频冷却规则", fmt.Sprintf("NoBan 群滑窗内高频复犯 %d 次，临时冷却禁言 %d 分钟", burstHits, minutes))
	trace.DecisionEventID = telemetry.RecordEvent(telemetry.Event{
		Type: "decision", ChatID: request.chatID, UserID: request.userID,
		Action: "restrict_until", Outcome: "queued",
		Detail:              fmt.Sprintf("%s;score=%d;disposition=restrict;%s", cooldownEv.RuleID, assessment.Score, cooldownEv.Source),
		CorrelationID:       request.correlationID,
		PolicyVersion:       assessment.PolicyVersion,
		StrategyFingerprint: request.strategyFingerprint,
		Payload: map[string]any{
			"ruleId":       cooldownEv.RuleID,
			"label":        cooldownEv.Source,
			"score":        assessment.Score,
			"disposition":  "restrict_until",
			"evidenceRefs": []string{cooldownEv.RuleID, request.evidence.RuleID},
			"cooldownMin":  minutes,
		},
	})
	punish.HoldUntilWithTrace(request.bot, request.chatID, request.userID, untilUnix, "noban_cooldown", trace)
	notice := fmt.Sprintf("⏳ 用户 %s 短时间内在「%s」多次触发违规提醒（%d 次），已临时禁言 %d 分钟冷却，到期自动恢复发言。",
		request.userName, common.GetGroupName(request.chatID), burstHits, minutes)
	tgapi.EnqueueText(request.bot, request.chatID, notice, "", common.DeleteDelay, tgapi.DeleteReasonBotMessage)
	log.Printf("[NoBan冷却] %s(%d) in %s -> 滑窗内违规%d次(高置信%d) 临时禁言 %d 分钟",
		request.userName, request.userID, common.GetGroupName(request.chatID), burstHits, burstHighConf, minutes)
}

func crossGroupRiskSignal(userID, chatID int64, category string) (risk.Signal, bool) {
	boost, reason := crossGroupNoBanRiskBoost(userID, chatID)
	if boost <= 0 {
		return risk.Signal{}, false
	}
	ev := ruleEvidence("跨群风险记忆规则", reason)
	return signalWithPoints(ev, category, boost), true
}

func noBanRiskSnapshotForTest(userID int64) (hits int, cooldowns int, muted bool) {
	now := noBanRiskNow()
	noBanRiskMu.Lock()
	defer noBanRiskMu.Unlock()
	rec := noBanRiskMap[userID]
	if rec == nil {
		return 0, 0, false
	}
	pruneNoBanHitsLocked(rec, now)
	return len(rec.hits), rec.cooldownCount, rec.mutedUntil.After(now)
}
