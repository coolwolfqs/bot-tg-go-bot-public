package punish

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

func resetAutomaticBansForTest() {
	automaticBanMu.Lock()
	automaticBanPath = ""
	automaticBanLoaded = false
	automaticBans = map[string]automaticBanEntry{}
	automaticBanMu.Unlock()
}

func TestAutomaticBanLedgerTracksAndReleasesFanout(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "automatic_bans.json")
	t.Setenv("AUTOMATIC_BAN_STATE_PATH", statePath)
	t.Setenv("ACTION_OUTBOX_PATH", filepath.Join(dir, "action_outbox.jsonl"))
	previous := common.GetConfig()
	t.Cleanup(func() {
		common.SetConfig(previous)
		resetAutomaticBansForTest()
	})
	common.SetConfig(&common.Config{ManagedGroups: []common.GroupEntry{
		{ID: -10071011, Name: "源群"},
		{ID: -10071012, Name: "目标群"},
	}})

	resetAutomaticBansForTest()
	const userID = int64(71006)
	RecordAutomaticBan(-10071011, userID, -10071099, "测试封禁")
	RecordAutomaticBan(-10071012, userID, -10071099, "测试封禁")
	// R132：台账改为去抖落盘（2s 合并 + 退出 flush），断言前显式落盘。
	FlushAutomaticBans()

	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]automaticBanEntry
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("automatic ban ledger must be valid JSON: %v", err)
	}
	if len(saved) != 2 {
		t.Fatalf("ledger entries = %d, want 2", len(saved))
	}

	if got := SyncUnban(nil, userID, -10071011); got != 1 {
		t.Fatalf("cross-group unban actions = %d, want 1", got)
	}
	// SyncUnban durably enqueues work handled asynchronously. Wait for the fake
	// Telegram request to reach its terminal result before TempDir cleanup, so
	// the process-lifetime worker cannot append to a removed test outbox.
	deadline := time.Now().Add(3 * time.Second)
	for {
		metrics := tgapi.ActionQueueMetricsSnapshot()
		if metrics.Pending == 0 && metrics.InFlight == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("asynchronous unban action did not finish before cleanup: %+v", metrics)
		}
		time.Sleep(10 * time.Millisecond)
	}
	automaticBanMu.Lock()
	remaining := len(automaticBans)
	automaticBanMu.Unlock()
	if remaining != 0 {
		t.Fatalf("successful appeal cleanup left %d stale ledger entries", remaining)
	}
}
