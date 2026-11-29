package moderation

import (
	"path/filepath"
	"testing"
)

func TestRiskMemoryPersistAcrossRestart(t *testing.T) {
	resetNoBanRiskForTest()
	resetProbeWatchForTest()
	resetFamilyClusterForTest()
	resetRiskMemoryPersistForTest()
	t.Cleanup(func() {
		resetNoBanRiskForTest()
		resetProbeWatchForTest()
		resetFamilyClusterForTest()
		resetRiskMemoryPersistForTest()
	})

	path := filepath.Join(t.TempDir(), "risk_memory.json")
	t.Setenv("RISK_MEMORY_PATH", path)

	chinaChat := int64(-1001223210400)
	beijingChat := int64(-1001000000001)

	// 写入 3 类风控状态
	recordNoBanViolation(91001, chinaChat, true)
	maybeStartProbeWatch(91002, beijingChat, true, 1, 25, "你好", false)
	recordFamilySpamHit(91003, "小十七49.9 果料 萝莉")
	recordFamilySpamHit(91004, "嫩妹 小十七萝莉网课49.9")

	markRiskMemoryDirty()
	flushRiskMemory()

	// 模拟进程重启：清空全部内存态，再从磁盘恢复
	resetNoBanRiskForTest()
	resetProbeWatchForTest()
	resetFamilyClusterForTest()
	loadRiskMemory()

	if boost, _ := crossGroupNoBanRiskBoost(91001, beijingChat); boost != 20 {
		t.Fatalf("重启后应恢复跨群 NoBan 风险记忆 (+20), got %d", boost)
	}
	if !isProbeWatched(91002) {
		t.Fatal("重启后应恢复 24h 试探观察期")
	}
	if matched, _, clones := checkFamilyClusterAlert(91005, "小十七49.9 果料 萝莉", 0); !matched || clones < 2 {
		t.Fatalf("重启后应恢复家族集群警戒, got matched=%v clones=%d", matched, clones)
	}

	// R157：解封清空内存态后必须置脏，确保 PersistNow/flushRiskMemory 真正从磁盘移除旧记录
	clearNoBanRiskMemory(91001)
	clearProbeWatch(91002)
	flushRiskMemory()

	resetNoBanRiskForTest()
	resetProbeWatchForTest()
	loadRiskMemory()
	if boost, _ := crossGroupNoBanRiskBoost(91001, beijingChat); boost != 0 {
		t.Fatalf("解封落盘后重启不应残留 NoBan 风险记忆, got %d", boost)
	}
	if isProbeWatched(91002) {
		t.Fatal("解封落盘后重启不应残留 24h 试探观察期")
	}
}
