package tgapi

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tg-go-bot/internal/telemetry"
)

func resetActionQueueForTest(path string) {
	SetBanGuard(nil)
	actionMu.Lock()
	actionTasks = map[string]*actionTask{}
	actionInflight = map[string]bool{}
	actionPath = ""
	actionLoaded = false
	actionBot = nil
	actionPending.Store(0)
	actionInFlight.Store(0)
	actionSuccess.Store(0)
	actionFailures.Store(0)
	actionLastError.Store(0)
	ensureActionStoreLocked()
	actionMu.Unlock()
}

func TestActionQueueSuppressesAutomaticBanWhenGuardRejects(t *testing.T) {
	path := filepath.Join(t.TempDir(), "action_outbox.jsonl")
	t.Setenv("ACTION_OUTBOX_PATH", path)
	resetActionQueueForTest(path)
	SetBanGuard(func(chatID, userID int64, source string) bool {
		return source == "admin_override"
	})

	EnqueueBan(nil, -100, 71003, "cross_group_sync")
	if got := len(actionTasks); got != 0 {
		t.Fatalf("guarded automatic ban must not enter durable queue, got %d", got)
	}
	if !banAllowed(-100, 71003, "admin_override") {
		t.Fatal("explicit admin override should remain allowed")
	}
	SetBanGuard(nil)
}

func TestActionQueueDeduplicatesAndReplays(t *testing.T) {
	path := filepath.Join(t.TempDir(), "action_outbox.jsonl")
	t.Setenv("ACTION_OUTBOX_PATH", path)
	resetActionQueueForTest(path)

	now := time.Now().Unix()
	enqueueAction(nil, &actionTask{ChatID: -100, UserID: 7, Type: ActionRestrict, Source: "first", CreatedAt: now, NextAt: now})
	enqueueAction(nil, &actionTask{ChatID: -100, UserID: 7, Type: ActionRestrict, Source: "second", CreatedAt: now, NextAt: now - 1})
	if got := len(actionTasks); got != 1 {
		t.Fatalf("same action must be one durable task, got %d", got)
	}
	if got := ActionQueueMetricsSnapshot().Pending; got != 1 {
		t.Fatalf("pending metric = %d, want 1", got)
	}

	actionMu.Lock()
	actionTasks = map[string]*actionTask{}
	actionInflight = map[string]bool{}
	actionLoaded = false
	actionPath = ""
	ensureActionStoreLocked()
	actionMu.Unlock()
	if _, ok := actionTasks[actionKey(ActionRestrict, -100, 7)]; !ok {
		t.Fatal("pending action was not replayed from outbox")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var event actionEvent
	if err := json.Unmarshal([]byte(strings.SplitN(strings.TrimSpace(string(raw)), "\n", 2)[0]), &event); err != nil {
		t.Fatalf("action outbox must contain JSONL events: %v", err)
	}
	if event.Op != "upsert" || event.Task == nil || event.Task.Type != ActionRestrict {
		t.Fatalf("unexpected action event: %+v", event)
	}
}

func TestActionTracePersistsThroughReplayAndLegacyJSONLLoads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "action_outbox.jsonl")
	t.Setenv("ACTION_OUTBOX_PATH", path)
	resetActionQueueForTest(path)
	trace := ActionTrace{DecisionEventID: "decision-42", CorrelationID: "corr-decision-42", PolicyVersion: 7, StrategyFingerprint: "sha256:ruleset-a"}
	now := time.Now().Unix()
	enqueueAction(nil, &actionTask{ChatID: -100, UserID: 42, Type: ActionRestrict, Source: "moderation-score", CreatedAt: now, NextAt: now, Trace: trace})

	resetActionQueueForTest(path)
	got := actionTasks[actionKey(ActionRestrict, -100, 42)]
	if got == nil || got.Trace != trace {
		t.Fatalf("replayed trace = %+v, want %+v", got, trace)
	}

	legacyPath := filepath.Join(t.TempDir(), "legacy.jsonl")
	legacy := `{"op":"upsert","task":{"chat_id":-100,"user_id":43,"type":"restrict","source":"legacy","created_at":1,"next_at":1,"attempts":0}}` + "\n"
	if err := os.WriteFile(legacyPath, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ACTION_OUTBOX_PATH", legacyPath)
	resetActionQueueForTest(legacyPath)
	got = actionTasks[actionKey(ActionRestrict, -100, 43)]
	if got == nil || got.Trace != (ActionTrace{}) {
		t.Fatalf("legacy task should load with empty trace, got %+v", got)
	}
}

