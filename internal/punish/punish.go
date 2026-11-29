// Package punish 处罚域（R38 架构重构：惩罚状态从检测引擎 moderation 中剥离）。
//
// 职责：跨模块共享的「处罚」能力与状态——封禁冷却、自动警告升级计数、跨群同步封禁。
// 数据所有权（数据内聚）：本包是 banCooldownTs / warnCounts / 跨群封禁 的唯一持有者，
// 不依赖任何业务模块（仅 common 配置 + tgapi 传输层）。
//
// 依赖方向（低耦合）：moderation（检测引擎）→ punish（处罚域），
// admin（管理命令）/appeal（申诉）→ punish，三者均不再互相纠缠。
//
// 状态持久化：warnCounts → warn_state.json（与 probe_state 同模式、独立文件互不影响）；
// banCooldown 内存态（30 分钟窗口短，重启由操作者控制——攻击者无法触发重启）。
package punish

import (
	"sync"
	"time"
)

// ── 封禁冷却（08-06 防滥用） ─────────────────────────────
//
// 漏洞：垃圾号被 bot 封禁后立即通过私聊机器人自解封（3 次点击）——
// 封了秒解 = 形同虚设，且可被自动化脚本批量执行。
//
// 方案：封禁时记录时间戳，申诉模块据此拒绝「刚被封禁」的用户
// （冷却期内不能自动解封，需等冷却结束或联系管理员）。
// 内存态：冷却窗口短（30 分钟），重启由操作者控制（攻击者无法触发重启）。

const (
	BanAppealCooldown   = 30 * time.Minute
	banCooldownMaxUsers = 5000 // 防膨胀
)

var (
	banCooldownMu sync.Mutex
	banCooldownTs = map[int64]int64{} // userID -> 最近封禁 unix 时间戳
)

// RecordBan 记录一次封禁（审核链 handleSpam / 投票裁决 执行禁言时调用）
func RecordBan(userID int64) {
	now := time.Now().Unix()
	banCooldownMu.Lock()
	banCooldownTs[userID] = now
	// 防膨胀：清理过期项
	if len(banCooldownTs) > banCooldownMaxUsers {
		cutoff := now - int64(BanAppealCooldown/time.Second)
		for k, v := range banCooldownTs {
			if v < cutoff {
				delete(banCooldownTs, k)
			}
		}
	}
	banCooldownMu.Unlock()
}

// BanCooldownRemaining 返回该用户封禁冷却剩余时间；0 = 可申诉
func BanCooldownRemaining(userID int64) time.Duration {
	banCooldownMu.Lock()
	defer banCooldownMu.Unlock()
	ts, ok := banCooldownTs[userID]
	if !ok {
		return 0
	}
	elapsed := time.Since(time.Unix(ts, 0))
	if elapsed >= BanAppealCooldown {
		delete(banCooldownTs, userID)
		return 0
	}
	return BanAppealCooldown - elapsed
}

// ClearBanCooldown removes the automatic-ban cooldown after a verified
// successful appeal.  It does not grant any Telegram permission by itself;
// the appeal flow performs Telegram state convergence before calling it.
func ClearBanCooldown(userID int64) {
	banCooldownMu.Lock()
	delete(banCooldownTs, userID)
	banCooldownMu.Unlock()
}

// ── 测试辅助（ForTest 后缀；仅供其他包的测试注入/检查状态，生产代码勿用） ──

// ClearBanCooldownForTest 清除指定用户的冷却记录（测试防污染）
func ClearBanCooldownForTest(userID int64) {
	ClearBanCooldown(userID)
}

// ResetBanCooldownsForTest 清空全部自动封禁冷却记录（测试防跨用例污染；生产勿用）。
func ResetBanCooldownsForTest() {
	banCooldownMu.Lock()
	banCooldownTs = map[int64]int64{}
	banCooldownMu.Unlock()
}

// SeedBanCooldownForTest 注入冷却时间戳（测试模拟过期/防膨胀场景）
func SeedBanCooldownForTest(userID int64, ts int64) {
	banCooldownMu.Lock()
	banCooldownTs[userID] = ts
	banCooldownMu.Unlock()
}

// BanCooldownSizeForTest 冷却表条目数（测试防膨胀断言）
func BanCooldownSizeForTest() int {
	banCooldownMu.Lock()
	defer banCooldownMu.Unlock()
	return len(banCooldownTs)
}

// SeedWarnForTest 注入/清除指定用户的警告计数（LastTs=now；测试防污染）
func SeedWarnForTest(userID int64, count int) {
	key := fmtWarnKey(userID)
	warnMu.Lock()
	if count <= 0 {
		delete(warnCounts, key)
	} else {
		warnCounts[key] = warnEntry{Count: count, LastTs: time.Now().Unix()}
	}
	warnMu.Unlock()
}

// SeedWarnLastTsForTest 修改指定用户警告的最后时间戳（测试模拟 72h 窗口过期）
func SeedWarnLastTsForTest(userID int64, lastTs int64) {
	key := fmtWarnKey(userID)
	warnMu.Lock()
	if e, ok := warnCounts[key]; ok {
		e.LastTs = lastTs
		warnCounts[key] = e
	}
	warnMu.Unlock()
}
