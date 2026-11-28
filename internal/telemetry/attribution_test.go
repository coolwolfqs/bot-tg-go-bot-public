package telemetry

import (
	"path/filepath"
	"testing"
)

func TestDecisionAttributionLookupAndRestartFallback(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)

	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := ConfigureStore(path); err != nil {
		t.Fatalf("ConfigureStore: %v", err)
	}

	RecordEvent(Event{
		Type:          "decision",
		ChatID:        -10010,
		UserID:        88001,
		Action:        "restrict",
		Outcome:       "queued",
		Detail:        "profile.account-signature;score=85;disposition=restrict;账号签名",
		CorrelationID: "corr-r151-1",
		Payload: map[string]any{
			"ruleId":       "profile.account-signature",
			"label":        "账号签名",
			"score":        85,
			"evidenceRefs": []string{"profile.account-signature", "context.new-account"},
		},
	})

	// 1. Exact chat match from hot memory cache
	attr := LookupDecisionAttribution(88001, -10010)
	if attr == nil {
		t.Fatal("expected attribution for exact chat")
	}
	if attr.RuleID != "profile.account-signature" || attr.Label != "账号签名" || attr.CorrelationID != "corr-r151-1" {
		t.Fatalf("unexpected attribution: %+v", attr)
	}
	if attr.DecisionEventID == "" || attr.ToPayload()["decisionEventId"] != attr.DecisionEventID {
		t.Fatal("recorded decision ID must be included in the attribution payload")
	}
	if attr.Score == nil || *attr.Score != 85 {
		t.Fatalf("expected score=85, got %v", attr.Score)
	}
	if len(attr.EvidenceRefs) != 2 || attr.EvidenceRefs[1] != "context.new-account" {
		t.Fatalf("unexpected evidenceRefs: %+v", attr.EvidenceRefs)
	}

	// 2. Cross-group fallback: user appeals in another managed group (-10020)
	cross := LookupDecisionAttribution(88001, -10020)
	if cross == nil || cross.RuleID != "profile.account-signature" || cross.SourceChatID != -10010 {
		t.Fatalf("expected cross-group fallback to sourceChat -10010, got %+v", cross)
	}

	// 3. Cold-cache fallback after restart: wipe in-memory map, keep durable events.jsonl
	resetAttributionForTest()
	reloaded := LookupDecisionAttribution(88001, -10010)
	if reloaded == nil || reloaded.DecisionEventID != attr.DecisionEventID || reloaded.RuleID != "profile.account-signature" || reloaded.Score == nil || *reloaded.Score != 85 {
		t.Fatalf("expected restart fallback from events.jsonl, got %+v", reloaded)
	}
}

func TestParseDecisionAttributionLegacyDetail(t *testing.T) {
	attr := ParseDecisionAttribution(Event{
		Type:   "decision",
		ChatID: -10099,
		UserID: 77001,
		Action: "ban",
		Detail: "content.probe;score=92;disposition=ban;特殊词试探",
	})
	if attr == nil || attr.RuleID != "content.probe" || attr.Label != "特殊词试探" || attr.Score == nil || *attr.Score != 92 {
		t.Fatalf("unexpected legacy parse: %+v", attr)
	}
	if len(attr.EvidenceRefs) != 1 || attr.EvidenceRefs[0] != "content.probe" {
		t.Fatalf("expected fallback evidenceRefs=[content.probe], got %+v", attr.EvidenceRefs)
	}

	// Non-punitive warn decision should not be treated as ban/restrict attribution
	if got := ParseDecisionAttribution(Event{Type: "decision", Action: "warn", Detail: "content.probe;score=50;disposition=warn"}); got != nil {
		t.Fatalf("expected nil for warn decision, got %+v", got)
	}
}

func TestExecutedDecisionAttributionRequiresSuccessfulTargetReceipt(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := ConfigureStore(path); err != nil {
		t.Fatal(err)
	}
	RecordEvent(Event{Type: "decision", EventID: "source", ChatID: -10, UserID: 7, Action: "restrict", Payload: map[string]any{"ruleId": "keyword.ac"}})
	RecordEvent(Event{Type: "action", ChatID: -20, UserID: 7, Action: "ban", Outcome: "failure", DecisionEventID: "source"})
	if attr := LookupExecutedDecisionAttribution(7, -20, "unban", 0); attr != nil {
		t.Fatalf("failed action matched: %+v", attr)
	}
	RecordEvent(Event{Type: "action", EventID: "executed", ChatID: -20, UserID: 7, Action: "ban", Outcome: "success", DecisionEventID: "source"})
	RecordEvent(Event{Type: "decision", EventID: "later-queued", ChatID: -20, UserID: 7, Action: "ban", Payload: map[string]any{"ruleId": "other"}})
	ResetForTest()
	if err := ConfigureStore(path); err != nil {
		t.Fatal(err)
	}
	attr := LookupExecutedDecisionAttribution(7, -20, "unban", 0)
	if attr == nil || attr.DecisionEventID != "source" || attr.ExecutionEventID != "executed" || attr.SourceChatID != -10 {
		t.Fatalf("expected confirmed cross-group decision after restart, got %+v", attr)
	}
	RecordEvent(Event{Type: "action", ChatID: -10, UserID: 7, Action: "restrict_until", Outcome: "success", DecisionEventID: "source", ActionUntil: 456})
	if attr := LookupExecutedDecisionAttribution(7, -10, "unmute", 789); attr != nil {
		t.Fatalf("different restriction expiry matched: %+v", attr)
	}
	if attr := LookupExecutedDecisionAttribution(7, -10, "unmute", 456); attr == nil {
		t.Fatal("matching restriction expiry should link to source")
	}

	RecordEvent(Event{Type: "appeal", ChatID: -20, UserID: 7, Action: "unban", Outcome: "granted"})
	if attr := LookupExecutedDecisionAttribution(7, -20, "unban", 0); attr != nil {
		t.Fatalf("already lifted action matched: %+v", attr)
	}
}
