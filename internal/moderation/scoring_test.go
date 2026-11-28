package moderation

import (
	"testing"

	"tg-go-bot/internal/telemetry"
)

func TestScoringDecisionCreatesCorrelationAndIncludesPolicyVersion(t *testing.T) {
	submitScoredDecision(scoredDecisionRequest{
		signal: restrictSignal(moderationEvidence{RuleID: "high-confidence-test-evidence", Source: "test"}, "ad"),
	})

	snapshot := telemetry.Snapshot()
	correlationID := ""
	foundScoring, foundDecision := false, false
	for i := len(snapshot.Recent) - 1; i >= 0; i-- {
		event := snapshot.Recent[i]
		if event.Type != "scoring" && event.Type != "decision" {
			continue
		}
		if correlationID == "" {
			if event.Type != "decision" || event.Action != "restrict" || event.Outcome != "queued" {
				continue
			}
			correlationID = event.CorrelationID
			if correlationID == "" || event.PolicyVersion != 1 {
				t.Fatalf("queued decision missing correlation or policy version: %#v", event)
			}
			foundDecision = true
			continue
		}
		if event.CorrelationID != correlationID || event.PolicyVersion != 1 {
			continue
		}
		if event.Type == "scoring" && event.Action == "final" && event.Outcome == "restrict" {
			foundScoring = true
			break
		}
	}
	if correlationID == "" || !foundScoring || !foundDecision {
		t.Fatalf("expected scoring and queued decision with a generated correlation ID; id=%q scoring=%v decision=%v", correlationID, foundScoring, foundDecision)
	}
}
