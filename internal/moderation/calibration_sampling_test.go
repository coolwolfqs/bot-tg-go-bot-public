package moderation

import (
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestCalibrationRandomAllowSelection(t *testing.T) {
	selected := 0
	for id := 1; id <= 10000; id++ {
		msg := &tgbotapi.Message{MessageID: id, Chat: &tgbotapi.Chat{ID: -10010}, From: &tgbotapi.User{ID: 10}}
		if !calibrationRandomAllowSelected(msg) {
			continue
		}
		selected++
		if !calibrationRandomAllowSelected(msg) {
			t.Fatal("message selection changed on retry")
		}
		msg.EditDate = 1
		if calibrationRandomAllowSelected(msg) {
			t.Fatal("edit must not reenter the random sample")
		}
	}
	if selected < 850 || selected > 1150 {
		t.Fatalf("expected about 10%% inclusion, got %d/10000", selected)
	}
}
