package controlapi

import (
	"testing"

	"tg-go-bot/internal/risk"
)

func TestRulesExposeScoreExecutionContract(t *testing.T) {
	policy := risk.DefaultPolicy()
	if err := policy.Validate(); err != nil {
		t.Fatalf("scoring policy invalid: %v", err)
	}
	var keyword, joint, ai *RuleStage
	rules := Rules()
	for i := range rules {
		rule := &rules[i]
		switch rule.ID {
		case "keyword-ac":
			keyword = rule
		case "joint-score":
			joint = rule
		case "ai-final":
			ai = rule
		}
	}
	for name, rule := range map[string]*RuleStage{"keyword": keyword, "joint": joint, "ai": ai} {
		if rule == nil || rule.ScoreBand == "" || rule.Execution != "shared score executor" {
			t.Fatalf("%s rule does not expose shared scoring contract: %+v", name, rule)
		}
	}
}
