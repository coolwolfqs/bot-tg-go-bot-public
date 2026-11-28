package common

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// ── R38 架构重构：审核开关归一到 common + 持久化 ──

func resetPrefs() {
	prefsMu.Lock()
	prefs = map[int64]bool{}
	prefsDirty = false
	prefsVersion = 1
	prefsMu.Unlock()
}

func TestGroupPrefsBasics(t *testing.T) {
	resetPrefs()
	// 未设置 → 默认开启
	if !IsModerationEnabled(-1001234) {
		t.Error("未设置群应默认开启审核")
	}
	// 显式关闭 → 关闭
	SetModeration(-1001234, false)
	if IsModerationEnabled(-1001234) {
		t.Error("/modoff 后应关闭")
	}
	// 再开启
	SetModeration(-1001234, true)
	if !IsModerationEnabled(-1001234) {
		t.Error("/modon 后应开启")
	}
	// 群隔离
	if !IsModerationEnabled(-1005678) {
		t.Error("其他群不受影响，应默认开启")
	}
}

// 持久化往返：/modoff 的群重启后保持关闭；未设置群由 InitForAllGroups 默认开启
func TestGroupPrefsPersistRoundTrip(t *testing.T) {
	resetPrefs()
	tmp := filepath.Join(t.TempDir(), "group_state.json")
	groupStatePathForTest = tmp
	defer func() { groupStatePathForTest = "" }()

	// 管理员 /modoff 群 A，/modon 群 B；群 C 未操作
	SetModeration(-1002001, false)
	SetModeration(-1002002, true)
	FlushGroupState()
	if _, err := os.Stat(tmp); err != nil {
		t.Fatalf("状态文件应已写入: %v", err)
	}

	// 模拟重启：重置内存态（不重置磁盘）
	prefsMu.Lock()
	prefs = map[int64]bool{}
	prefsDirty = false
	prefsMu.Unlock()

	// 重启后 InitForAllGroups：A 保持关闭、B 保持开启、C 默认开启
	InitForAllGroups([]GroupEntry{
		{ID: -1002001, Name: "A"}, {ID: -1002002, Name: "B"}, {ID: -1002003, Name: "C"},
	})
	if IsModerationEnabled(-1002001) {
		t.Error("A 群 /modoff 应在重启后保持关闭")
	}
	if !IsModerationEnabled(-1002002) {
		t.Error("B 群 /modon 应在重启后保持开启")
	}
	if !IsModerationEnabled(-1002003) {
		t.Error("C 群未操作应默认开启")
	}
}

func TestInitForAllGroupsPrunesUnmanagedStates(t *testing.T) {
	resetPrefs()
	tmp := filepath.Join(t.TempDir(), "group_state.json")
	groupStatePathForTest = tmp
	defer func() { groupStatePathForTest = "" }()

	if err := os.WriteFile(tmp, []byte(`{"version":7,"groups":{"-1002001":false,"-1002999":true}}`), 0600); err != nil {
		t.Fatal(err)
	}

	InitForAllGroups([]GroupEntry{{ID: -1002001, Name: "保留群"}})
	snapshot := GroupStateSnapshot()
	if len(snapshot) != 1 || snapshot[-1002001] != false {
		t.Fatalf("托管群状态快照不正确: %#v", snapshot)
	}
	if _, ok := snapshot[-1002999]; ok {
		t.Fatal("不再托管的群状态不应继续留在内存")
	}

	persistedRaw, err := os.ReadFile(tmp)
	if err != nil {
		t.Fatal(err)
	}
	var persisted groupStateFile
	if err := json.Unmarshal(persistedRaw, &persisted); err != nil {
		t.Fatal(err)
	}
	if len(persisted.Groups) != 1 || persisted.Groups["-1002999"] {
		t.Fatalf("不再托管的群状态未从磁盘清理: %#v", persisted)
	}
	if persisted.Version != 8 {
		t.Fatalf("清理孤立状态应推进资源版本: got=%d want=8", persisted.Version)
	}
}
