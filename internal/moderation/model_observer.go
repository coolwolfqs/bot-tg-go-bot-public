package moderation

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	modelcenter "tg-go-bot/internal/model"
	"tg-go-bot/internal/telemetry"
)

const (
	modelObserverRouteID = "moderation-observer"
	modelObserverTimeout = 6 * time.Second
	modelObserverRunes   = 2000
)

type observerAnswer struct {
	Category   string  `json:"category"`
	Confidence float64 `json:"confidence"`
}

type observerTask struct {
	text          string
	correlationID string
}

var (
	observerQueue  = make(chan observerTask, 1)
	observerSlots  = make(chan struct{}, 2)
	lowRiskQueue   = make(chan observerTask, 1)
	observerStart  sync.Once
	observerSample atomic.Uint64
)

func startModelObserver() {
	observerStart.Do(func() {
		go modelObserverLoop(observerQueue, "observer")
		go modelObserverLoop(lowRiskQueue, "observer_low_risk")
	})
}

func newModerationCorrelationID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err == nil {
		return hex.EncodeToString(raw[:])
	}
	return "moderation-" + time.Now().UTC().Format("20060102T150405.000000000")
}

// observerSampleSelected returns true for one in every hundred AI tasks.
func observerSampleSelected(sequence uint64) bool { return sequence%100 == 0 }

func enqueueModelObservation(text, correlationID string) bool {
	if correlationID == "" {
		return false
	}
	if !observerRouteEnabled() {
		return false
	}
	sequence := observerSample.Add(1)
	if !observerSampleSelected(sequence) {
		return false
	}
	if !tryAcquireObserverSlot(observerSlots) {
		recordObserverEvent(correlationID, "skipped", "capacity", 0, observerAnswer{})
		return false
	}
	text = truncateObserverText(text)
	select {
	case observerQueue <- observerTask{text: text, correlationID: correlationID}:
		return true
	default:
		<-observerSlots
		recordObserverEvent(correlationID, "skipped", "capacity", 0, observerAnswer{})
		return false
	}
}

// lowRiskSampleSelected deterministically samples 1% of locally-cleared
// messages. The key is process-independent but never transmitted or logged.
func lowRiskSampleSelected(chatID int64, messageID int) bool {
	var raw [16]byte
	binary.BigEndian.PutUint64(raw[:8], uint64(chatID))
	binary.BigEndian.PutUint64(raw[8:], uint64(messageID))
	digest := sha256.Sum256(raw[:])
	return binary.BigEndian.Uint64(digest[:8])%100 == 0
}

func enqueueLowRiskObservation(text string, chatID int64, messageID int) bool {
	startModelObserver()
	if strings.TrimSpace(text) == "" || messageID <= 0 || !lowRiskSampleSelected(chatID, messageID) || !observerRouteEnabled() {
		return false
	}
	correlationID := newModerationCorrelationID()
	if !tryAcquireObserverSlot(observerSlots) {
		recordObserverEventAs("observer_low_risk", correlationID, "skipped", "capacity", 0, observerAnswer{})
		return false
	}
	select {
	case lowRiskQueue <- observerTask{text: truncateObserverText(text), correlationID: correlationID}:
		return true
	default:
		<-observerSlots
		recordObserverEventAs("observer_low_risk", correlationID, "skipped", "capacity", 0, observerAnswer{})
		return false
	}
}

func lowRiskMessageContent(msg *tgbotapi.Message) string {
	if msg == nil {
		return ""
	}
	if strings.TrimSpace(msg.Text) != "" {
		return msg.Text
	}
	return msg.Caption
}

func observerRouteEnabled() bool {
	profile := modelcenter.Snapshot()
	var primary modelcenter.ModelRef
	for _, route := range profile.Routes {
		if route.ID == "moderation" && route.Enabled {
			primary = route.Primary
			break
		}
	}
	if primary.ChannelID == "" || primary.ModelID == "" {
		return false
	}
	for _, route := range profile.Routes {
		if route.ID == modelObserverRouteID {
			return observerRouteMatches(route.Enabled, route.Primary, route.Fallback, primary)
		}
	}
	return false
}

