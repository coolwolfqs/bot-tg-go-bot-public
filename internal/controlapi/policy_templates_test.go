package controlapi

import (
	"testing"
	"time"

	"tg-go-bot/internal/common"
)

func TestPolicySnapshotSaveAndList(t *testing.T) {
	dir := t.TempDir()
	meta := PolicySnapshotMeta{
		ID:        "snap-1001",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Reason:    "canary_apply:metro-strict",
		ChatID:    -1001,
		PresetID:  "metro-strict",
	}
	if err := savePolicySnapshot(dir, meta, common.BotSettings{Version: 5}); err != nil {
		t.Fatalf("savePolicySnapshot error: %v", err)
	}
	list := listPolicySnapshots(dir)
	if len(list) != 1 || list[0].ID != "snap-1001" || list[0].PresetID != "metro-strict" {
		t.Fatalf("unexpected snapshots: %+v", list)
	}
}
