package controlapi

// R113 B2：ChangeSet / AgentPlan 保留策略测试。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestChangeSetRetentionPrunesOldTerminalPlans(t *testing.T) {
	now := time.Now()
	rfc := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339Nano) }
	plans := map[string]ChangeSet{
		"pending-live":    {ID: "pending-live", Status: "pending", ExpiresAt: rfc(time.Hour), UpdatedAt: rfc(0)},
		"pending-expired": {ID: "pending-expired", Status: "pending", ExpiresAt: rfc(-time.Minute), UpdatedAt: rfc(-time.Minute)},
		"applied-fresh":   {ID: "applied-fresh", Status: "applied", UpdatedAt: rfc(-time.Hour)},
		"applied-old":     {ID: "applied-old", Status: "applied", UpdatedAt: rfc(-40 * 24 * time.Hour)},
		"rejected-old":    {ID: "rejected-old", Status: "rejected", UpdatedAt: rfc(-90 * 24 * time.Hour)},
		"recovery-old":    {ID: "recovery-old", Status: "recovery_required", UpdatedAt: rfc(-90 * 24 * time.Hour)},
	}

	if removed := pruneChangeSets(plans, now); removed != 2 {
		t.Fatalf("应淘汰 2 条超过保留期的终态计划, got %d", removed)
	}
	for _, keep := range []string{"pending-live", "pending-expired", "applied-fresh", "recovery-old"} {
		if _, ok := plans[keep]; !ok {
			t.Fatalf("%s 不应被淘汰（待人工处置或仍在保留期）", keep)
		}
	}
	for _, gone := range []string{"applied-old", "rejected-old"} {
		if _, ok := plans[gone]; ok {
			t.Fatalf("%s 超过保留期应被淘汰", gone)
		}
	}
}

func TestChangeSetRetentionCapsTotalAndKeepsNonTerminal(t *testing.T) {
	now := time.Now()
	plans := map[string]ChangeSet{}
	for i := 0; i < planRetentionLimit+20; i++ {
		id := fmt.Sprintf("terminal-%03d", i)
		plans[id] = ChangeSet{ID: id, Status: "applied", UpdatedAt: now.Add(-time.Duration(i) * time.Minute).Format(time.RFC3339Nano)}
	}
	plans["keep-pending"] = ChangeSet{ID: "keep-pending", Status: "pending", ExpiresAt: now.Add(time.Hour).Format(time.RFC3339Nano)}

	if removed := pruneChangeSets(plans, now); removed != 21 {
		t.Fatalf("应淘汰 21 条最旧终态计划, got %d", removed)
	}
	if len(plans) != planRetentionLimit {
		t.Fatalf("淘汰后应恰好保留 %d 条, got %d", planRetentionLimit, len(plans))
	}
	if _, ok := plans["keep-pending"]; !ok {
		t.Fatal("未终结计划不得被数量上限淘汰")
	}
	// 保留最新的一批：i 越大时间越早，因此 terminal-000 最新、terminal-(limit+19) 最旧。
	if _, ok := plans["terminal-000"]; !ok {
		t.Fatal("最新的终态计划应保留")
	}
	if _, ok := plans[fmt.Sprintf("terminal-%03d", planRetentionLimit+19)]; ok {
		t.Fatal("最旧的终态计划应先被淘汰")
	}
}

func TestAgentPlanRetentionPrunesTerminalPlans(t *testing.T) {
	now := time.Now()
	plans := map[string]AgentPlan{
		"pending-live":  {ID: "pending-live", Status: "pending", CreatedAt: now.UnixMilli(), ExpiresAt: now.Add(time.Hour).UnixMilli()},
		"applied-fresh": {ID: "applied-fresh", Status: "applied", CreatedAt: now.Add(-time.Hour).UnixMilli()},
		"failed-old":    {ID: "failed-old", Status: "failed", CreatedAt: now.Add(-45 * 24 * time.Hour).UnixMilli()},
		"publishing":    {ID: "publishing", Status: "publishing", CreatedAt: now.Add(-45 * 24 * time.Hour).UnixMilli()},
		"expired-old":   {ID: "expired-old", Status: "pending", CreatedAt: now.Add(-60 * 24 * time.Hour).UnixMilli(), ExpiresAt: now.Add(-60 * 24 * time.Hour).UnixMilli()},
	}

	if removed := pruneAgentPlans(plans, now); removed != 2 {
		t.Fatalf("应淘汰 2 条超过保留期的终态计划, got %d", removed)
	}
	for _, keep := range []string{"pending-live", "applied-fresh", "publishing"} {
		if _, ok := plans[keep]; !ok {
			t.Fatalf("%s 不应被淘汰", keep)
		}
	}
	if _, ok := plans["failed-old"]; ok {
		t.Fatal("超期 failed 计划应被淘汰")
	}
}

// TestLoadPlansPersistsPrunedRetention：加载时淘汰不仅清理内存，也会把清理结果落盘。
func TestLoadPlansPersistsPrunedRetention(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "change-sets.json")
	now := time.Now()
	raw, err := json.Marshal(map[string]ChangeSet{
		"old":     {ID: "old", Status: "applied", UpdatedAt: now.Add(-40 * 24 * time.Hour).Format(time.RFC3339Nano)},
		"pending": {ID: "pending", Status: "pending", ExpiresAt: now.Add(time.Hour).Format(time.RFC3339Nano), UpdatedAt: now.Format(time.RFC3339Nano)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	s := &Server{plans: map[string]ChangeSet{}, plansPath: path}
	s.loadPlans()

	if _, ok := s.plans["old"]; ok {
		t.Fatal("加载时应淘汰超期终态 ChangeSet")
	}
	if _, ok := s.plans["pending"]; !ok {
		t.Fatal("pending ChangeSet 应保留")
	}
	persisted, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var onDisk map[string]ChangeSet
	if err := json.Unmarshal(persisted, &onDisk); err != nil {
		t.Fatal(err)
	}
	if _, ok := onDisk["old"]; ok {
		t.Fatal("淘汰结果应落盘")
	}
}