func TestActionTraceFillsOnlyMissingDeduplicatedMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "action_outbox.jsonl")
	t.Setenv("ACTION_OUTBOX_PATH", path)
	resetActionQueueForTest(path)
	now := time.Now().Unix()
	first := ActionTrace{DecisionEventID: "decision-first", CorrelationID: "corr-first", PolicyVersion: 3}
	second := ActionTrace{DecisionEventID: "decision-second", CorrelationID: "corr-second", PolicyVersion: 9, StrategyFingerprint: "sha256:ruleset-b"}
	enqueueAction(nil, &actionTask{ChatID: -100, UserID: 44, Type: ActionBan, CreatedAt: now, NextAt: now, Trace: first})
	enqueueAction(nil, &actionTask{ChatID: -100, UserID: 44, Type: ActionBan, CreatedAt: now, NextAt: now, Trace: second})
	got := actionTasks[actionKey(ActionBan, -100, 44)].Trace
	want := ActionTrace{CorrelationID: "corr-first", PolicyVersion: 3, StrategyFingerprint: "sha256:ruleset-b"}
	if got != want {
		t.Fatalf("deduplicated trace = %+v, want first decision identity with missing fields filled: %+v", got, want)
	}
}

func TestAdmissionSuppressionEventIncludesActionTrace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "action_outbox.jsonl")
	t.Setenv("ACTION_OUTBOX_PATH", path)
	resetActionQueueForTest(path)
	SetBanGuard(func(int64, int64, string) bool { return false })
	trace := ActionTrace{CorrelationID: "corr-suppressed", PolicyVersion: 11, StrategyFingerprint: "sha256:guarded"}
	EnqueueBanWithTrace(nil, -100, 45, "moderation-score", trace)
	SetBanGuard(nil)

	events := telemetry.Snapshot().Recent
	if len(events) == 0 {
		t.Fatal("expected suppression telemetry event")
	}
	event := events[len(events)-1]
	if event.Type != "action" || event.Outcome != "suppressed" || event.CorrelationID != trace.CorrelationID || event.PolicyVersion != trace.PolicyVersion || event.StrategyFingerprint != trace.StrategyFingerprint {
		t.Fatalf("suppression event trace mismatch: %+v", event)
	}
}

func TestActionResultEventsIncludeTraceForAllOutcomes(t *testing.T) {
	trace := ActionTrace{DecisionEventID: "decision-result", CorrelationID: "corr-action-result", PolicyVersion: 12, StrategyFingerprint: "sha256:strategy-12"}
	for _, outcome := range []string{"success", "failure", "suppressed"} {
		t.Run(outcome, func(t *testing.T) {
			recordActionTraceEvent(ActionRestrict, -100, 46, outcome, "moderation-score", "", 9, trace, 0)
			events := telemetry.Snapshot().Recent
			if len(events) == 0 {
				t.Fatal("expected action telemetry event")
			}
			event := events[len(events)-1]
			if event.Type != "action" || event.Outcome != outcome || event.DecisionEventID != trace.DecisionEventID || event.CorrelationID != trace.CorrelationID || event.PolicyVersion != trace.PolicyVersion || event.StrategyFingerprint != trace.StrategyFingerprint {
				t.Fatalf("action event trace mismatch: %+v", event)
			}
		})
	}
}

func TestActionQueuePathSwitchDoesNotLeakTasks(t *testing.T) {
	oldPath := filepath.Join(t.TempDir(), "old-action-outbox.jsonl")
	newPath := filepath.Join(t.TempDir(), "new-action-outbox.jsonl")
	t.Setenv("ACTION_OUTBOX_PATH", oldPath)
	resetActionQueueForTest(oldPath)
	now := time.Now().Unix()
	enqueueAction(nil, &actionTask{ChatID: -100, UserID: 71004, Type: ActionRestrict, CreatedAt: now, NextAt: now})
	if got := len(actionTasks); got != 1 {
		t.Fatalf("old action store should contain one task, got %d", got)
	}

	// Switching stores must not execute an old task against a bot configured
	// for the new path or append its completion event to the new JSONL file.
	t.Setenv("ACTION_OUTBOX_PATH", newPath)
	actionMu.Lock()
	ensureActionStoreLocked()
	got := len(actionTasks)
	actionMu.Unlock()
	if got != 0 {
		t.Fatalf("old action tasks leaked into new store: %d", got)
	}
	if _, err := os.Stat(newPath); !os.IsNotExist(err) {
		t.Fatalf("new store should remain untouched, stat err=%v", err)
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("old store should remain recoverable: %v", err)
	}
}

func TestActionQueueAgedReleaseIsNotStarvedByEnforcement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "action_outbox.jsonl")
	t.Setenv("ACTION_OUTBOX_PATH", path)
	resetActionQueueForTest(path)
	now := time.Now().Unix()
	enqueueAction(nil, &actionTask{ChatID: -1001, UserID: 81001, Type: ActionBan, Source: "busy-enforcement", CreatedAt: now - 60, NextAt: now})
	enqueueAction(nil, &actionTask{ChatID: -1002, UserID: 81002, Type: ActionUnban, Source: "verified-appeal", CreatedAt: now - 10, NextAt: now})

	task, _, key := claimAction()
	if task == nil || task.Type != ActionUnban || task.ChatID != -1002 || key != actionKey(ActionUnban, -1002, 81002) {
		t.Fatalf("aged release was starved by enforcement: task=%+v key=%s", task, key)
	}
	actionMu.Lock()
	delete(actionInflight, key)
	actionMu.Unlock()
}

