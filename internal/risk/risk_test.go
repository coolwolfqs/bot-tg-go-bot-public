package risk

import "testing"

func TestDefaultPolicyMatchesKeywordBands(t *testing.T) {
	p := DefaultPolicy()
	if err := p.Validate(); err != nil {
		t.Fatalf("default policy invalid: %v", err)
	}
	for _, tc := range []struct {
		name  string
		score int
		want  Disposition
	}{
		{"below warning", 39, Allow},
		{"warning", 40, Warn},
		{"wordlist review", 50, Review},
		{"pi candidate review", 78, Review},
		{"wordlist restrict", 85, Restrict},
	} {
		if got := p.DispositionFor(tc.score); got != tc.want {
			t.Errorf("%s: score %d = %s, want %s", tc.name, tc.score, got, tc.want)
		}
	}
}

func TestAssessCombinesIndependentSignalsAndDeduplicatesRules(t *testing.T) {
	p := DefaultPolicy()
	assessment := p.Assess(
		Signal{RuleID: "keyword.ac", Points: 50, Category: "ad"},
		Signal{RuleID: "profile.contact", Points: 35, Category: "ad"},
		Signal{RuleID: "keyword.ac", Points: 40, Category: "ad"},
	)
	if assessment.Score != 85 || assessment.Disposition != Restrict {
		t.Fatalf("assessment=%+v, want 85/restrict", assessment)
	}
	if len(assessment.Signals) != 2 || assessment.Signals[0].RuleID != "keyword.ac" {
		t.Fatalf("signals=%+v, want sorted deduplicated signals", assessment.Signals)
	}
}

func TestAssessCapsScoreAndDropsMalformedSignals(t *testing.T) {
	p := DefaultPolicy()
	assessment := p.Assess(
		Signal{RuleID: "", Points: 100},
		Signal{RuleID: "negative", Points: -1},
		Signal{RuleID: "one", Points: 1000},
		Signal{RuleID: "two", Points: 90},
	)
	if assessment.Score != p.MaxScore || assessment.Disposition != Restrict {
		t.Fatalf("assessment=%+v, want capped restrict", assessment)
	}
	if len(assessment.Signals) != 2 || assessment.Signals[0].Points != p.MaxScore {
		t.Fatalf("signals=%+v, want capped valid signals", assessment.Signals)
	}
}

func TestInvalidPolicyReturnsNonPunitiveOutcome(t *testing.T) {
	p := Policy{Version: 1, WarnAt: 50, ReviewAt: 40, RestrictAt: 85, MaxScore: 100}
	if err := p.Validate(); err == nil {
		t.Fatal("invalid policy unexpectedly validated")
	}
	assessment := p.Assess(Signal{RuleID: "unsafe", Points: 100})
	if assessment.Disposition != Allow || assessment.Score != 0 {
		t.Fatalf("invalid policy assessment=%+v, want fail-closed allow", assessment)
	}
}
