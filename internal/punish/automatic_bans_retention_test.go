package punish

// R132：自动封禁台账的保留期裁剪 + 去抖/批量落盘。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func newLedgerTestDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("AUTOMATIC_BAN_STATE_PATH", filepath.Join(dir, "automatic_bans.json"))
	ResetAutomaticBansForTest()
	t.Cleanup(ResetAutomaticBansForTest)
	return dir
}

func TestAutomaticBanLedgerPrunesExpiredEntriesOnLoad(t *testing.T) {
	dir := newLedgerTestDir(t)
	statePath := filepath.Join(dir, "automatic_bans.json")
	t.Setenv("AUTOMATIC_BAN_RETENTION_DAYS", "30")

	now := time.Now()
	old := automaticBanEntry{ChatID: -10072001, UserID: 72001, SourceChatID: -10072999, CreatedAt: now.Add(-45 * 24 * time.Hour).UnixNano()}
	fresh := automaticBanEntry{ChatID: -10072002, UserID: 72002, SourceChatID: -10072999, CreatedAt: now.Add(-1 * 24 * time.Hour).UnixNano()}
	raw, err := json.Marshal(map[string]automaticBanEntry{
		automaticBanKey(old.ChatID, old.UserID):     old,
		automaticBanKey(fresh.ChatID, fresh.UserID): fresh,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	records := AutomaticBanRecords(72002, 0) // 触发加载
	if len(records) != 1 || records[0].UserID != 72002 {
		t.Fatalf("加载后应只保留未过期条目，实际 %+v", records)
	}
	if got := AutomaticBanRecords(72001, 0); len(got) != 0 {
		t.Fatalf("过期条目应被裁剪，实际 %+v", got)
	}

	// 裁剪结果应尽快落盘
	FlushAutomaticBans()
	saved, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var persisted map[string]automaticBanEntry
	if err := json.Unmarshal(saved, &persisted); err != nil {
		t.Fatal(err)
	}
	if _, ok := persisted[automaticBanKey(old.ChatID, old.UserID)]; ok {
		t.Fatal("过期条目不应继续留在磁盘台账中")
	}
}

func TestAutomaticBanRetentionCanBeDisabled(t *testing.T) {
	dir := newLedgerTestDir(t)
	t.Setenv("AUTOMATIC_BAN_RETENTION_DAYS", "0")
	statePath := filepath.Join(dir, "automatic_bans.json")
	old := automaticBanEntry{ChatID: -10073001, UserID: 73001, CreatedAt: time.Now().Add(-400 * 24 * time.Hour).UnixNano()}
	raw, _ := json.Marshal(map[string]automaticBanEntry{automaticBanKey(old.ChatID, old.UserID): old})
	if err := os.WriteFile(statePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := AutomaticBanRecords(73001, 0); len(got) != 1 {
		t.Fatalf("保留期=0 时应关闭裁剪，实际 %+v", got)
	}
}

func TestAutomaticBanBatchRecordsOnceAndFlushesOnce(t *testing.T) {
	newLedgerTestDir(t)
	t.Setenv("AUTOMATIC_BAN_RETENTION_DAYS", "30")

	before := AutomaticBanPersistRuns()
	RecordAutomaticBansBatch([]int64{-10074001, -10074002, -10074003}, 74001, -10074999, "批量")
	if got := AutomaticBanPersistRuns(); got != before {
		t.Fatalf("批量登记不应同步落盘，实际落盘次数 %d", got-before)
	}
	if n := len(AutomaticBanRecords(74001, 0)); n != 3 {
		t.Fatalf("批量登记应写入 3 个群，实际 %d", n)
	}
	FlushAutomaticBans()
	if got := AutomaticBanPersistRuns(); got != before+1 {
		t.Fatalf("一次 flush 应只落盘 1 次，实际 %d", got-before)
	}
}

func TestAutomaticBanRecordsAreCoalescedByDebounce(t *testing.T) {
	newLedgerTestDir(t)
	t.Setenv("AUTOMATIC_BAN_RETENTION_DAYS", "30")

	before := AutomaticBanPersistRuns()
	for i := 0; i < 10; i++ {
		RecordAutomaticBan(int64(-10075000-i), 75001, -10075999, "逐条")
	}
	if got := AutomaticBanPersistRuns(); got != before {
		t.Fatalf("去抖窗口内不应落盘，实际多出 %d 次", got-before)
	}
	FlushAutomaticBans()
	if got := AutomaticBanPersistRuns(); got != before+1 {
		t.Fatalf("10 次登记应合并为 1 次落盘，实际 %d", got-before)
	}
}
