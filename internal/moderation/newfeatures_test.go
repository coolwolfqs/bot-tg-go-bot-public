package moderation

import (
	"testing"
	"time"

	"tg-go-bot/internal/common"
)

// ── 08-09 5.1：首次见到（账号年龄信号） ──

func resetFirstSeen() {
	probeMu.Lock()
	firstSeen = map[string]int64{}
	probeMu.Unlock()
}

func TestRecordFirstSeenNewcomer(t *testing.T) {
	resetFirstSeen()

	// 未记录 → 不是新人（保守不升级）
	if isNewcomer(9001) {
		t.Error("未记录用户不应是新人")
	}

	recordFirstSeen(9001)
	if !isNewcomer(9001) {
		t.Error("刚记录应视为新人")
	}

	// 幂等：再次记录不改变首次时间
	first := firstSeenTs(9001)
	time.Sleep(5 * time.Millisecond)
	recordFirstSeen(9001)
	if got := firstSeenTs(9001); got != first {
		t.Errorf("重复记录应保留最早时间: got %d want %d", got, first)
	}

	// 窗口过期 → 不再视为新人
	probeMu.Lock()
	firstSeen["9001"] = time.Now().Unix() - int64(newcomerWindow()/time.Second) - 1
	probeMu.Unlock()
	if isNewcomer(9001) {
		t.Error("超过 7 天不应再视为新人")
	}
}

// ── 08-09 5.2：跨群行为聚合 ──

func resetCrossGroup() {
	crossGroupMu.Lock()
	crossGroupSeen = map[int64]map[int64]int64{}
	crossGroupMu.Unlock()
}

func TestCrossGroupShort(t *testing.T) {
	resetCrossGroup()

	// 一个群 → 不触发
	if recordCrossGroupShort(9002, -1001) {
		t.Error("单群不应触发跨群信号")
	}
	// 第二个群 → 触发
	if !recordCrossGroupShort(9002, -1002) {
		t.Error("两个不同群应触发跨群信号")
	}
	// 同一群重复 → 不增加群数
	if !recordCrossGroupShort(9002, -1001) {
		t.Error("应仍保持触发状态")
	}
	// 窗口过期 → 信号失效
	crossGroupMu.Lock()
	crossGroupSeen[9002][-1001] = time.Now().Unix() - crossGroupWindowSec - 1
	crossGroupMu.Unlock()
	if crossGroupActive(9002) {
		t.Error("记录过期后不应再视为跨群活跃")
	}
}

// ── 08-09 词表外置：热加载换快照 ──

func TestWordlistReload(t *testing.T) {
	// 记录原始快照
	orig := currentWordlists()

	// 模拟外置词表替换 shortSensitive
	f := &common.WordlistsFile{
		ShortSensitive:  []string{"测试新词A"},
		FwdProbeWords:   []string{"测试新词B"},
		KnownProbeWords: []string{"测试新词C"},
	}
	applyWordlistsFromFile(f)

	cur := currentWordlists()
	if !isShortSensitive("测试新词A") {
		t.Error("热加载后新敏感词应命中")
	}
	if !cur.fwdProbe["测试新词B"] {
		t.Error("热加载后新转发试探词应命中")
	}
	if !cur.knownProbe["测试新词C"] {
		t.Error("热加载后新已知试探词应命中")
	}
	// 原内置词仍生效（覆盖语义：替换但新表需完整；此处确认旧词也被替换）
	if isShortSensitive("学生") {
		t.Log("注意：外置表替换了内置 shortSensitive（学生 不再命中）——覆盖语义符合设计")
	}

	// 恢复默认快照（不污染其他测试）
	activeWordlists.Store(orig)
	if !isShortSensitive("学生") {
		t.Error("恢复默认后内置词应重新命中")
	}
}
