package moderation

import (
	"testing"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/risk"
)

// TestPhase2DegradationNeverAutoBansWeakSignals locks down the Phase 2
// degradation guardrail: when AI is unavailable/timed out/inconsistent,
// aiFallback must stay at low-confidence review and never escalate weak
// signals to automatic ban (risk.Restrict).
func TestPhase2DegradationNeverAutoBansWeakSignals(t *testing.T) {
	cases := []struct {
		name      string
		kwHint    *common.AnalysisResult
		text      string
		isForward bool
	}{
		{"plain_newcomer", nil, "大家好，刚进群请多关照", false},
		{"medium_kw_hint", &common.AnalysisResult{Category: "ad", Confidence: 0.60}, "周末有空一起喝杯咖啡吗", false},
		{"forwarded_no_kw", nil, "转发一条社区公告", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := aiFallback(tc.kwHint, tc.text, tc.isForward)
			if res == nil {
				t.Fatalf("aiFallback returned nil")
			}
			if res.Origin != "ai_unavailable" {
				t.Fatalf("expected Origin=ai_unavailable, got %q", res.Origin)
			}
			if res.Confidence > 0.60 {
				t.Fatalf("degraded fallback confidence too high: %.2f", res.Confidence)
			}
			assessment := risk.DefaultPolicy().Assess(risk.Signal{
				RuleID: "ai.fallback",
				Points: risk.DefaultPolicy().ReviewAt,
			})
			if assessment.Disposition == risk.Restrict {
				t.Fatalf("weak ai.fallback signal must never escalate to Restrict (score=%d)", assessment.Score)
			}
		})
	}
}

// TestPhase2HighRiskRuleCounterexamples verifies that high-risk rules
// (probe+newcomer, cross-group risk, account/bio) do not poison global text
// cache and do not auto-ban weak standalone signals.
func TestPhase2HighRiskRuleCounterexamples(t *testing.T) {
	weakSignals := []risk.Signal{
		{RuleID: "content.probe", Points: risk.DefaultPolicy().WarnAt},
		{RuleID: "behavior.cross-group-risk", Points: 20},
	}
	assessment := risk.DefaultPolicy().Assess(weakSignals...)
	if assessment.Disposition == risk.Restrict {
		t.Fatalf("probe + cross-group weak signals should not auto-restrict alone: score=%d", assessment.Score)
	}

	// Context-dependent rules must never write to global text verdict cache.
	req := scoredDecisionRequest{
		text:     "大家注意防骗，群里私聊加微信刷单兼职的都是骗子",
		category: "ad",
		evidence: moderationEvidence{RuleID: "profile.bio"},
	}
	if shouldCacheRestrictedText(req, risk.Assessment{Signals: []risk.Signal{{RuleID: "profile.bio", Points: 85}}}) {
		t.Fatalf("profile.bio decision must never populate global text cache")
	}
}
