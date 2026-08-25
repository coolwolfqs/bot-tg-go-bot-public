package common

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestConfigSnapshotIsolation(t *testing.T) {
	previous := GetConfig()
	t.Cleanup(func() { SetConfig(previous) })

	input := &Config{
		ManagedGroups:    []GroupEntry{{ID: -1001, Name: "原始群"}},
		AIFallbackModels: []string{"fallback-a"},
	}
	SetConfig(input)
	input.ManagedGroups[0].Name = "调用方修改"
	input.AIFallbackModels[0] = "调用方模型"

	snapshot := GetConfig()
	if snapshot.ManagedGroups[0].Name != "原始群" || snapshot.AIFallbackModels[0] != "fallback-a" {
		t.Fatalf("SetConfig 未隔离调用方切片: %#v", snapshot)
	}
	snapshot.ManagedGroups[0].Name = "快照修改"
	snapshot.AIFallbackModels[0] = "快照模型"

	current := GetConfig()
	if current.ManagedGroups[0].Name != "原始群" || current.AIFallbackModels[0] != "fallback-a" {
		t.Fatalf("GetConfig 未返回隔离快照: %#v", current)
	}
}

func TestOwnerIDRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"managed_groups":[],"owner_id":123456789}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadJSONConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OwnerID != 123456789 {
		t.Fatalf("LoadJSONConfig 丢失 owner_id: %d", cfg.OwnerID)
	}
	SetConfig(cfg)
	if err := SaveConfig(path); err != nil {
		t.Fatal(err)
	}
	reloaded, err := LoadJSONConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.OwnerID != 123456789 {
		t.Fatalf("SaveConfig 丢失 owner_id: %d", reloaded.OwnerID)
	}
}

func TestSaveConfigAtomicUnderConcurrentUpdates(t *testing.T) {
	previous := GetConfig()
	previousPath := GetConfigPath()
	t.Cleanup(func() {
		SetConfig(previous)
		SetConfigPath(previousPath)
	})

	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "config.json")
	SetConfig(&Config{ManagedGroups: []GroupEntry{{ID: -1000, Name: "基础群"}}})
	SetConfigPath(path)

	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		worker := worker
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				id := int64(-200000 - worker*100 - i)
				AddGroup(id, "并发群")
				if i%2 == 0 {
					RemoveGroup(id)
				}
				if err := SaveConfig(path); err != nil {
					t.Errorf("并发保存失败: %v", err)
				}
			}
		}()
	}
	wg.Wait()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取最终配置失败: %v", err)
	}
	var saved jsonConfig
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("并发保存后 JSON 损坏: %v\n%s", err, raw)
	}
	if len(saved.Groups) == 0 || saved.Groups[0].ID != -1000 {
		t.Fatalf("最终配置缺少基础群: %#v", saved.Groups)
	}
	current := GetConfig()
	if len(saved.Groups) != len(current.ManagedGroups) {
		t.Fatalf("最终配置不是最后一次快照: 磁盘=%d 内存=%d", len(saved.Groups), len(current.ManagedGroups))
	}
}

func TestSaveConfigRejectsEmptyPath(t *testing.T) {
	if err := SaveConfig(""); err == nil {
		t.Fatal("空配置路径应返回错误")
	}
}

func TestPublishManagedGroupsUsesIndependentVersion(t *testing.T) {
	previous := GetConfig()
	previousPath := GetConfigPath()
	t.Cleanup(func() {
		SetConfig(previous)
		SetConfigPath(previousPath)
	})
	path := filepath.Join(t.TempDir(), "config.json")
	SetConfigPath(path)
	SetConfig(&Config{Version: 4, ManagedGroups: []GroupEntry{{ID: -1001, Name: "基础群"}}, OwnerID: 9})

	next, err := PublishManagedGroups(4, []GroupEntry{{ID: -1001, Name: "基础群"}, {ID: -1002, Name: "新增群"}}, 10, "新增托管群")
	if err != nil {
		t.Fatal(err)
	}
	if next.Version != 5 || next.OwnerID != 10 || !IsManagedGroup(-1002) {
		t.Fatalf("unexpected published config: %+v", next)
	}
	if _, err := PublishManagedGroups(4, next.ManagedGroups, next.OwnerID, "过期发布"); err == nil {
		t.Fatal("stale config version should be rejected")
	}
	reloaded, err := LoadJSONConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Version != 5 || reloaded.OwnerID != 10 || len(reloaded.ManagedGroups) != 2 {
		t.Fatalf("persisted config mismatch: %+v", reloaded)
	}
}

func TestPublishManagedGroupsNotifiesSubscribersAfterSnapshotIsVisible(t *testing.T) {
	previous := GetConfig()
	previousPath := GetConfigPath()
	t.Cleanup(func() {
		SetConfig(previous)
		SetConfigPath(previousPath)
	})

	path := filepath.Join(t.TempDir(), "config.json")
	SetConfigPath(path)
	SetConfig(&Config{Version: 7, ManagedGroups: []GroupEntry{{ID: -1001, Name: "基础群"}}})

	var received []*Config
	unsubscribe := SubscribeManagedGroupChanges(func(snapshot *Config) {
		// A subscriber must be able to read the newly published snapshot without
		// deadlocking on config locks, and must not receive the internal pointer.
		current := GetConfig()
		if current == nil || current.Version != snapshot.Version {
			t.Fatalf("订阅回调未看到已发布快照: current=%+v event=%+v", current, snapshot)
		}
		received = append(received, snapshot)
	})
	t.Cleanup(unsubscribe)

	published, err := PublishManagedGroups(7, []GroupEntry{{ID: -1001, Name: "基础群"}, {ID: -1002, Name: "新增群"}}, 0, "subscriber test")
	if err != nil {
		t.Fatal(err)
	}
	if len(received) != 1 || received[0].Version != published.Version {
		t.Fatalf("unexpected managed-group notifications: %+v", received)
	}
	received[0].ManagedGroups[0].Name = "订阅者修改"
	if current := GetConfig(); current.ManagedGroups[0].Name != "基础群" {
		t.Fatalf("订阅者获得了内部配置引用: %+v", current)
	}

	if _, err := PublishManagedGroups(7, published.ManagedGroups, 0, "stale notification test"); err == nil {
		t.Fatal("stale publish should fail")
	}
	if len(received) != 1 {
		t.Fatalf("failed publish must not notify subscribers: %+v", received)
	}
}

func TestValidateManagedGroupsRejectsDuplicateOrEmptyEntries(t *testing.T) {
	if err := ValidateManagedGroups([]GroupEntry{{ID: -1001, Name: "群"}, {ID: -1001, Name: "重复"}}); err == nil {
		t.Fatal("duplicate group IDs should be rejected")
	}
	if err := ValidateManagedGroups([]GroupEntry{{ID: -1001, Name: " "}}); err == nil {
		t.Fatal("empty group names should be rejected")
	}
}
