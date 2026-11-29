package moderation

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/telemetry"
)

const calibrationAllowSampleRate = 0.10

func calibrationRandomAllowSelected(msg *tgbotapi.Message) bool {
	if msg == nil || msg.Chat == nil || msg.From == nil || msg.From.IsBot || msg.MessageID <= 0 || msg.EditDate != 0 {
		return false
	}
	var key [16]byte
	binary.BigEndian.PutUint64(key[:8], uint64(msg.Chat.ID))
	binary.BigEndian.PutUint64(key[8:], uint64(msg.MessageID))
	sum := sha256.Sum256(key[:])
	return binary.BigEndian.Uint64(sum[:8])%100 < uint64(calibrationAllowSampleRate*100)
}

func recordCalibrationAllow(msg *tgbotapi.Message, text, outcome string) {
	text = strings.TrimSpace(text)
	if text == "" || !calibrationRandomAllowSelected(msg) {
		return
	}
	telemetry.RecordEvent(telemetry.Event{
		EventID: fmt.Sprintf("allow-random-%d-%d", msg.Chat.ID, msg.MessageID),
		Type:    "message_allow", ChatID: msg.Chat.ID, UserID: msg.From.ID, MessageID: msg.MessageID,
		Action: "allow", Outcome: outcome, StrategyFingerprint: StrategyFingerprint(),
		Payload: map[string]any{
			"sampleKind": "random_allow", "sampleProbability": calibrationAllowSampleRate,
			"textExcerpt": truncate(text, 240), "isForward": isForwarded(msg), "hasPhoto": len(msg.Photo) > 0,
		},
	})
}
