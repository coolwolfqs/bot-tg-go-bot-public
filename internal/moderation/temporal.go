package moderation

import (
	"strings"
	"sync"
	"time"
)

// V5 temporal review is a bounded, process-local signal. It retains only
// per-user/chat stage timestamps; message text is inspected transiently and
// never enters this state. The signal may prioritize Qwen review but has no
// path to moderation decisions or Telegram actions.
const (
	temporalWindow     = 30 * time.Minute
	temporalMinGap     = 2 * time.Second
	temporalMaxEntries = 20000
	temporalSweepEvery = 128
)

type temporalStage uint8

const (
	temporalStageNone temporalStage = iota
	temporalStageOffer
	temporalStageContact
	temporalStageRedirect
)

func (s temporalStage) label() string {
	switch s {
	case temporalStageOffer:
		return "商业邀约"
	case temporalStageContact:
		return "联系引导"
	case temporalStageRedirect:
		return "站外/群组跳转"
	default:
		return ""
	}
}

type temporalKey struct {
	chatID int64
	userID int64
}

type temporalEntry struct {
	lastAt time.Time
	last   temporalStage
	stages uint8
}

type temporalTracker struct {
	mu      sync.Mutex
	entries map[temporalKey]temporalEntry
	checks  uint16
}

var funnelTracker = temporalTracker{entries: make(map[temporalKey]temporalEntry)}

// observeTemporalFunnel recognizes coarse stages from the current message,
// then emits a review hint only when the same user advances through distinct
// messages. It never stores the text or returns a risk score/action.
func observeTemporalFunnel(chatID, userID int64, text string, at time.Time) string {
	stage := classifyTemporalStage(text)
	if stage == temporalStageNone || chatID == 0 || userID == 0 {
		return ""
	}
	return funnelTracker.observe(chatID, userID, stage, at)
}

func (t *temporalTracker) observe(chatID, userID int64, stage temporalStage, at time.Time) string {
	key := temporalKey{chatID: chatID, userID: userID}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.checks++
	if t.checks%temporalSweepEvery == 0 || len(t.entries) >= temporalMaxEntries {
		for candidate, entry := range t.entries {
			if at.Sub(entry.lastAt) > temporalWindow || at.Before(entry.lastAt) {
				delete(t.entries, candidate)
			}
		}
	}
	entry, exists := t.entries[key]
	if exists && (at.Sub(entry.lastAt) > temporalWindow || at.Before(entry.lastAt)) {
		exists = false
	}
	if !exists {
		if len(t.entries) >= temporalMaxEntries {
			// A rare capacity hit after sweeping: evict the oldest metadata entry.
			var oldestKey temporalKey
			var oldest time.Time
			for candidate, current := range t.entries {
				if oldest.IsZero() || current.lastAt.Before(oldest) {
					oldestKey, oldest = candidate, current.lastAt
				}
			}
			delete(t.entries, oldestKey)
		}
		entry = temporalEntry{lastAt: at, last: stage, stages: 1 << stage}
		t.entries[key] = entry
		return ""
	}
	if stage <= entry.last {
		// A new offer starts a fresh sequence. Repeated same-stage posts only
		// refresh the rolling TTL and cannot independently produce a hint.
		if stage < entry.last {
			entry = temporalEntry{lastAt: at, last: stage, stages: 1 << stage}
		} else {
			entry.lastAt = at
		}
		t.entries[key] = entry
		return ""
	}
	if at.Sub(entry.lastAt) < temporalMinGap {
		entry.lastAt = at
		t.entries[key] = entry
		return ""
	}
	entry.last = stage
	entry.lastAt = at
	entry.stages |= 1 << stage
	t.entries[key] = entry
	if entry.stages&(1<<temporalStageOffer) == 0 || entry.stages&(1<<temporalStageContact) == 0 {
		return ""
	}
	sequence := "商业邀约→联系引导"
	if entry.stages&(1<<temporalStageRedirect) != 0 {
		sequence += "→站外/群组跳转"
	}
	return sequence
}

func temporalReviewHistory(history []string, hint string) []string {
	if hint == "" {
		return history
	}
	copyOfHistory := append([]string(nil), history...)
	copyOfHistory = append(copyOfHistory, "[审核行为元数据，仅用于提高复核优先级：同一账号在近期分阶段出现“"+hint+"”。这不是违规证据；请仅依据当前消息内容与语境分类。]")
	return copyOfHistory
}

func classifyTemporalStage(text string) temporalStage {
	// Work on a transient lowercase copy only. No value from this function is
	// persisted; stage labels are intentionally broad and review-only. When one
	// message contains several funnel cues, retain its earliest stage so later
	// distinct messages can still advance the sequence.
	s := strings.ToLower(text)
	if containsAny(s, "兼职", "日结", "高薪", "赚钱", "返利", "投资", "收益", "招聘", "招募", "招人", "福利", "优惠", "课程", "推广") {
		return temporalStageOffer
	}
	if containsAny(s, "私聊", "联系", "加我", "微信", "电报", "vx", "wx", "telegram", "@") {
		return temporalStageContact
	}
	if containsAny(s, "主页", "频道", "进群", "点击", "链接", "二维码", "扫码", "看简介", "置顶", "跳转", "t.me/") {
		return temporalStageRedirect
	}
	return temporalStageNone
}

func containsAny(s string, terms ...string) bool {
	for _, term := range terms {
		if strings.Contains(s, term) {
			return true
		}
	}
	return false
}
