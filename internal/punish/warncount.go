package punish

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"tg-go-bot/internal/common"
	"time"
)

// ── 自动警告计数（08-06 用户规则） ────────────────────────
//
// 「删除+警告」此前无痕：同一账号反复触发也只删除提醒，不升级——
// 垃圾号被警告 10 次仍活跃。用户规则：多次被删除警告就要考虑封禁。
//
// 实现：按 userID 累计自动警告次数（所有 handleWarn 路径：AI-normal 但可疑/
// 贝叶斯中等/联合评分 warn/短敏感词/乱码/特殊词等），72h 窗口内 ≥3 次 → 升级封禁。
// 持久化跨重启（warn_state.json，与 probe_state 同模式、独立文件互不影响）。
// 误伤防护：正常用户极少触发自动警告；3 次说明反复违规，可走申诉解封。

const (
	WarnBanThreshold = 3 // 72h 内累计 ≥3 次自动警告 → 升级封禁
	warnWindow       = 72 * time.Hour
	warnSaveInterval = 1 * time.Minute
	warnMaxUsers     = 5000 // 防膨胀：超出清理过期项
)

type warnEntry struct {
	Count  int   `json:"count"`
	LastTs int64 `json:"last_ts"`
}

type warnStateFile struct {
	Users map[string]warnEntry `json:"users"` // key: userID 字符串
}

var (
	warnMu     sync.Mutex
	warnCounts = map[string]warnEntry{}
	warnDirty  bool
)

func warnStatePath() string {
	if p := os.Getenv("WARN_STATE_PATH"); p != "" {
		return p
	}
	return "/opt/tg-unban-bot/warn_state.json"
}

// BumpWarnCount 累加自动警告次数，返回累计次数（含本次）。
// 窗口过期则从 0 重新计数。
func BumpWarnCount(userID int64) int {
	key := fmtWarnKey(userID)
	now := time.Now().Unix()
	warnMu.Lock()
	defer warnMu.Unlock()
	e := warnCounts[key]
	if now-e.LastTs > int64(warnWindow/time.Second) {
		e = warnEntry{}
	}
	e.Count++
	e.LastTs = now
	warnCounts[key] = e
	warnDirty = true
	// 防膨胀：超出上限时清理过期项
	if len(warnCounts) > warnMaxUsers {
		cutoff := now - int64(warnWindow/time.Second)
		for k, v := range warnCounts {
			if v.LastTs < cutoff {
				delete(warnCounts, k)
			}
		}
	}
	return e.Count
}

// WarnCount 查询账号当前警告次数（窗口内）
func WarnCount(userID int64) int {
	key := fmtWarnKey(userID)
	now := time.Now().Unix()
	warnMu.Lock()
	defer warnMu.Unlock()
	e := warnCounts[key]
	if now-e.LastTs > int64(warnWindow/time.Second) {
		delete(warnCounts, key)
		return 0
	}
	return e.Count
}

// ClearWarnCount removes the user's automatic-warning escalation history after
// a verified unban and immediately persists the change.
func ClearWarnCount(userID int64) {
	if userID == 0 {
		return
	}
	warnMu.Lock()
	delete(warnCounts, fmtWarnKey(userID))
	warnDirty = true
	warnMu.Unlock()
	saveWarnState()
}

func fmtWarnKey(userID int64) string {
	return "w:" + strconv.FormatInt(userID, 10)
}

// LoadWarnState 启动时加载警告计数（跨重启不丢；由 moderation 的 BayesInit 装配调用）
func LoadWarnState() {
	path := warnStatePath()
	data, err := os.ReadFile(path)
	if err != nil {
		return // 首次运行无文件，静默
	}
	var f warnStateFile
	if err := json.Unmarshal(data, &f); err != nil {
		log.Printf("[警告计数] 加载失败（忽略）: %v", err)
		return
	}
	warnMu.Lock()
	defer warnMu.Unlock()
	for k, v := range f.Users {
		warnCounts[k] = v
	}
	log.Printf("[警告计数] 已加载 %d 个账号的警告状态", len(warnCounts))
}

// saveWarnState 落盘（原子写；仅在脏时执行）
func saveWarnState() {
	path := warnStatePath()
	warnMu.Lock()
	defer warnMu.Unlock()
	if !warnDirty {
		return
	}
	// 清理窗口外过期项后写入
	now := time.Now().Unix()
	cutoff := now - int64(warnWindow/time.Second)
	for k, v := range warnCounts {
		if v.LastTs < cutoff {
			delete(warnCounts, k)
		}
	}
	f := warnStateFile{Users: warnCounts}
	data, err := json.Marshal(f)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := common.GuardedWriteFile(tmp, data, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		return
	}
	warnDirty = false
	log.Printf("[警告计数] 已保存 %d 个账号状态", len(warnCounts))
}

// StartWarnPersistLoop 定时落盘（1 分钟间隔，脏时写；由 moderation 的 BayesInit 装配调用）
func StartWarnPersistLoop() {
	StartWarnPersistLoopContext(context.Background())
}

// StartWarnPersistLoopContext makes warning-state persistence stop during a
// graceful shutdown while retaining the legacy wrapper for embedders/tests.
func StartWarnPersistLoopContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[警告计数] 定时保存 panic 已恢复: %v", r)
			}
		}()
		t := time.NewTicker(warnSaveInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				saveWarnState()
			}
		}
	}()
}

// ResetWarnForTest 清空警告计数（测试用；防止测试间状态污染）
func ResetWarnForTest() {
	warnMu.Lock()
	defer warnMu.Unlock()
	warnCounts = map[string]warnEntry{}
	warnDirty = false
}
