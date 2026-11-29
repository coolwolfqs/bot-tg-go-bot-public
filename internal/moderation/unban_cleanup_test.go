package moderation

import (
	"path/filepath"
	"testing"
	"time"

	"tg-go-bot/internal/punish"
)

func TestReleaseUserAfterUnbanClearsOnlyUserEscalationState(t *testing.T) {
	const userID int64 = 90817263
	oldModelPath, oldProbePath := modelPathForTest, probeStatePathForTest
	dir := t.TempDir()
	t.Setenv("WARN_STATE_PATH", filepath.Join(dir, "warn_state.json"))
	modelPathForTest = filepath.Join(dir, "spam_model.json")
	probeStatePathForTest = filepath.Join(dir, "probe_state.json")
	defer func() {
		modelPathForTest, probeStatePathForTest = oldModelPath, oldProbePath
		ResetAdJudgedForTest()
		probeMu.Lock()
		delete(probeCounts, "90817263")
		delete(firstSeen, "90817263")
		probeMu.Unlock()
	}()

	ResetAdJudgedForTest()
	probeMu.Lock()
	probeCounts["90817263"] = probeEntry{Count: 4, LastTs: time.Now().Unix()}
	firstSeen["90817263"] = time.Now().Add(-45 * 24 * time.Hour).Unix()
	probeDirty = true
	probeMu.Unlock()
	markAdJudged(userID)
	punish.SeedWarnForTest(userID, 3)
	defer punish.SeedWarnForTest(userID, 0)

	ReleaseUserAfterUnban(userID)

	if wasAdJudged(userID) {
		t.Fatal("per-user weak context marker should be cleared")
	}
	probeMu.RLock()
	_, probeExists := probeCounts["90817263"]
	seen := firstSeen["90817263"]
	probeMu.RUnlock()
	if probeExists || seen == 0 {
		t.Fatalf("probe escalation should clear while firstSeen remains: probe=%v firstSeen=%d", probeExists, seen)
	}
	if punish.WarnCount(userID) != 0 {
		t.Fatal("warning escalation counter should be cleared")
	}
}
