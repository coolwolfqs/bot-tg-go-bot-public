package moderation

import (
	"testing"

	"tg-go-bot/internal/common"
)

func TestPreservedPhotoDoesNotTurnWeakProfileSignalIntoRestriction(t *testing.T) {
	for _, test := range []struct {
		bio   string
		floor int
	}{{"个人朋友圈", 20}, {"兼职", 15}} {
		score, _ := bioScore(test.bio)
		if score < test.floor {
			t.Fatalf("test premise: %q scored %d, want at least %d", test.bio, score, test.floor)
		}
		task := &aiTask{preserveMessageUntilResult: true, uScore: 55, bioScore: score}
		if deleteBeforeAIResult(task) || warnAfterAINormal(task) {
			t.Fatalf("weak profile signal %q should neither pre-delete nor warn after a normal photo result", test.bio)
		}
	}
}

func TestNormalModelResultDoesNotWarnPreservedPhotoForWeakAccountSignals(t *testing.T) {
	task := &aiTask{preserveMessageUntilResult: true, hasPhoto: true, uScore: 55, cScore: 35, persona: true}
	if warnAfterAINormal(task) {
		t.Fatal("normal photo result must not be overridden by weak account context")
	}
}

func TestUnavailableModelDoesNotPunishPreservedPhoto(t *testing.T) {
	task := &aiTask{preserveMessageUntilResult: true, hasPhoto: true}
	if !deferUnavailablePhoto(task, &common.AnalysisResult{Category: "ad", Confidence: .55, Origin: "ai_unavailable"}) {
		t.Fatal("unavailable model fallback must preserve an uncaptioned photo without inventing a content verdict")
	}
	if deferUnavailablePhoto(task, &common.AnalysisResult{Category: "ad", Confidence: .9, Origin: "ai_fallback"}) {
		t.Fatal("a real fallback model result should remain available for human review")
	}
}

func TestPreservedPhotoKeepsStrongModelResultActionable(t *testing.T) {
	task := &aiTask{hasPhoto: true, preserveMessageUntilResult: true}
	if deleteBeforeAIResult(task) || !task.hasPhoto {
		t.Fatal("photo review must send the actual photo while retaining the original message")
	}
	if warnAfterAINormal(task) {
		t.Fatal("clean-looking photo context should not be treated as suspicious by itself")
	}
	// Text and forwarded-image tasks retain the established pre-delete path.
	if !deleteBeforeAIResult(&aiTask{}) || !deleteBeforeAIResult(&aiTask{hasPhoto: true}) {
		t.Fatal("preserve behavior must be opt-in to uncaptioned non-forwarded photo tasks")
	}
}
