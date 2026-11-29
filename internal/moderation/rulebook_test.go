package moderation

import (
	"testing"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/risk"
)

func TestKeywordSignalUsesStableWordlistBands(t *testing.T) {
	policy := risk.DefaultPolicy()
	for _, tc := range []struct {
		name       string
		confidence float64
		wantScore  int
		want       risk.Disposition
	}{
		{"review floor", .50, 50, risk.Review},
		{"pi candidate", .78, 78, risk.Review},
		{"below restrict remains review", .849, 84, risk.Review},
		{"restrict floor", .85, 85, risk.Restrict},
	} {
		signal, ok := keywordSignal(&common.AnalysisResult{Category: "ad", Confidence: tc.confidence})
		if !ok {
			t.Fatalf("%s: keyword signal unexpectedly absent", tc.name)
		}
		assessment := policy.Assess(signal)
		if assessment.Score != tc.wantScore || assessment.Disposition != tc.want {
			t.Errorf("%s: assessment=%+v, want score=%d disposition=%s", tc.name, assessment, tc.wantScore, tc.want)
		}
	}
}

func TestPiCandidatesRemainReviewSignals(t *testing.T) {
	// These are the published Pi candidate confidence bands on 61 wordlist v15.
	// The test intentionally validates the scoring contract, not a local copy of
	// production wordlists: wordlists remain common's hot-updated data owner.
	for _, pattern := range []string{"日撸", "特＋液", "柯尚门", "女鬼特", "特芥", "寻个互不打扰的"} {
		signal, ok := keywordSignal(&common.AnalysisResult{Category: "ad", Confidence: .78, MatchedTerms: []string{pattern}})
		if !ok || risk.DefaultPolicy().Assess(signal).Disposition != risk.Review {
			t.Errorf("Pi candidate %q no longer maps to review: signal=%+v", pattern, signal)
		}
	}
	signal, ok := keywordSignal(&common.AnalysisResult{Category: "porn", Confidence: .50, MatchedTerms: []string{"已婚"}})
	if !ok || risk.DefaultPolicy().Assess(signal).Disposition != risk.Review {
		t.Errorf("Pi low-confidence candidate must remain review: signal=%+v", signal)
	}
}

func TestJointSignalUsesSharedDisposition(t *testing.T) {
	category, _, signal, ok := jointSignal(70, 50, false)
	if !ok || category != "ad" {
		t.Fatalf("joint high-risk signal missing: category=%q signal=%+v", category, signal)
	}
	if got := risk.DefaultPolicy().Assess(signal).Disposition; got != risk.Restrict {
		t.Fatalf("joint high-risk disposition=%s, want restrict", got)
	}
	_, _, signal, ok = jointSignal(60, 40, false)
	if !ok || risk.DefaultPolicy().Assess(signal).Disposition != risk.Review {
		t.Fatalf("joint review signal=%+v, want review", signal)
	}
}

func TestIndependentProfileAndContextSignalsCanReachRestrict(t *testing.T) {
	bio := moderationEvidence{RuleID: "profile.bio", Source: "账号简介规则"}
	newcomer := moderationEvidence{RuleID: "context.new-account", Source: "新账号上下文"}
	assessment := risk.DefaultPolicy().Assess(
		signalWithPoints(bio, "ad", 50),
		signalWithPoints(newcomer, "ad", 35),
	)
	if assessment.Score != 85 || assessment.Disposition != risk.Restrict {
		t.Fatalf("profile/context assessment=%+v, want 85/restrict", assessment)
	}
}

func TestProfileReviewBandCannotAccidentallyBecomeAutomaticRestriction(t *testing.T) {
	evidence := moderationEvidence{RuleID: "profile.bio", Source: "账号简介规则"}
	signal := reviewBandSignal(evidence, "ad", 89)
	assessment := risk.DefaultPolicy().Assess(signal)
	if signal.Points != 84 || assessment.Disposition != risk.Review {
		t.Fatalf("profile review signal=%+v assessment=%+v, want 84/review", signal, assessment)
	}
}
