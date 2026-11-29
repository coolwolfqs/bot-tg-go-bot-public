package common

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

// ── 群级控制状态（R38 架构重构：审核开关从 moderation 归一到 common） ──
//
// 背景：审核开关（/modon /modoff）此前是 moderation 的内存 map——两个问题：
//  1. **耦合**：platform（命令层）与 admin（/config 总览）都要读写它，
//     导致两个轻量模块依赖整个 27 文件检测引擎；
//  2. **数据内聚**：控制状态仅存内存，重启即丢失——群管理员 /modoff 后
//     机器人一重启审核又自动开启（与用户显式选择相悖）。
//
// 方案：开关归一到 common（与 NoBanGroups/DefaultModeration 同处——都是
// 群级配置/控制状态，数据内聚到唯一持有者）；持久化 group_state.json，
// 重启后 /modoff 保持关闭。数据所有权单一，无跨包重复状态。

// GroupPrefs 群级控制状态文件（group_state.json）
type groupStateFile struct {
	Version int64           `json:"version,omitempty"`
	Groups  map[string]bool `json:"groups"` // key: chatID 字符串 → 是否开启审核
}

var (
	prefsMu      sync.RWMutex
	prefs        = map[int64]bool{} // 显式设置过的群状态（含持久化加载）
	prefsDirty   bool
	prefsVersion int64 = 1
)

// IsModerationEnabled 该群审核是否开启（未显式设置 → 默认开启）
func IsModerationEnabled(chatID int64) bool {
	prefsMu.RLock()
	defer prefsMu.RUnlock()
	if v, ok := prefs[chatID]; ok {
		return v
	}
	return DefaultModeration
}

// SetModeration 设置群审核开关（/modon /modoff；显式状态持久化，重启不丢）
func SetModeration(chatID int64, enabled bool) {
	prefsMu.Lock()
	defer prefsMu.Unlock()
	if previous, ok := prefs[chatID]; ok && previous == enabled {
		return
	}
	prefs[chatID] = enabled
	if prefsVersion <= 0 {
		prefsVersion = 1
	}
	prefsVersion++
	prefsDirty = true
}

// PublishGroupState is the adapter-safe write path for an individual group
// state. It keeps the existing SetModeration API for tests and hot-path
// callers, while command/control adapters get optimistic locking, immediate
// persistence, and compensating rollback on disk failure.
func PublishGroupState(expectedVersion, chatID int64, enabled bool, note string) error {
	return PublishGroupStates(expectedVersion, map[int64]bool{chatID: enabled}, note)
}

// PublishGroupStates atomically publishes several group states as one
// resource update. It is used by system ChangeSets so a caller never has to
// loop over SetModeration while holding a partially applied snapshot.
func PublishGroupStates(expectedVersion int64, states map[int64]bool, note string) error {
	prefsMu.Lock()
	defer prefsMu.Unlock()
	if prefsVersion <= 0 {
		prefsVersion = 1
	}
	if prefsVersion != expectedVersion {
		return fmt.Errorf("resource version conflict: current=%d expected=%d", prefsVersion, expectedVersion)
	}
	previous := make(map[int64]bool, len(prefs))
	for id, value := range prefs {
		previous[id] = value
	}
	previousVersion, previousDirty := prefsVersion, prefsDirty
	changed := false
	for chatID, enabled := range states {
		if old, ok := prefs[chatID]; ok && old == enabled {
			continue
		}
		prefs[chatID] = enabled
		changed = true
	}
	if !changed {
		return nil
	}
	prefsVersion++
	prefsDirty = true
	if err := saveGroupStateLocked(note); err != nil {
		prefs = previous
		prefsVersion, prefsDirty = previousVersion, previousDirty
		return err
	}
	return nil
}

// GroupStateVersion is the optimistic-lock version of the persisted group
// moderation state. It is independent from bot settings and managed groups.
func GroupStateVersion() int64 {
	prefsMu.RLock()
	defer prefsMu.RUnlock()
	if prefsVersion <= 0 {
		return 1
	}
	return prefsVersion
}

// GroupStateSnapshot returns only explicitly persisted group states.
func GroupStateSnapshot() map[int64]bool {
	prefsMu.RLock()
	defer prefsMu.RUnlock()
	out := make(map[int64]bool, len(prefs))
	for id, enabled := range prefs {
		out[id] = enabled
	}
	return out
}

