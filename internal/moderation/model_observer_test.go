package moderation

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	modelcenter "tg-go-bot/internal/model"
	"tg-go-bot/internal/telemetry"
)

func TestObserverRequiresSamePrimaryAndNoFallback(t *testing.T) {
	primary := modelcenter.ModelRef{ChannelID: "gateway", ModelID: "qwen"}
	for _, tc := range []struct {
		name     string
		enabled  bool
		observer modelcenter.ModelRef
		fallback []modelcenter.ModelRef
		want     bool
	}{
		{name: "matching", enabled: true, observer: primary, want: true},
		{name: "disabled", enabled: false, observer: primary},
		{name: "different-model", enabled: true, observer: modelcenter.ModelRef{ChannelID: "gateway", ModelID: "other"}},
		{name: "different-channel", enabled: true, observer: modelcenter.ModelRef{ChannelID: "other", ModelID: "qwen"}},
		{name: "has-fallback", enabled: true, observer: primary, fallback: []modelcenter.ModelRef{{ChannelID: "gateway", ModelID: "other"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := observerRouteMatches(tc.enabled, tc.observer, tc.fallback, primary); got != tc.want {
				t.Fatalf("observerRouteMatches()=%v want %v", got, tc.want)
			}
		})
	}
}

func TestObserverSamplingOnePercent(t *testing.T) {
	selected := 0
	for i := uint64(1); i <= 10000; i++ {
		if observerSampleSelected(i) {
			selected++
		}
	}
	if selected != 100 {
		t.Fatalf("selected %d/10000, want 100", selected)
	}
}

func TestLowRiskSamplingIsStableAndApproximatelyOnePercent(t *testing.T) {
	selected := 0
	for messageID := 1; messageID <= 10000; messageID++ {
		if lowRiskSampleSelected(-100123, messageID) {
			selected++
		}
	}
	if selected < 50 || selected > 150 {
		t.Fatalf("low-risk sample count=%d/10000, want near 1%%", selected)
	}
	for messageID := 1; messageID <= 100; messageID++ {
		if lowRiskSampleSelected(123, messageID) != lowRiskSampleSelected(123, messageID) {
			t.Fatalf("sample selection is not deterministic for message %d", messageID)
		}
	}
}

func TestLowRiskSamplingStableOnePercent(t *testing.T) {
	selected := 0
	for id := 1; id <= 10000; id++ {
		first := lowRiskSampleSelected(-100123, id)
		if first != lowRiskSampleSelected(-100123, id) {
			t.Fatalf("sampling changed for same key %d", id)
		}
		if first {
			selected++
		}
	}
	if selected < 70 || selected > 130 {
		t.Fatalf("selected %d/10000, want approximately 1%%", selected)
	}
	if lowRiskSampleSelected(-100123, 0) {
		t.Fatal("invalid message id must not be sampled")
	}
}

func TestLowRiskObserverUsesOnlyCurrentMessageContent(t *testing.T) {
	msg := &tgbotapi.Message{Text: "current text", Caption: "caption", ReplyToMessage: &tgbotapi.Message{Text: "quoted private context"}}
	if got := lowRiskMessageContent(msg); got != "current text" {
		t.Fatalf("text content = %q", got)
	}
	msg.Text = ""
	if got := lowRiskMessageContent(msg); got != "caption" {
		t.Fatalf("caption content = %q", got)
	}
	if got := lowRiskMessageContent(nil); got != "" {
		t.Fatalf("nil message content = %q", got)
	}
}

func TestObserverCapacityIsTwoAndReleases(t *testing.T) {
	slots := make(chan struct{}, 2)
	if !tryAcquireObserverSlot(slots) || !tryAcquireObserverSlot(slots) {
		t.Fatal("first two slots should be available")
	}
	if tryAcquireObserverSlot(slots) {
		t.Fatal("capacity must reject a third task")
	}
	<-slots
	if !tryAcquireObserverSlot(slots) {
		t.Fatal("released capacity should be reusable")
	}
}

func TestObserverQueuesShareGlobalCapacityAndSkipWithoutBlocking(t *testing.T) {
	slots := make(chan struct{}, 2)
	if !tryAcquireObserverSlot(slots) || !tryAcquireObserverSlot(slots) {
		t.Fatal("the two global observer slots should be available")
	}
	started := time.Now()
	if tryAcquireObserverSlot(slots) {
		t.Fatal("primary and low-risk observer queues must share the same capacity")
	}
	if time.Since(started) > 100*time.Millisecond {
		t.Fatal("capacity rejection must not block the caller")
	}
}

func TestParseObserverAnswerStrictJSON(t *testing.T) {
	got, err := parseObserverAnswer(`{"category":"ad","confidence":0.7}`)
	if err != nil || got.Category != "ad" || got.Confidence != .7 {
		t.Fatalf("valid answer = %#v, %v", got, err)
	}
	for _, input := range []string{
		`{"category":"ad","confidence":0.7,"reason":"leak"}`,
		`{"category":"other","confidence":0.7}`,
		`{"category":"normal","confidence":1.1}`,
		`{"category":"normal"}`,
		`{"category":"normal","confidence":0.2} {}`,
	} {
		if _, err := parseObserverAnswer(input); err == nil {
			t.Errorf("accepted invalid output %s", input)
		}
	}
}

func TestObserverEventIsRedactedAndDecisionIndependent(t *testing.T) {
	answer := observerAnswer{Category: "porn", Confidence: .91}
	recordObserverEvent("corr-observer-test", "completed", "ok", 1, answer)
	snapshot := telemetry.Snapshot()
	var raw []byte
	found := false
	for _, event := range snapshot.Recent {
		if event.CorrelationID == "corr-observer-test" {
			found = true
			if event.Type != "model_observation" || event.Action != "observer" || event.ModelCategory != answer.Category {
				t.Fatalf("unexpected observer event: %#v", event)
			}
			if event.ChatID != 0 || event.UserID != 0 || event.Detail != "" || event.Payload != nil {
				t.Fatalf("observer event contains identity or free-form data: %#v", event)
			}
			raw, _ = json.Marshal(event)
			break
		}
	}
	if !found {
		t.Fatal("observer event not found in telemetry snapshot")
	}
	data := raw
	serialized := string(data)
	for _, forbidden := range []string{"message text", "chatId", "userId", "username", "history", "reason", "punish", "decision"} {
		if strings.Contains(strings.ToLower(serialized), forbidden) {
			t.Fatalf("event leaked %q: %s", forbidden, serialized)
		}
	}
	if !strings.Contains(serialized, answer.Category) {
		t.Fatalf("observer category missing from observation event: %s", serialized)
	}
	// observerAnswer is only accepted by recordObserverEvent; the observation
	// path has no result-returning interface to applyResult or scoring.
}

func TestLowRiskObserverEventUsesFixedActionAndRedactedFields(t *testing.T) {
	recordObserverEventAs("observer_low_risk", "corr-low-risk-test", "completed", "", 1, observerAnswer{Category: "normal", Confidence: .9})
	for _, event := range telemetry.Snapshot().Recent {
		if event.CorrelationID != "corr-low-risk-test" {
			continue
		}
		if event.Type != "model_observation" || event.Action != "observer_low_risk" || event.ChatID != 0 || event.UserID != 0 || event.Detail != "" || event.Payload != nil {
			t.Fatalf("unexpected low-risk observation event: %#v", event)
		}
		return
	}
	t.Fatal("low-risk event not found")
}

func TestObserverTextLimitCountsRunes(t *testing.T) {
	got := truncateObserverText(strings.Repeat("你", modelObserverRunes+10))
	if n := len([]rune(got)); n != modelObserverRunes {
		t.Fatalf("got %d runes, want %d", n, modelObserverRunes)
	}
}