func observerRouteMatches(enabled bool, observerPrimary modelcenter.ModelRef, fallback []modelcenter.ModelRef, moderationPrimary modelcenter.ModelRef) bool {
	return enabled && moderationPrimary.ChannelID != "" && moderationPrimary.ModelID != "" && observerPrimary == moderationPrimary && len(fallback) == 0
}

func tryAcquireObserverSlot(slots chan struct{}) bool {
	select {
	case slots <- struct{}{}:
		return true
	default:
		return false
	}
}

func modelObserverLoop(queue <-chan observerTask, action string) {
	for task := range queue {
		observeModel(task, action)
		<-observerSlots
	}
}

func observeModel(task observerTask, action string) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), modelObserverTimeout)
	defer cancel()
	result, err := modelcenter.Complete(ctx, modelcenter.CompletionRequest{
		RouteID: modelObserverRouteID,
		Messages: []modelcenter.Message{
			{Role: "system", Content: `Classify the supplied message as normal, ad, or porn. Return only a JSON object with exactly two fields: category and confidence. confidence must be a number from 0 to 1. Do not include explanations.`},
			{Role: "user", Content: task.text},
		},
		MaxTokens: 64,
	})
	if err != nil {
		class := observerErrorClass(err)
		if ctx.Err() != nil {
			class = "timeout"
		}
		recordObserverEventAs(action, task.correlationID, "failed", class, time.Since(started).Milliseconds(), observerAnswer{})
		return
	}
	answer, err := parseObserverAnswer(result.Content)
	if err != nil {
		recordObserverEventAs(action, task.correlationID, "failed", "invalid_output", time.Since(started).Milliseconds(), observerAnswer{})
		return
	}
	recordObserverEventAs(action, task.correlationID, "completed", "", time.Since(started).Milliseconds(), answer)
}

func truncateObserverText(text string) string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) > modelObserverRunes {
		runes = runes[:modelObserverRunes]
	}
	return string(runes)
}

func parseObserverAnswer(content string) (observerAnswer, error) {
	var answer observerAnswer
	content = strings.TrimSpace(content)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(content), &fields); err != nil {
		return observerAnswer{}, err
	}
	if len(fields) != 2 || fields["category"] == nil || fields["confidence"] == nil {
		return observerAnswer{}, io.ErrUnexpectedEOF
	}
	decoder := json.NewDecoder(bytes.NewBufferString(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&answer); err != nil {
		return observerAnswer{}, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return observerAnswer{}, io.ErrUnexpectedEOF
	}
	if answer.Category != "normal" && answer.Category != "ad" && answer.Category != "porn" {
		return observerAnswer{}, io.ErrUnexpectedEOF
	}
	if answer.Confidence < 0 || answer.Confidence > 1 {
		return observerAnswer{}, io.ErrUnexpectedEOF
	}
	return answer, nil
}

func observerErrorClass(err error) string {
	if err == nil {
		return "unknown"
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "timeout"
	}
	if modelcenter.IsBusy(err) {
		return "busy"
	}
	return "unavailable"
}

func recordObserverEvent(correlationID, outcome, errorClass string, duration int64, answer observerAnswer) {
	recordObserverEventAs("observer", correlationID, outcome, errorClass, duration, answer)
}

func recordObserverEventAs(action, correlationID, outcome, errorClass string, duration int64, answer observerAnswer) {
	telemetry.RecordEvent(telemetry.Event{
		Type: "model_observation", Action: action, Outcome: outcome, Error: errorClass,
		Duration: duration, CorrelationID: correlationID, StrategyFingerprint: StrategyFingerprint(),
		ModelCategory: answer.Category, ModelConfidence: answer.Confidence,
	})
}
