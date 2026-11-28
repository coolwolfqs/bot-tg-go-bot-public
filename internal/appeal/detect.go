package appeal

// R124：/start 时自动识别该用户**当前确实被限制**的托管群。
//
// 判据与申诉执行侧**同源**：都走 `appealGetMember`（Telegram getChatMember）+
// `appealRestrictionKind`，因此不会出现"识别说受限、执行说未受限"的分叉。
// 扫描为只读操作，失败（网络/权限）按"未受限"处理，绝不阻塞或改变申诉判定。

import (
	"log"
	"sort"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

// appealRestrictedGroup 一个"确实被限制"的托管群及其申诉动作。
type appealRestrictedGroup struct {
	ChatID int64
	Name   string
	Action string // "unban" / "unmute"
}

// appealDetectConcurrency 受限群扫描的并发度（托管群数量有限；4 路可把 12 群压到 3 轮）。
const appealDetectConcurrency = 4

// ── R128：/start 受限扫描的 60s 突发限频（**不做缓存**） ────────────────────────
//
// 生产数据（lead 实测，journald 近 7 天）：/start 121 次 / 51 用户，单用户 1 分钟内最多 4 次
// → 约 48 次 getChatMember/分钟（当前不致命，但恶意刷可放大到上千次/分钟，挤占 bot 的
// Telegram 配额、延迟封禁/删除 → 直接影响审核时效）。
//
// 方案：**只做突发限频**——同一用户 60 秒内最多 5 次**真实扫描**（≤5×托管群数 次 API/分钟/用户），
// 超限时不扫描、回复"操作过于频繁"并打一行限频日志。
// 阈值依据（lead 复核）：生产 7 天实测**单用户 1 分钟内最大 /start 次数 = 4**（正常重试模式），
// 取 5 留 1 次余量、不误挡已观测行为；上限 5×12 = 60 次 API/分钟/用户，仍比"无上限"低一个数量级。
// **不做 TTL 缓存**（lead 裁决）：缓存会让"两次 /start 之间限制被解除 → 第二次立即反映"的
// R124 实时语义失效（最长 30s 过期状态），而防刷目标由限频承担已足够。
// 因此每次未超限的 /start 都**实时扫描**，R124 的三条路径与实时性完全不变。

const (
	// restrictScanWindow 真实扫描的限频窗口。
	restrictScanWindow = 60 * time.Second
	// restrictScanBurstMax 限频窗口内允许的真实扫描次数（兜底防刷）。
	// 取值依据：生产 7 天实测单用户 1 分钟内最大 /start = 4 次（正常重试），取 5 留 1 次余量；
	// 上限 = 5×托管群数 次 API/分钟/用户（当前 12 群 → 60 次/分钟），仍比无上限低一个数量级。
	restrictScanBurstMax = 5
)

var (
	restrictScanMu    sync.Mutex
	restrictScanTimes = map[int64][]time.Time{}
	// restrictScanNow 时钟（测试可注入假时钟，生产为 time.Now）。
	restrictScanNow = time.Now
)

// ResetRestrictScanStateForTest 清空限频状态与时钟（测试隔离用；生产代码不调用）。
func ResetRestrictScanStateForTest() {
	restrictScanMu.Lock()
	restrictScanTimes = map[int64][]time.Time{}
	restrictScanNow = time.Now
	restrictScanMu.Unlock()
}

// SetRestrictScanClockForTest 注入时钟（nil 恢复 time.Now；测试用）。
func SetRestrictScanClockForTest(fn func() time.Time) {
	restrictScanMu.Lock()
	if fn == nil {
		restrictScanNow = time.Now
	} else {
		restrictScanNow = fn
	}
	restrictScanMu.Unlock()
}

// restrictThrottleLogAt 限频日志节流（每用户 60s 最多一行，避免被刷时日志放大）。
var (
	restrictThrottleLogMu sync.Mutex
	restrictThrottleLogAt = map[int64]time.Time{}
)

// logRestrictScanThrottled 记录一行限频日志（含 userID，不含任何隐私文本）。
func logRestrictScanThrottled(userID int64) {
	now := time.Now()
	restrictThrottleLogMu.Lock()
	last, ok := restrictThrottleLogAt[userID]
	if ok && now.Sub(last) < time.Minute {
		restrictThrottleLogMu.Unlock()
		return
	}
	restrictThrottleLogAt[userID] = now
	restrictThrottleLogMu.Unlock()
	log.Printf("[申诉] /start 受限扫描被限频: user=%d（%ds 内已 %d 次真实扫描，本次不扫描、不改变申诉状态）",
		userID, int(restrictScanWindow.Seconds()), restrictScanBurstMax)
}

// detectRestrictedGroupsLimited 是 detectRestrictedGroups 的**突发限频**包装（R128）：
//   - 60s 内真实扫描已达 restrictScanBurstMax 次 → (nil, true)，**0 次 API**；
//   - 否则执行一次真实扫描 → (groups, false)。
//
// **不做缓存**：每次未超限的 /start 都实时扫描，保证 R124 的实时语义不变。
// userID==0 无法归因，不计数（直接扫描，与 R124 行为一致）。
func detectRestrictedGroupsLimited(bot *tgbotapi.BotAPI, userID int64) (groups []appealRestrictedGroup, throttled bool) {
	if bot == nil || userID == 0 {
		return detectRestrictedGroups(bot, userID), false
	}
	restrictScanMu.Lock()
	now := restrictScanNow()
	kept := restrictScanTimes[userID][:0]
	for _, ts := range restrictScanTimes[userID] {
		if now.Sub(ts) < restrictScanWindow {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= restrictScanBurstMax {
		restrictScanTimes[userID] = kept
		restrictScanMu.Unlock()
		return nil, true
	}
	restrictScanTimes[userID] = append(kept, now)
	restrictScanMu.Unlock()
	return detectRestrictedGroups(bot, userID), false
}

// detectRestrictedGroups 返回该用户当前被限制的群（按 ChatID 升序，便于确定性测试与展示）。
func detectRestrictedGroups(bot *tgbotapi.BotAPI, userID int64) []appealRestrictedGroup {
	if bot == nil || userID == 0 {
		return nil
	}
	ids := common.GetManagedGroupIDs()
	if len(ids) == 0 {
		return nil
	}
	type result struct {
		group appealRestrictedGroup
		ok    bool
	}
	results := make([]result, len(ids))
	sem := make(chan struct{}, appealDetectConcurrency)
	var wg sync.WaitGroup
	for i, cid := range ids {
		wg.Add(1)
		go func(i int, cid int64) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			member, err := appealGetMember(bot, cid, userID)
			if err != nil {
				return // 网络/权限失败 → 视为未受限，不阻塞申诉流程
			}
			action := appealRestrictionKind(member)
			if action == "" {
				return
			}
			results[i] = result{group: appealRestrictedGroup{
				ChatID: cid,
				Name:   common.GetGroupName(cid),
				Action: action,
			}, ok: true}
		}(i, cid)
	}
	wg.Wait()

	out := make([]appealRestrictedGroup, 0, len(results))
	for _, r := range results {
		if r.ok {
			out = append(out, r.group)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ChatID < out[j].ChatID })
	return out
}

// restrictedActions 把识别结果转成 UserAppeal.RestrictedActions（cid → action）。
func restrictedActions(groups []appealRestrictedGroup) map[int64]string {
	if len(groups) == 0 {
		return nil
	}
	m := make(map[int64]string, len(groups))
	for _, g := range groups {
		m[g.ChatID] = g.Action
	}
	return m
}

// appealActionLabel 动作的中文标签（与既有流程文案一致）。
func appealActionLabel(action string) string {
	if action == "unban" {
		return "封禁"
	}
	return "禁言"
}
