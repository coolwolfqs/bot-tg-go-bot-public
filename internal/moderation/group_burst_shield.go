package moderation

import (
	"log"
	"sync"
	"time"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/telemetry"
)

// Sprint 2 (R177): 群级短时团伙爆发自适应护盾。
// 当同一群组在 burstWindow（5 分钟）内出现 ≥ burstMinUsers（3 个不同账号）被自动 restrict 时，
// 自动开启 burstShieldTTL（10 分钟）的新号严格复核窗口：
//   - 仅阻止新号（isNewcomer）走本地快放行，使其进入简介/AI 复核；
//   - 绝不单独触发自动封禁，且到期自动解除，避免常态误伤。
const (
	burstWindow    = 5 * time.Minute
	burstMinUsers  = 3
	burstShieldTTL = 10 * time.Minute
)

type burstHit struct {
	userID int64
	at     time.Time
}

type groupBurstState struct {
	hits        []burstHit
	shieldUntil time.Time
}

var (
	groupBurstMu     sync.Mutex
	groupBurstStates = map[int64]*groupBurstState{}
)

func recordGroupBurstRestrict(chatID, userID int64) bool {
	return recordGroupBurstRestrictAt(chatID, userID, time.Now())
}

func recordGroupBurstRestrictAt(chatID, userID int64, now time.Time) bool {
	if chatID == 0 || userID <= 0 {
		return false
	}
	groupBurstMu.Lock()
	defer groupBurstMu.Unlock()

	st := groupBurstStates[chatID]
	if st == nil {
		st = &groupBurstState{}
		groupBurstStates[chatID] = st
	}
	cutoff := now.Add(-burstWindow)
	kept := st.hits[:0]
	distinct := map[int64]struct{}{}
	for _, h := range st.hits {
		if h.at.After(cutoff) {
			kept = append(kept, h)
			distinct[h.userID] = struct{}{}
		}
	}
	kept = append(kept, burstHit{userID: userID, at: now})
	distinct[userID] = struct{}{}
	st.hits = kept

	if len(distinct) >= burstMinUsers {
		wasActive := now.Before(st.shieldUntil)
		st.shieldUntil = now.Add(burstShieldTTL)
		if !wasActive {
			log.Printf("[团伙爆发护盾] %s(%d) 5分钟内 %d 个不同账号触发自动限制 -> 开启 10 分钟新号严格复核窗口",
				common.GetGroupName(chatID), chatID, len(distinct))
			telemetry.RecordEvent(telemetry.Event{
				Type: "burst_shield", ChatID: chatID,
				Action: "activate", Outcome: "active",
				Detail: "multi_user_restrict_burst",
				Payload: map[string]any{
					"distinctUsers": len(distinct),
					"windowSec":     int(burstWindow.Seconds()),
					"shieldTtlSec":  int(burstShieldTTL.Seconds()),
				},
			})
		}
		return true
	}
	return now.Before(st.shieldUntil)
}

func isGroupBurstShieldActive(chatID int64) bool {
	return isGroupBurstShieldActiveAt(chatID, time.Now())
}

func isGroupBurstShieldActiveAt(chatID int64, now time.Time) bool {
	if chatID == 0 {
		return false
	}
	groupBurstMu.Lock()
	defer groupBurstMu.Unlock()
	st := groupBurstStates[chatID]
	if st == nil {
		return false
	}
	return now.Before(st.shieldUntil)
}

func resetGroupBurstStatesForTest() {
	groupBurstMu.Lock()
	groupBurstStates = map[int64]*groupBurstState{}
	groupBurstMu.Unlock()
}
