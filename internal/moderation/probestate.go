package moderation

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"tg-go-bot/internal/common"
)

// ── 账号试探计数（L4 账号行为层，持久化）──────────────────
//
// 垃圾号换词试探（轲抈→偭复→仩復…）时，单条消息可能漏网，但「同一账号
// 反复发试探」是稳定信号。按 userID 累计各类试探命中数（生僻字/变体字/
// 无意义短串），跨重启持久化（R11）：
//   第 1 次 → 删+警告；第 2 次起 → 封禁（换词试探刷屏）
// 计数窗口 72h（超时自动清零），防止长期误伤累积；上限防膨胀。
//
// 与 countMeaninglessShort 的区别：后者只看"无意义短消息"且内存态（同
// 会话内）；probe 计数跨种类（生僻/变体/无意义）、跨群、跨重启。

const (
	probeWindow       = 72 * time.Hour
	probeSaveInterval = 1 * time.Minute
	probeMaxUsers     = 5000 // 防膨胀：超出清空过期项
)

func probeBanThreshold() int { return common.GetBotSettings().Behavior.ProbeBanCount }
func newcomerWindow() time.Duration {
	return time.Duration(common.GetBotSettings().Behavior.NewcomerDays) * 24 * time.Hour
}
func newcomerWindowForChat(chatID int64) time.Duration {
	return time.Duration(common.GetEffectiveSettings(chatID).Behavior.NewcomerDays) * 24 * time.Hour
}

// probeEntry 单账号试探状态
type probeEntry struct {
	Count  int   `json:"count"`
	LastTs int64 `json:"last_ts"`
}

// probeStateFile 落盘格式
// 08-09 5.1：FirstSeen 记录机器人**首次见到**该用户的 unix 时间——
// 账号年龄信号的本地替代（getChat 对用户不返回 date 字段，官方 API 的 date 仅群/频道）。
// 垃圾家族全是新注册号（栗子家族 6 马甲/广州签到 20+ 号），「机器人首次见到 ≤7 天 + 试探信号」
// = 新号试探实锤。持久化：防止重启后老用户丢失 first-seen 被误判为新人。
type probeStateFile struct {
	Users     map[string]probeEntry `json:"users"` // key: userID 字符串
	FirstSeen map[string]int64      `json:"first_seen,omitempty"`
}

var (
	probeMu       sync.RWMutex
	probeCounts   = map[string]probeEntry{}
	firstSeen     = map[string]int64{} // userID 或 chatID:userID -> 首次见到 unix 秒
	probeDirty    bool
	probeLoadOnce sync.Once
)

// probeStatePath 试探状态路径（可用环境变量覆盖）
func probeStatePath() string {
	if p := os.Getenv("PROBE_STATE_PATH"); p != "" {
		return p
	}
	return "/var/lib/tg-go-bot/probe_state.json"
}

// recordFirstSeen 记录机器人首次见到用户的时间（幂等：只保留最早一次）。
// 在 HandleGroupMessage 入口对每个发送者调用（map 写仅新用户发生，零热路径开销）。
func recordFirstSeen(userID int64) {
	recordFirstSeenInChat(0, userID)
}

func recordFirstSeenInChat(chatID, userID int64) {
	key := fmt.Sprintf("%d", userID)
	if chatID != 0 {
		key = fmt.Sprintf("%d:%d", chatID, userID)
	}
	probeMu.Lock()
	defer probeMu.Unlock()
	if _, ok := firstSeen[key]; ok {
		return
	}
	if chatID != 0 {
		// Preserve the age of legacy user-only records while migrating them to
		// the group-scoped key. This avoids turning established users into
		// newcomers merely because the bot upgraded its state format.
		if legacy := firstSeen[fmt.Sprintf("%d", userID)]; legacy > 0 {
			firstSeen[key] = legacy
			probeDirty = true
			return
		}
	}
	firstSeen[key] = time.Now().Unix()
	probeDirty = true
}

// firstSeenTs 查询机器人首次见到用户的时间（0 = 从未记录）
func firstSeenTs(userID int64) int64 {
	probeMu.RLock()
	defer probeMu.RUnlock()
	return firstSeen[fmt.Sprintf("%d", userID)]
}

func firstSeenTsForChat(userID, chatID int64) int64 {
	probeMu.RLock()
	defer probeMu.RUnlock()
	if ts := firstSeen[fmt.Sprintf("%d:%d", chatID, userID)]; ts > 0 {
		return ts
	}
	// Backward compatibility with probe_state.json written before first-seen
	// became group-scoped. New observations always use the scoped key.
	return firstSeen[fmt.Sprintf("%d", userID)]
}

