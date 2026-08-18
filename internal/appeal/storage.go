package appeal

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"tg-go-bot/internal/common"
)

// ── 解封次数限制 ─────────────────────────────────────────
//
// 同一用户累计解封（unban/unmute）超过 MaxAppealCount 次后，
// 不再自动解封，提示联系管理员处理（防止滥用申诉）。
// 计数持久化到 appeal_data.json（CONFIG_PATH 同目录）。

const MaxAppealCount = 3

var (
	appealMu    sync.Mutex
	appealCount = map[int64]int{} // userID -> 成功解封次数
	appealPath  string
)

func initAppealStorage() {
	if appealPath != "" {
		return
	}
	dir := filepath.Dir(os.Getenv("CONFIG_PATH"))
	if dir == "" || dir == "." {
		dir = "/var/lib/tg-go-bot"
	}
	appealPath = filepath.Join(dir, "appeal_data.json")
	if raw, err := os.ReadFile(appealPath); err == nil {
		json.Unmarshal(raw, &appealCount)
	}
}

func saveAppealCount() {
	if appealPath == "" {
		return
	}
	if raw, err := json.MarshalIndent(appealCount, "", "  "); err == nil {
		if err := os.WriteFile(appealPath, raw, 0600); err == nil {
			_ = os.Chmod(appealPath, 0600)
		}
	}
}

// GetAppealCount 用户累计解封次数
func GetAppealCount(userID int64) int {
	appealMu.Lock()
	defer appealMu.Unlock()
	initAppealStorage()
	return appealCount[userID]
}

// IncAppealCount 增加一次成功解封，返回最新次数
func IncAppealCount(userID int64) int {
	appealMu.Lock()
	defer appealMu.Unlock()
	initAppealStorage()
	appealCount[userID]++
	saveAppealCount()
	return appealCount[userID]
}

// ── 申诉会话状态持久化（08-06 修复：重启后卡在选择群组页面） ──
// 状态此前纯内存：bot 频繁重启（部署）即清空——用户点群组按钮时 getAppeal 返回 nil、
// 静默无响应，永久卡在选择群组页面。现持久化到 appeal_state.json，
// 跨重启恢复进行中的申诉；TTL 30 分钟（重启时只恢复未过期的会话）。
const appealStateTTL = 30 * time.Minute

var (
	appealStatePath string
	appealStateOnce sync.Once
)

type persistedAppeal struct {
	State      common.AppealState `json:"state"`
	Action     string             `json:"action,omitempty"`
	TargetCID  int64              `json:"target_cid,omitempty"`
	TargetName string             `json:"target_name,omitempty"`
	Ts         int64              `json:"ts"`
}

func appealStateFile() string {
	if appealStatePath != "" {
		return appealStatePath
	}
	dir := filepath.Dir(os.Getenv("CONFIG_PATH"))
	if dir == "" || dir == "." {
		dir = "/var/lib/tg-go-bot"
	}
	appealStatePath = filepath.Join(dir, "appeal_state.json")
	return appealStatePath
}

// loadAppealStates 首次访问时恢复进行中的申诉（未过期）
func loadAppealStates() {
	appealStateOnce.Do(func() {
		raw, err := os.ReadFile(appealStateFile())
		if err != nil {
			return // 首次运行无文件，静默
		}
		var m map[string]persistedAppeal
		if err := json.Unmarshal(raw, &m); err != nil {
			log.Printf("[申诉] 状态加载失败（忽略）: %v", err)
			return
		}
		now := time.Now()
		appealsMu.Lock()
		defer appealsMu.Unlock()
		for k, v := range m {
			uid, err := strconv.ParseInt(k, 10, 64)
			if err != nil {
				continue
			}
			if now.Sub(time.Unix(v.Ts, 0)) > appealStateTTL {
				continue // 过期会话不恢复
			}
			appeals[uid] = &common.UserAppeal{
				State: v.State, Action: v.Action,
				TargetCID: v.TargetCID, TargetName: v.TargetName,
			}
		}
		if n := len(appeals); n > 0 {
			log.Printf("[申诉] 已恢复 %d 个进行中的申诉会话", n)
		}
	})
}

// persistAppeals 落盘当前申诉状态（原子写；会话变更时调用）
func persistAppeals() {
	appealsMu.RLock()
	m := make(map[string]persistedAppeal, len(appeals))
	now := time.Now().Unix()
	for uid, a := range appeals {
		m[strconv.FormatInt(uid, 10)] = persistedAppeal{
			State: a.State, Action: a.Action,
			TargetCID: a.TargetCID, TargetName: a.TargetName,
			Ts: now,
		}
	}
	appealsMu.RUnlock()
	raw, err := json.Marshal(m)
	if err != nil {
		return
	}
	path := appealStateFile()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	os.Rename(tmp, path)
}
