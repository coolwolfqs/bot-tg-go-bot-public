package admission

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPendingSessionPersistsAndGuardsAutomaticBans(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "captcha_state.json")
	t.Setenv("ACTION_OUTBOX_PATH", filepath.Join(dir, "action_outbox.jsonl"))
	if err := Configure(path); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}

	const userID = int64(71001)
	const sourceGroup = int64(-10071001)
	const otherGroup = int64(-10071002)
	if BeginPending(userID, sourceGroup, time.Now().Add(3*time.Minute), 17, "跨群用户") {
		t.Fatal("a new user must enter the pending state")
	}
	TrackMember(userID, otherGroup)
	if !IsPending(userID) {
		t.Fatal("user should remain pending until a captcha succeeds")
	}
	if AllowAutomaticBan(sourceGroup, userID, "cross_group_sync") {
		t.Fatal("automatic cross-group ban must be blocked while pending")
	}
	if !AllowAutomaticBan(sourceGroup, userID, "admin_override") {
		t.Fatal("explicit admin override must remain available")
	}
	if err := PersistNow(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved stateFile
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("state file must be valid JSON: %v", err)
	}
	if saved.Version != stateVersion || len(saved.Users) != 1 {
		t.Fatalf("unexpected persisted state: %+v", saved)
	}
	stored := saved.Users[userKey(userID)]
	if len(stored.PendingGroups) != 1 || len(stored.MemberGroups) != 2 {
		t.Fatalf("pending/member groups were not persisted: %+v", stored)
	}
	pending := stored.PendingGroups[groupKey(sourceGroup)]
	if !pending.Challenge || pending.Answer != 17 || pending.UserName != "跨群用户" {
		t.Fatalf("challenge metadata was not persisted: %+v", pending)
	}

	// Simulate a process restart: the pending decision must survive and keep
	// automatic bans suppressed until a successful callback completes it.
	if err := Configure(path); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if !IsPending(userID) {
		t.Fatal("pending admission state was lost across reload")
	}
	if !ValidateChallenge(userID, sourceGroup, 17) || ValidateChallenge(userID, sourceGroup, 18) {
		t.Fatal("durable challenge answer validation is incorrect")
	}
	ResetForTest()
}

func TestPendingStateRemainsProtectedAfterChallengeDeadline(t *testing.T) {
	ResetForTest()
	const userID = int64(71002)
	if BeginPending(userID, -10071003, time.Now().Add(-time.Minute), 17, "超时用户") {
		t.Fatal("expired challenge should not be treated as already verified")
	}
	if !IsPending(userID) {
		t.Fatal("pending state remains enforced after challenge timeout")
	}
	ResetForTest()
}

func TestAppealReleaseIsScopedToGroupAndPersists(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "captcha_state.json")
	t.Setenv("ACTION_OUTBOX_PATH", filepath.Join(dir, "action_outbox.jsonl"))
	if err := Configure(path); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}

	const userID = int64(71003)
	const sourceGroup = int64(-10071004)
	const otherGroup = int64(-10071005)
	BeginPending(userID, sourceGroup, time.Now().Add(3*time.Minute), 0, "申诉用户")
	BeginPending(userID, otherGroup, time.Now().Add(3*time.Minute), 0, "申诉用户")
	if !IsPendingForGroup(userID, sourceGroup) || !IsPendingForGroup(userID, otherGroup) {
		t.Fatal("both groups should start under the admission gate")
	}
	if !ReleaseByAppeal(userID, sourceGroup) {
		t.Fatal("appeal should release the selected group")
	}
	if IsPendingForGroup(userID, sourceGroup) {
		t.Fatal("appealed group must no longer be pending")
	}
	if !IsPendingForGroup(userID, otherGroup) || !IsPending(userID) {
		t.Fatal("appeal must not release another pending group or the global gate")
	}
	if err := PersistNow(); err != nil {
		t.Fatal(err)
	}

	if err := Configure(path); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if IsPendingForGroup(userID, sourceGroup) || !IsPendingForGroup(userID, otherGroup) {
		t.Fatal("scoped appeal release must survive reload")
	}
	ResetForTest()
}
