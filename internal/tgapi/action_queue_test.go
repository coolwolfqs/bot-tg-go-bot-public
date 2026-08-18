package tgapi

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func resetActionQueueForTest(path string) {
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
