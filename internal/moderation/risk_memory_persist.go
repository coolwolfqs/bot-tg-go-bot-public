package moderation

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tg-go-bot/internal/common"
)

// R156（P4-3）：风控记忆跨重启持久化（risk_memory.json）。
// 将 R152 跨群 NoBan 风险记忆、R153 24h 试探观察期与 R155 黑产家族集群记忆
// 统一去抖持久化，并在进程启动自动加载裁剪过期项、优雅退出时随 PersistNow 强制落盘，
// 确保滚动发布或重启不会清空风控状态。

const riskMemoryFlushDelay = 5 * time.Second

type persistedNoBanHit struct {
	At       time.Time `json:"at"`
	ChatID   int64     `json:"chat_id"`
	HighConf bool      `json:"high_conf,omitempty"`
}

type persistedNoBanUser struct {
	Hits          []persistedNoBanHit `json:"hits,omitempty"`
	CooldownCount int                 `json:"cooldown_count,omitempty"`
	MutedUntil    time.Time           `json:"muted_until,omitempty"`
}

type persistedProbeWatch struct {
	StartedAt     time.Time `json:"started_at"`
	ExpiresAt     time.Time `json:"expires_at"`
	SourceChatID  int64     `json:"source_chat_id,omitempty"`
	TriggerReason string    `json:"trigger_reason,omitempty"`
	FollowUps     int       `json:"follow_ups,omitempty"`
}

type persistedFamilyCluster struct {
	Users     map[int64]time.Time `json:"users"`
	UpdatedAt time.Time           `json:"updated_at"`
}

type riskMemorySnapshot struct {
	UpdatedAt     string                            `json:"updated_at"`
	NoBanRisk     map[int64]persistedNoBanUser      `json:"noban_risk,omitempty"`
	ProbeWatch    map[int64]persistedProbeWatch     `json:"probe_watch,omitempty"`
	FamilyCluster map[string]persistedFamilyCluster `json:"family_cluster,omitempty"`
}

var (
	riskMemMu    sync.Mutex
	riskMemDirty bool
	riskMemTimer *time.Timer
)

func resolveRiskMemoryPath() string {
	if p := strings.TrimSpace(os.Getenv("RISK_MEMORY_PATH")); p != "" {
		return p
	}
	if wp := strings.TrimSpace(common.WordlistsPath()); wp != "" {
		return filepath.Join(filepath.Dir(wp), "risk_memory.json")
	}
	return "/opt/tg-unban-bot/risk_memory.json"
}

func markRiskMemoryDirty() {
	riskMemMu.Lock()
	riskMemDirty = true
	if riskMemTimer == nil {
		riskMemTimer = time.AfterFunc(riskMemoryFlushDelay, flushRiskMemory)
	}
	riskMemMu.Unlock()
}

func resetRiskMemoryPersistForTest() {
	riskMemMu.Lock()
	if riskMemTimer != nil {
		riskMemTimer.Stop()
		riskMemTimer = nil
	}
	riskMemDirty = false
	riskMemMu.Unlock()
}

