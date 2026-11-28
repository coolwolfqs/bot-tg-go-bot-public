package controlapi

import "testing"

type scoringProviderStub []ScoringRule

func (s scoringProviderStub) ScoringRules() []ScoringRule {
	return append([]ScoringRule(nil), s...)
}

func TestScoringProviderReturnsSortedDetachedSnapshot(t *testing.T) {
	SetScoringProvider(scoringProviderStub{
		{ID: "zeta", DefaultScore: 85},
		{ID: "alpha", DefaultScore: 50},
	})
	t.Cleanup(func() { SetScoringProvider(nil) })

	rules := scoringRules()
	if len(rules) != 2 || rules[0].ID != "alpha" || rules[1].ID != "zeta" {
		t.Fatalf("rules=%+v, want sorted provider snapshot", rules)
	}
	rules[0].ID = "mutated"
	if got := scoringRules()[0].ID; got != "alpha" {
		t.Fatalf("provider snapshot leaked caller mutation: %q", got)
	}
}
