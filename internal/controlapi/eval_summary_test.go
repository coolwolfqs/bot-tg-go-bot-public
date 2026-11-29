package controlapi

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBuildEvalSummaryAggregatesMetrics(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	now := time.Now().UTC()
	ts := now.Format(time.RFC3339Nano)
	lines := "" +
		`{"at":"` + ts + `","type":"message_allow","chatId":-1001000000001,"userId":10,"action":"allow","outcome":"local_clean"}` + "\n" +
		`{"at":"` + ts + `","type":"decision","chatId":-1001000000001,"userId":20,"action":"restrict","strategyFingerprint":"fp123","payload":{"ruleId":"profile.account-signature"}}` + "\n" +
		`{"at":"` + ts + `","type":"burst_shield","chatId":-1001000000001,"action":"activate","outcome":"active"}` + "\n" +
		`{"at":"` + ts + `","type":"model_observation","chatId":-1001000000001,"userId":21,"durationMs":800,"outcome":"completed","payload":{"hasPhoto":true,"uncaptionedPhoto":true,"visionTriggered":true}}` + "\n" +
		`{"at":"` + ts + `","type":"appeal","chatId":-1001000000001,"userId":20,"detail":"single_group_captcha_timeout"}` + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := buildEvalSummary(path, 24, -1001000000001, now)
	if err != nil {
		t.Fatalf("buildEvalSummary error: %v", err)
	}
	if got.Allows != 1 || got.DecisionsByAction["restrict"] != 1 || got.BurstShieldActivations != 1 {
		t.Fatalf("unexpected counts: %+v", got)
	}
	if got.Vision.VisionTriggered != 1 || got.Vision.VisionAvgMs != 800 {
		t.Fatalf("unexpected vision summary: %+v", got.Vision)
	}
	if got.Appeals.Total != 1 || got.Appeals.CaptchaTimeout != 1 || len(got.Appeals.TopRules) != 1 || got.Appeals.TopRules[0].RuleID != "profile.account-signature" {
		t.Fatalf("unexpected appeals summary: %+v", got.Appeals)
	}
}