func TestActionQueueSerializesSameUserAndGroup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "action_outbox.jsonl")
	t.Setenv("ACTION_OUTBOX_PATH", path)
	resetActionQueueForTest(path)
	now := time.Now().Unix()
	restrictKey := actionKey(ActionRestrict, -1001, 81003)
	actionMu.Lock()
	actionTasks[restrictKey] = &actionTask{ChatID: -1001, UserID: 81003, Type: ActionRestrict, CreatedAt: now, NextAt: now}
	unbanKey := actionKey(ActionUnban, -1001, 81003)
	actionTasks[unbanKey] = &actionTask{ChatID: -1001, UserID: 81003, Type: ActionUnban, CreatedAt: now - 10, NextAt: now}
	actionInflight[restrictKey] = true
	actionMu.Unlock()

	task, _, _ := claimAction()
	if task != nil {
		t.Fatalf("same user/group actions must not overlap: %+v", task)
	}
}

func TestActionQueueTransientErrors(t *testing.T) {
	for _, err := range []error{
		errors.New("telegram restrictChatMember request failed"),
		errors.New("context deadline exceeded"),
		errors.New("unexpected EOF"),
		errors.New("telegram circuit open"),
	} {
		if !isTransientActionError(err) {
			t.Errorf("expected transient error: %v", err)
		}
	}
	if isTransientActionError(errors.New("not enough rights")) {
		t.Fatal("permission rejection must not retry forever")
	}
}

func TestActionPriorityProtectsModeration(t *testing.T) {
	if !actionBefore(&actionTask{Type: ActionRestrict, CreatedAt: 2}, &actionTask{Type: ActionBan, CreatedAt: 1}) {
		t.Fatal("restrict should outrank ban")
	}
	if !actionBefore(&actionTask{Type: ActionBan, CreatedAt: 2}, &actionTask{Type: ActionUnrestrict, CreatedAt: 1}) {
		t.Fatal("ban should outrank unrestrict")
	}
}

func TestActionQueueDropsOnlyStaleEnforcementAndReplaysDropEvents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "action_outbox.jsonl")
	t.Setenv("ACTION_OUTBOX_PATH", path)
	resetActionQueueForTest(path)
	now := time.Now().Unix()
	enqueueAction(nil, &actionTask{ChatID: -1001, UserID: 71005, Type: ActionRestrict, CreatedAt: now, NextAt: now})
	enqueueAction(nil, &actionTask{ChatID: -1001, UserID: 71005, Type: ActionBan, CreatedAt: now, NextAt: now})
	enqueueAction(nil, &actionTask{ChatID: -1001, UserID: 71005, Type: ActionUnrestrict, CreatedAt: now, NextAt: now})
	enqueueAction(nil, &actionTask{ChatID: -1002, UserID: 71005, Type: ActionBan, CreatedAt: now, NextAt: now})
	enqueueAction(nil, &actionTask{ChatID: -1002, UserID: 71005, Type: ActionRestrict, CreatedAt: now, NextAt: now})

	if got := DropEnforcementTasksForUserInChat(-1001, 71005); got != 2 {
		t.Fatalf("target-group cleanup removed %d tasks, want 2", got)
	}
	if _, ok := actionTasks[actionKey(ActionUnrestrict, -1001, 71005)]; !ok {
		t.Fatal("target-group cleanup must not remove a queued unrestrict")
	}
	if got := DropBanTasksForUser(71005); got != 1 {
		t.Fatalf("ban cleanup removed %d tasks, want 1", got)
	}
	if _, ok := actionTasks[actionKey(ActionRestrict, -1002, 71005)]; !ok {
		t.Fatal("DropBanTasksForUser must preserve restriction tasks")
	}

	actionMu.Lock()
	actionTasks = map[string]*actionTask{}
	actionInflight = map[string]bool{}
	actionLoaded = false
	actionPath = ""
	ensureActionStoreLocked()
	remaining := len(actionTasks)
	actionMu.Unlock()
	if remaining != 2 {
		t.Fatalf("drop events must replay exactly two remaining tasks, got %d", remaining)
	}
	if _, ok := actionTasks[actionKey(ActionRestrict, -1002, 71005)]; !ok {
		t.Fatal("remaining restriction task was not replayed")
	}
	if _, ok := actionTasks[actionKey(ActionUnrestrict, -1001, 71005)]; !ok {
		t.Fatal("queued unrestrict task was not replayed")
	}
}