// RestoreGroupState is a compensating transaction used when a multi-resource
// ChangeSet fails after changing another resource.
func RestoreGroupState(snapshot map[int64]bool) error {
	prefsMu.Lock()
	defer prefsMu.Unlock()
	prefs = make(map[int64]bool, len(snapshot))
	for id, enabled := range snapshot {
		prefs[id] = enabled
	}
	if prefsVersion <= 0 {
		prefsVersion = 1
	}
	prefsVersion++
	prefsDirty = true
	return saveGroupStateLocked("rollback")
}

// InitForAllGroups 为所有托管群确保显式状态（启动时调用）：
// 先加载磁盘持久化状态（/modoff 保持关闭），清理不再托管的孤立状态，
// 未设置过的托管群默认开启。
func InitForAllGroups(groups []GroupEntry) {
	loaded := loadGroupState()
	keep := make(map[int64]struct{}, len(groups))
	for _, g := range groups {
		keep[g.ID] = struct{}{}
	}
	prefsMu.Lock()
	defer prefsMu.Unlock()
	removed := 0
	for id := range prefs {
		if _, ok := keep[id]; ok {
			continue
		}
		delete(prefs, id)
		removed++
	}
	if removed > 0 {
		if prefsVersion <= 0 {
			prefsVersion = 1
		}
		prefsVersion++
		prefsDirty = true
		if err := saveGroupStateLocked("启动时清理非托管群状态"); err != nil {
			// 内存快照已经完成收敛；保留 dirty 标记，让后续定时/退出
			// 落盘继续重试，而不是让孤立状态重新参与本次运行。
			log.Printf("[群状态] 清理非托管群状态失败，保留重试: %v", err)
		}
	}
	for _, g := range groups {
		if _, ok := prefs[g.ID]; !ok {
			prefs[g.ID] = DefaultModeration
		}
	}
	log.Printf("[审核] 已为 %d 个托管群初始化审核状态（读取 %d 个持久化状态，清理 %d 个非托管状态）", len(groups), loaded, removed)
}

// ── 持久化 ──────────────────────────────────────────────

// groupStatePath 群状态文件路径（可用 GROUP_STATE_PATH 覆盖；测试钩子优先）
var groupStatePathForTest string

func groupStatePath() string {
	if groupStatePathForTest != "" {
		return groupStatePathForTest
	}
	if p := os.Getenv("GROUP_STATE_PATH"); p != "" {
		return p
	}
	return "/opt/tg-unban-bot/group_state.json"
}

func loadGroupState() int {
	path := groupStatePath()
	data, err := os.ReadFile(path)
	if err != nil {
		return 0 // 首次运行无文件，静默
	}
	var f groupStateFile
	if err := json.Unmarshal(data, &f); err != nil {
		log.Printf("[群状态] 加载失败（忽略）: %v", err)
		return 0
	}
	prefsMu.Lock()
	if f.Version > 0 {
		prefsVersion = f.Version
	}
	for k, v := range f.Groups {
		if id, err := strconv.ParseInt(k, 10, 64); err == nil {
			prefs[id] = v
		}
	}
	prefsMu.Unlock()
	return len(f.Groups)
}

// SaveGroupState 落盘（原子写；仅在脏时执行）
func SaveGroupState() error {
	prefsMu.Lock()
	defer prefsMu.Unlock()
	return saveGroupStateLocked("")
}

func saveGroupStateLocked(note string) error {
	path := groupStatePath()
	if !prefsDirty {
		return nil
	}
	m := make(map[string]bool, len(prefs))
	for id, v := range prefs {
		m[fmt.Sprintf("%d", id)] = v
	}
	f := groupStateFile{Version: prefsVersion, Groups: m}
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if err := AtomicWriteFile(path, data, 0o600); err != nil {
		return err
	}
	prefsDirty = false
	_ = AppendAudit(filepath.Join(filepath.Dir(path), "group-state-audit.jsonl"), map[string]any{
		"action":  "group_state_publish",
		"version": prefsVersion,
		"note":    note,
	})
	return nil
}

// FlushGroupState 立即落盘（main 的定时 ticker 与退出时调用）
func FlushGroupState() error {
	return SaveGroupState()
}