// isNewcomer 该用户是否为「机器人视角的新账号」（首次见到 ≤ 窗口）。
// 08-09 5.1：新号 + 试探信号 = 实锤（垃圾家族全为新注册号，机器人首次见到时正是
// 他们加入+试探的窗口）；老用户（>7 天）不受影响，零误伤。
// 注意：未记录（firstSeen=0，如持久化文件缺失/启动初期）→ 返回 false（保守不升级）。
func isNewcomer(userID int64) bool {
	ts := firstSeenTs(userID)
	if ts <= 0 {
		return false
	}
	return time.Now().Unix()-ts < int64(newcomerWindow()/time.Second)
}

func isNewcomerForChat(userID, chatID int64) bool {
	ts := firstSeenTsForChat(userID, chatID)
	return ts > 0 && time.Now().Unix()-ts < int64(newcomerWindowForChat(chatID)/time.Second)
}
func bumpProbe(userID int64) int {
	key := fmt.Sprintf("%d", userID)
	now := time.Now().Unix()
	probeMu.Lock()
	defer probeMu.Unlock()
	e := probeCounts[key]
	if now-e.LastTs > int64(probeWindow/time.Second) {
		e = probeEntry{}
	}
	e.Count++
	e.LastTs = now
	probeCounts[key] = e
	probeDirty = true
	// 防膨胀：超出上限时清理过期项
	if len(probeCounts) > probeMaxUsers {
		cutoff := now - int64(probeWindow/time.Second)
		for k, v := range probeCounts {
			if v.LastTs < cutoff {
				delete(probeCounts, k)
			}
		}
	}
	return e.Count
}

// probeCount 查询账号当前试探计数（窗口内）
func probeCount(userID int64) int {
	key := fmt.Sprintf("%d", userID)
	now := time.Now().Unix()
	probeMu.Lock()
	defer probeMu.Unlock()
	e := probeCounts[key]
	if now-e.LastTs > int64(probeWindow/time.Second) {
		delete(probeCounts, key)
		return 0
	}
	return e.Count
}

// loadProbeState 启动时加载账号试探计数（重启不丢，R11）
func loadProbeState() {
	path := probeStatePath()
	data, err := os.ReadFile(path)
	if err != nil {
		return // 首次运行无文件，静默
	}
	var f probeStateFile
	if err := json.Unmarshal(data, &f); err != nil {
		log.Printf("[试探计数] 加载失败（忽略）: %v", err)
		return
	}
	probeMu.Lock()
	defer probeMu.Unlock()
	for k, v := range f.Users {
		probeCounts[k] = v
	}
	for k, v := range f.FirstSeen {
		if v > 0 {
			firstSeen[k] = v
		}
	}
	log.Printf("[试探计数] 已加载 %d 个账号的试探状态, %d 个账号的首次见到时间", len(probeCounts), len(firstSeen))
}

func ensureProbeStateLoaded() {
	probeLoadOnce.Do(loadProbeState)
}

// saveProbeState 落盘（原子写；仅在脏时执行）
func saveProbeState() {
	path := probeStatePath()
	probeMu.Lock()
	defer probeMu.Unlock()
	if !probeDirty {
		return
	}
	// 清理窗口外过期项后写入
	now := time.Now().Unix()
	cutoff := now - int64(probeWindow/time.Second)
	for k, v := range probeCounts {
		if v.LastTs < cutoff {
			delete(probeCounts, k)
		}
	}
	// firstSeen 是“已知老用户”事实，不能按时间删除；删除后该用户下次发言会被
	// 重新记录为新人并进入激进规则，造成周期性误判。按用户永久保留，规模仅 O(用户数)。
	f := probeStateFile{Users: probeCounts, FirstSeen: firstSeen}
	data, err := json.Marshal(f)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		return
	}
	probeDirty = false
	log.Printf("[试探计数] 已保存 %d 个账号状态, %d 个首次见到时间", len(probeCounts), len(firstSeen))
}

// startProbePersistLoop 定时落盘（1 分钟间隔，脏时写）
func startProbePersistLoop() {
	startProbePersistLoopContext(context.Background())
}

func startProbePersistLoopContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[试探计数] 定时保存 panic 已恢复: %v", r)
			}
		}()
		t := time.NewTicker(probeSaveInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				saveProbeState()
			}
		}
	}()
}
