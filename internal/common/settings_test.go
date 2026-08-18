package common

import "testing"

func TestDefaultBotSettingsValid(t *testing.T) {
	if err := ValidateBotSettings(DefaultBotSettings()); err != nil {
		t.Fatalf("默认设置必须有效: %v", err)
	}
}

func TestBotSettingsGuardrails(t *testing.T) {
	s := DefaultBotSettings()
	s.Moderation.BayesWarnScore = s.Moderation.BayesBanScore
	if err := ValidateBotSettings(s); err == nil {
		t.Fatal("警告阈值不低于封禁阈值时应拒绝发布")
	}
	s = DefaultBotSettings()
	s.AI.VoteConfidence = s.AI.AutoBanConfidence
	if err := ValidateBotSettings(s); err == nil {
		t.Fatal("AI 投票阈值不低于封禁阈值时应拒绝发布")
	}
}
