package moderation

import (
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// R153（P1-4）：试探行为 24h 观察期状态机（专治「先正常打招呼、隔几分钟发广告/编辑消息/发图」）。
//
// 设计与防误杀边界：
//   - 老群友豁免：发言历史 ≥10 条且无试探/前科/NoBan 违规记录的正常老成员永不进入观察期、永不降权。
//   - 新人 + 弱风险信号（随机 handle / 可疑昵称 U≥20 / 变体或零宽字 / 短句试探 / 新人转发）：
//     静默进入 24h 观察期（不处罚首条正常打招呼），后续发言叠加 +15 观察权重；
//     若后续为「编辑消息 / 发图 / 转发」高风险载体，叠加 +25 权重并触发按需视觉审核。
//   - 申诉解封确认后通过 ReleaseUserAfterUnban 彻底清除。

const (
	probeWatchWindow               = 24 * time.Hour
	probeWatchVeteranHistoryMin    = 10
	probeWatchMaxUsers             = 4096
	probeWatchBaseBoost            = 15
	probeWatchHighRiskCarrierBoost = 25
	probeWatchNickRiskThreshold    = 20
)

type probeWatchEntry struct {
	startedAt     time.Time
	expiresAt     time.Time
	sourceChatID  int64
	triggerReason string
	followUps     int
}

var (
	probeWatchMu  sync.Mutex
	probeWatchMap = map[int64]*probeWatchEntry{}
	probeWatchNow = time.Now
)

func resetProbeWatchForTest() {
	probeWatchMu.Lock()
	probeWatchMap = map[int64]*probeWatchEntry{}
	probeWatchNow = time.Now
	probeWatchMu.Unlock()
}

// isVeteranCleanMember 判断是否为应豁免试探观察期的老群友：
// 本群历史 ≥10 条且无试探记录、无 ad/porn 前科、无 NoBan 24h 跨群风险记忆。
func isVeteranCleanMember(userID int64, historyLen int) bool {
	if historyLen < probeWatchVeteranHistoryMin {
		return false
	}
	if userID <= 0 {
		return true
	}
	if probeCount(userID) > 0 || wasAdJudged(userID) {
		return false
	}
	if boost, _ := crossGroupNoBanRiskBoost(userID, 0); boost > 0 {
		return false
	}
	return true
}

func weakProbeSignalReason(uScore int, text string, isForward bool) string {
	trimmed := strings.TrimSpace(text)
	switch {
	case uScore >= probeWatchNickRiskThreshold:
		return fmt.Sprintf("可疑昵称/句柄(U%d)", uScore)
	case containsZeroWidth(trimmed) || containsVariantChar(trimmed):
		return "含生僻/规避字符"
	case isForward:
		return "新人转发试探"
	case trimmed != "" && (isProbeCandidate(trimmed) || isShortProbeText(trimmed) || (utf8.RuneCountInString(trimmed) <= 6 && !isAllDigits(trimmed))):
		return "短句试探/新人打招呼"
	default:
		return ""
	}
}

// maybeStartProbeWatch 对符合「新人 + 弱风险信号」的账号静默开启 24h 观察期。
// 老群友直接豁免；已在观察期内的账号仅刷新过期时间。
func maybeStartProbeWatch(userID, chatID int64, isNewcomer bool, historyLen, uScore int, text string, isForward bool) (bool, string) {
	if userID <= 0 || isVeteranCleanMember(userID, historyLen) {
		return false, ""
	}
	if !isNewcomer && historyLen > 2 {
		return false, ""
	}
	reason := weakProbeSignalReason(uScore, text, isForward)
	if reason == "" {
		return false, ""
	}
	now := probeWatchNow()
	probeWatchMu.Lock()
	defer probeWatchMu.Unlock()

	if len(probeWatchMap) >= probeWatchMaxUsers {
		for uid, entry := range probeWatchMap {
			if !entry.expiresAt.After(now) {
				delete(probeWatchMap, uid)
			}
		}
		if len(probeWatchMap) >= probeWatchMaxUsers {
			probeWatchMap = map[int64]*probeWatchEntry{}
		}
	}

	if existing := probeWatchMap[userID]; existing != nil && existing.expiresAt.After(now) {
		existing.expiresAt = now.Add(probeWatchWindow)
		return false, existing.triggerReason
	}
	probeWatchMap[userID] = &probeWatchEntry{
		startedAt:     now,
		expiresAt:     now.Add(probeWatchWindow),
		sourceChatID:  chatID,
		triggerReason: reason,
	}
	markRiskMemoryDirty()
	return true, reason
}

// isProbeWatched 只读查询账号当前是否处于 24h 试探观察期内（供 vision.go 按需门控使用）。
func isProbeWatched(userID int64) bool {
	if userID <= 0 {
		return false
	}
	now := probeWatchNow()
	probeWatchMu.Lock()
	defer probeWatchMu.Unlock()
	entry := probeWatchMap[userID]
	if entry == nil {
		return false
	}
	if !entry.expiresAt.After(now) {
		delete(probeWatchMap, userID)
		return false
	}
	return true
}

// evaluateProbeWatchFollowUp 检查账号是否在 24h 观察期内发出后续消息（含编辑、发图、转发）。
// 老群友豁免返回 false；命中观察期时返回应叠加的风险分与原因。
func evaluateProbeWatchFollowUp(userID int64, historyLen int, isEdited, hasPhoto, isForward bool) (active bool, boost int, reason string) {
	if userID <= 0 || isVeteranCleanMember(userID, historyLen) {
		return false, 0, ""
	}
	now := probeWatchNow()
	probeWatchMu.Lock()
	defer probeWatchMu.Unlock()
	entry := probeWatchMap[userID]
	if entry == nil {
		return false, 0, ""
	}
	if !entry.expiresAt.After(now) {
		delete(probeWatchMap, userID)
		return false, 0, ""
	}
	entry.followUps++
	if isEdited || hasPhoto || isForward {
		var carriers []string
		if isEdited {
			carriers = append(carriers, "编辑消息")
		}
		if hasPhoto {
			carriers = append(carriers, "发图")
		}
		if isForward {
			carriers = append(carriers, "转发")
		}
		return true, probeWatchHighRiskCarrierBoost, fmt.Sprintf("24h试探观察期后续%s(起因:%s)", strings.Join(carriers, "/"), entry.triggerReason)
	}
	return true, probeWatchBaseBoost, fmt.Sprintf("24h试探观察期后续发言(起因:%s)", entry.triggerReason)
}

func clearProbeWatch(userID int64) {
	if userID <= 0 {
		return
	}
	probeWatchMu.Lock()
	_, existed := probeWatchMap[userID]
	if existed {
		delete(probeWatchMap, userID)
	}
	probeWatchMu.Unlock()
	if existed {
		markRiskMemoryDirty()
	}
}
