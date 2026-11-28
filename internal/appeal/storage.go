package appeal

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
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
//
// R113（A1）防滥用上限不得被静默重置：
//  1. 写盘统一走 common.AtomicWriteFile（临时文件 + rename）——进程崩溃、
//     磁盘满或写入中断不再把活文件截断成半截 JSON；
//  2. 每次落盘额外刷新 appeal_data.json.bak 快照，主文件损坏时可回退；
//  3. 读取失败时先做抢救式解析（截断只会丢尾部，已写出的完整条目可救回），
//     再回退备份；两条路径都失败才记录告警，并把存储标记为 degraded ——
//     此时无法证明任何用户的剩余次数，按"已用满"保守处理（fail-closed），
//     绝不静默当 0 放行无限次解封。

const MaxAppealCount = 3

// appealCountBakSuffix 计数快照后缀（与主文件同目录）。
const appealCountBakSuffix = ".bak"

var (
	appealMu    sync.Mutex
	appealCount = map[int64]int{} // userID -> 成功解封次数
	appealPath  string
	// appealStorageDegraded 主文件与备份都无法解析时为 true：计数不可信，
	// 防滥用上限必须保守地按已用满处理。
	appealStorageDegraded bool
)

func initAppealStorage() {
	if appealPath != "" {
		return
	}
	dir := filepath.Dir(os.Getenv("CONFIG_PATH"))
	if dir == "" || dir == "." {
		dir = "/opt/tg-unban-bot"
	}
	appealPath = filepath.Join(dir, "appeal_data.json")
	counts, err := readAppealCounts(appealPath)
	if err == nil {
		appealCount = counts
		return
	}
	if os.IsNotExist(err) {
		return // 首次运行：没有计数文件属正常
	}
	// 主文件不可用（截断/损坏/权限）：先尝试备份快照，避免上限归零。
	log.Printf("[申诉] 计数文件不可用: %s: %v — 尝试从备份恢复", appealPath, err)
	backup, bakErr := readAppealCounts(appealPath + appealCountBakSuffix)
	if bakErr != nil {
		appealStorageDegraded = true
		log.Printf("[申诉] 备份亦不可用: %s: %v — 解封计数无法恢复；防滥用上限按已用满处理（需人工核查），不会静默归零",
			appealPath+appealCountBakSuffix, bakErr)
		return
	}
	appealCount = backup
	log.Printf("[申诉] 已从备份恢复 %d 个用户的解封计数", len(backup))
}

// readAppealCounts 读取计数文件。严格解析失败时先做抢救式解析，仍失败才返回错误。
func readAppealCounts(path string) (map[int64]int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	counts := map[int64]int{}
	if err := json.Unmarshal(raw, &counts); err == nil {
		return counts, nil
	} else if salvaged := salvageAppealCounts(raw); len(salvaged) > 0 {
		log.Printf("[申诉] 计数文件 %s 解析失败（%v），已抢救式恢复 %d 个用户的计数", path, err, len(salvaged))
		return salvaged, nil
	} else {
		return nil, fmt.Errorf("解析 %s 失败: %w", path, err)
	}
}

// appealCountEntry 匹配 JSON 中形如 "12345": 2 的完整键值对：被截断的文件
// 尾部会缺失，但此前写出的完整条目仍能逐个救回。
var appealCountEntry = regexp.MustCompile(`"(-?\d{1,20})"\s*:\s*(\d{1,9})`)

func salvageAppealCounts(raw []byte) map[int64]int {
	counts := map[int64]int{}
	for _, m := range appealCountEntry.FindAllSubmatch(raw, -1) {
		uid, uidErr := strconv.ParseInt(string(m[1]), 10, 64)
		n, nErr := strconv.Atoi(string(m[2]))
		if uidErr != nil || nErr != nil || n < 0 {
			continue
		}
		if n > counts[uid] {
			counts[uid] = n
		}
	}
	return counts
}

// saveAppealCount 原子落盘计数并刷新备份快照。任何失败都必须留痕：静默失败
// 等于下次启动时防滥用上限归零。
func saveAppealCount() {
	if appealPath == "" {
		return
	}
	raw, err := json.MarshalIndent(appealCount, "", "  ")
	if err != nil {
		log.Printf("[申诉] 计数序列化失败: %v", err)
		return
	}
	if err := common.AtomicWriteFile(appealPath, raw, 0600); err != nil {
		log.Printf("[申诉] 计数落盘失败 %s: %v", appealPath, err)
		return
	}
	if err := common.AtomicWriteFile(appealPath+appealCountBakSuffix, raw, 0600); err != nil {
		log.Printf("[申诉] 计数备份落盘失败 %s: %v", appealPath+appealCountBakSuffix, err)
	}
}

// GetAppealCount 用户累计解封次数。计数不可信时返回 MaxAppealCount（fail-closed：
// 上限宁可误拒也不能静默归零）。
func GetAppealCount(userID int64) int {
	appealMu.Lock()
	defer appealMu.Unlock()
	initAppealStorage()
	if appealStorageDegraded {
		return MaxAppealCount
	}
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
		dir = "/opt/tg-unban-bot"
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
	// R125：本次事故的直接写入点（未设 CONFIG_PATH 时曾覆盖生产文件）。
	if err := common.GuardedWriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	os.Rename(tmp, path)
}
