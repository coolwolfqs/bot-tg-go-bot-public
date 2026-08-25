package common

import (
	"path/filepath"
	"testing"
)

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

func TestGetBotSettingsReturnsDeeplyDetachedSnapshot(t *testing.T) {
	next := DefaultBotSettings()
	next.Groups["-1001"] = GroupPolicy{
		Template: "standard",
		Overrides: map[string]any{
			"moderation": map[string]any{"ai": true},
		},
	}
	settingsState.Lock()
	previous := cloneBotSettings(settingsState.v)
	replaceBotSettingsLocked(next)
	settingsState.Unlock()
	t.Cleanup(func() {
		settingsState.Lock()
		replaceBotSettingsLocked(previous)
		settingsState.Unlock()
	})

	snapshot := GetBotSettings()
	snapshot.Templates["standard"] = PolicySettings{Moderation: ModerationSettings{AI: false}}
	binding := snapshot.Groups["-1001"]
	binding.Overrides["moderation"].(map[string]any)["ai"] = false
	snapshot.Groups["-1001"] = binding

	current := GetBotSettings()
	if !current.Templates["standard"].Moderation.AI {
		t.Fatal("mutating a caller snapshot changed the published template")
	}
	got := current.Groups["-1001"].Overrides["moderation"].(map[string]any)["ai"]
	if got != true {
		t.Fatalf("mutating a nested override changed published state: %#v", got)
	}
}

func TestPublishBotSettingsPersistsNormalizedPolicyCollections(t *testing.T) {
	settingsState.Lock()
	previous := cloneBotSettings(settingsState.v)
	replaceBotSettingsLocked(DefaultBotSettings())
	settingsState.Unlock()
	t.Cleanup(func() {
		settingsState.Lock()
		replaceBotSettingsLocked(previous)
		settingsState.Unlock()
	})
	t.Setenv("BOT_SETTINGS_PATH", filepath.Join(t.TempDir(), "settings.json"))

	next := DefaultBotSettings()
	next.Templates = nil
	next.Groups = nil
	published, err := PublishBotSettings(1, next, "normalization test")
	if err != nil {
		t.Fatal(err)
	}
	if len(published.Templates) == 0 || published.Groups == nil {
		t.Fatalf("published settings lost optional collections: %#v", published)
	}
	if current := GetBotSettings(); len(current.Templates) == 0 || current.Groups == nil {
		t.Fatalf("active settings lost normalized collections: %#v", current)
	}
}

func TestGetEffectivePolicyUsesPublishedPrecomputedBinding(t *testing.T) {
	settingsState.Lock()
	previous := cloneBotSettings(settingsState.v)
	replaceBotSettingsLocked(DefaultBotSettings())
	settingsState.Unlock()
	t.Cleanup(func() {
		settingsState.Lock()
		replaceBotSettingsLocked(previous)
		settingsState.Unlock()
	})
	t.Setenv("BOT_SETTINGS_PATH", filepath.Join(t.TempDir(), "settings.json"))

	next := GetBotSettings()
	next.Groups["-1001"] = GroupPolicy{Template: "standard", Overrides: map[string]any{
		"punishment": map[string]any{"vote_limit": 2},
	}}
	if _, err := PublishBotSettings(1, next, "precompute policy"); err != nil {
		t.Fatal(err)
	}
	if policy := GetEffectivePolicy(-1001); policy.Punishment.VoteLimit != 2 {
		t.Fatalf("effective policy cache was not rebuilt: %#v", policy)
	}
}