// loadRiskMemory 从磁盘恢复未过期的跨群风控、24h 观察期与家族集群记忆。
func loadRiskMemory() {
	path := resolveRiskMemoryPath()
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var snap riskMemorySnapshot
	if json.Unmarshal(raw, &snap) != nil {
		return
	}
	now := time.Now()

	noBanLoaded := 0
	if len(snap.NoBanRisk) > 0 {
		noBanRiskMu.Lock()
		for uid, item := range snap.NoBanRisk {
			if uid <= 0 {
				continue
			}
			rec := &noBanUserRisk{
				cooldownCount: item.CooldownCount,
				mutedUntil:    item.MutedUntil,
			}
			for _, h := range item.Hits {
				rec.hits = append(rec.hits, noBanHit{at: h.At, chatID: h.ChatID, highConf: h.HighConf})
			}
			pruneNoBanHitsLocked(rec, now)
			if len(rec.hits) > 0 || rec.mutedUntil.After(now) {
				noBanRiskMap[uid] = rec
				noBanLoaded++
			}
		}
		noBanRiskMu.Unlock()
	}

	watchLoaded := 0
	if len(snap.ProbeWatch) > 0 {
		probeWatchMu.Lock()
		for uid, item := range snap.ProbeWatch {
			if uid <= 0 || !item.ExpiresAt.After(now) {
				continue
			}
			probeWatchMap[uid] = &probeWatchEntry{
				startedAt:     item.StartedAt,
				expiresAt:     item.ExpiresAt,
				sourceChatID:  item.SourceChatID,
				triggerReason: item.TriggerReason,
				followUps:     item.FollowUps,
			}
			watchLoaded++
		}
		probeWatchMu.Unlock()
	}

	familyLoaded := 0
	if len(snap.FamilyCluster) > 0 {
		cutoff := now.Add(-familyClusterWindow)
		familyClusterMu.Lock()
		for skel, item := range snap.FamilyCluster {
			if skel == "" || len(item.Users) == 0 {
				continue
			}
			valid := map[int64]time.Time{}
			for uid, ts := range item.Users {
				if uid > 0 && ts.After(cutoff) {
					valid[uid] = ts
				}
			}
			if len(valid) > 0 {
				familyClusterMap[skel] = &familyClusterEntry{users: valid, updatedAt: item.UpdatedAt}
				familyLoaded++
			}
		}
		familyClusterMu.Unlock()
	}

	if noBanLoaded > 0 || watchLoaded > 0 || familyLoaded > 0 {
		log.Printf("[风控记忆] 已恢复: noBan=%d probeWatch=%d familyCluster=%d", noBanLoaded, watchLoaded, familyLoaded)
	}
}

var riskMemPersistMu sync.Mutex

// flushRiskMemory 将当前未过期的风控记忆原子落盘（串行化写盘，防止并发 flush 覆盖解封清理）。
func flushRiskMemory() {
	riskMemPersistMu.Lock()
	defer riskMemPersistMu.Unlock()

	riskMemMu.Lock()
	riskMemTimer = nil
	if !riskMemDirty {
		riskMemMu.Unlock()
		return
	}
	riskMemDirty = false
	riskMemMu.Unlock()

	now := time.Now()
	snap := riskMemorySnapshot{
		UpdatedAt:     now.UTC().Format(time.RFC3339),
		NoBanRisk:     map[int64]persistedNoBanUser{},
		ProbeWatch:    map[int64]persistedProbeWatch{},
		FamilyCluster: map[string]persistedFamilyCluster{},
	}

	noBanRiskMu.Lock()
	for uid, rec := range noBanRiskMap {
		pruneNoBanHitsLocked(rec, now)
		if len(rec.hits) == 0 && !rec.mutedUntil.After(now) {
			delete(noBanRiskMap, uid)
			continue
		}
		hits := make([]persistedNoBanHit, 0, len(rec.hits))
		for _, h := range rec.hits {
			hits = append(hits, persistedNoBanHit{At: h.at, ChatID: h.chatID, HighConf: h.highConf})
		}
		snap.NoBanRisk[uid] = persistedNoBanUser{
			Hits:          hits,
			CooldownCount: rec.cooldownCount,
			MutedUntil:    rec.mutedUntil,
		}
	}
	noBanRiskMu.Unlock()

	probeWatchMu.Lock()
	for uid, entry := range probeWatchMap {
		if !entry.expiresAt.After(now) {
			delete(probeWatchMap, uid)
			continue
		}
		snap.ProbeWatch[uid] = persistedProbeWatch{
			StartedAt:     entry.startedAt,
			ExpiresAt:     entry.expiresAt,
			SourceChatID:  entry.sourceChatID,
			TriggerReason: entry.triggerReason,
			FollowUps:     entry.followUps,
		}
	}
	probeWatchMu.Unlock()

	familyClusterMu.Lock()
	pruneFamilyClusterLocked(now)
	for skel, entry := range familyClusterMap {
		if len(entry.users) == 0 {
			continue
		}
		users := make(map[int64]time.Time, len(entry.users))
		for uid, ts := range entry.users {
			users[uid] = ts
		}
		snap.FamilyCluster[skel] = persistedFamilyCluster{
			Users:     users,
			UpdatedAt: entry.updatedAt,
		}
	}
	familyClusterMu.Unlock()

	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return
	}
	data = append(data, '\n')
	if err := common.AtomicWriteFile(resolveRiskMemoryPath(), data, 0o600); err != nil {
		log.Printf("[风控记忆] 持久化失败: %v", err)
		riskMemMu.Lock()
		riskMemDirty = true
		riskMemMu.Unlock()
	}
}
