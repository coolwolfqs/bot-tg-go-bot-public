package moderation

import (
	"strings"
	"testing"
	"time"
)

func newTemporalTrackerForTest() *temporalTracker {
	return &temporalTracker{entries: make(map[temporalKey]temporalEntry)}
}

func TestTemporalFunnelRequiresDistinctOrderedMessages(t *testing.T) {
	tracker := newTemporalTrackerForTest()
	start := time.Date(2026, 10, 12, 10, 0, 0, 0, time.UTC)
	if got := tracker.observe(-100, 7, temporalStageOffer, start); got != "" {
		t.Fatalf("first stage unexpectedly emitted a hint: %q", got)
	}
	if got := tracker.observe(-100, 7, temporalStageContact, start.Add(time.Second)); got != "" {
		t.Fatalf("too-fast progression unexpectedly emitted a hint: %q", got)
	}
	got := tracker.observe(-100, 7, temporalStageContact, start.Add(5*time.Second))
	if got != "商业邀约→联系引导" {
		t.Fatalf("two-stage progression = %q", got)
	}
	got = tracker.observe(-100, 7, temporalStageRedirect, start.Add(10*time.Second))
	if got != "商业邀约→联系引导→站外/群组跳转" {
		t.Fatalf("three-stage progression = %q", got)
	}
}

func TestTemporalFunnelDoesNotEscalateRepeatedOrOutOfOrderStages(t *testing.T) {
	tracker := newTemporalTrackerForTest()
	start := time.Date(2026, 10, 12, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 4; i++ {
		if got := tracker.observe(-100, 7, temporalStageOffer, start.Add(time.Duration(i)*time.Minute)); got != "" {
			t.Fatalf("repeated stage emitted a hint: %q", got)
		}
	}
	if got := tracker.observe(-100, 7, temporalStageRedirect, start.Add(5*time.Minute)); got != "" {
		t.Fatalf("missing contact stage emitted a hint: %q", got)
	}
	if got := tracker.observe(-100, 8, temporalStageContact, start.Add(6*time.Minute)); got != "" {
		t.Fatalf("different user inherited sequence: %q", got)
	}
	if got := tracker.observe(-101, 7, temporalStageContact, start.Add(6*time.Minute)); got != "" {
		t.Fatalf("different chat inherited sequence: %q", got)
	}
}

func TestTemporalFunnelExpiresAndBoundsEntries(t *testing.T) {
	tracker := newTemporalTrackerForTest()
	start := time.Date(2026, 10, 12, 10, 0, 0, 0, time.UTC)
	tracker.observe(-100, 7, temporalStageOffer, start)
	if got := tracker.observe(-100, 7, temporalStageContact, start.Add(temporalWindow+time.Second)); got != "" {
		t.Fatalf("expired sequence emitted a hint: %q", got)
	}
	for i := int64(0); i < temporalMaxEntries+1; i++ {
		tracker.observe(-200, i+1, temporalStageOffer, start.Add(2*temporalWindow))
	}
	if got := len(tracker.entries); got > temporalMaxEntries {
		t.Fatalf("tracker entries = %d, exceeds cap %d", got, temporalMaxEntries)
	}
}

func TestTemporalReviewHintIsEphemeralContextOnly(t *testing.T) {
	history := []string{"prior ordinary message"}
	withHint := temporalReviewHistory(history, "商业邀约→联系引导")
	if len(history) != 1 || len(withHint) != 2 {
		t.Fatalf("history mutation/size: original=%d augmented=%d", len(history), len(withHint))
	}
	if !strings.Contains(withHint[1], "不是违规证据") || !strings.Contains(withHint[1], "商业邀约→联系引导") {
		t.Fatalf("missing safety framing in Qwen context: %q", withHint[1])
	}
	if got := temporalReviewHistory(history, ""); len(got) != len(history) {
		t.Fatalf("empty hint changed history: %+v", got)
	}
	if got := classifyTemporalStage("今天天气很好"); got != temporalStageNone {
		t.Fatalf("ordinary message stage=%v", got)
	}
	if got := classifyTemporalStage("招聘兼职，日结"); got != temporalStageOffer {
		t.Fatalf("offer stage=%v", got)
	}
	if got := classifyTemporalStage("私聊联系我"); got != temporalStageContact {
		t.Fatalf("contact stage=%v", got)
	}
	if got := classifyTemporalStage("看主页链接"); got != temporalStageRedirect {
		t.Fatalf("redirect stage=%v", got)
	}
	if got := classifyTemporalStage("招聘兼职，私聊联系，之后看主页链接"); got != temporalStageOffer {
		t.Fatalf("mixed-stage message should begin at offer, got %v", got)
	}
	if got := classifyTemporalStage("私聊联系，之后看主页链接"); got != temporalStageContact {
		t.Fatalf("mixed contact/redirect message should begin at contact, got %v", got)
	}
}
