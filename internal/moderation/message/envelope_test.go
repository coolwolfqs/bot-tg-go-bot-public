package message

import (
	"strings"
	"testing"
)

func TestTextEnvelopeKeepsViewsDistinct(t *testing.T) {
	raw := "免.税🔥  集团"
	envelope := NewTextEnvelope(raw, func(s string) string { return "normalized:" + s })

	if envelope.CombinedRaw != raw {
		t.Fatalf("CombinedRaw = %q, want exact input %q", envelope.CombinedRaw, raw)
	}
	if envelope.Detection != "normalized:"+raw {
		t.Fatalf("Detection = %q", envelope.Detection)
	}
	if envelope.Dedupe != "免.税集团" {
		t.Fatalf("Dedupe = %q, want emoji and whitespace removed only", envelope.Dedupe)
	}
}

func TestTextEnvelopeWithoutNormalizerPreservesDetectionInput(t *testing.T) {
	envelope := NewTextEnvelope("原文", nil)
	if envelope.Original != "原文" || envelope.CombinedContext != "原文" || envelope.CombinedRaw != "原文" || envelope.Detection != "原文" || envelope.Dedupe != "原文" || envelope.CanonicalDedupe != "原文" {
		t.Fatalf("unexpected views: %#v", envelope)
	}
}

func TestTextEnvelopeKeepsOriginalSeparateFromReplyContext(t *testing.T) {
	envelope := NewTextEnvelopeWithContext("你有空吗？", "你有空吗？\n被回复：看主页加我😊", func(s string) string { return s })
	if envelope.Original != "你有空吗？" {
		t.Fatalf("original payload changed: %q", envelope.Original)
	}
	if envelope.CombinedContext == envelope.Original || !strings.Contains(envelope.CombinedContext, "看主页加我") {
		t.Fatalf("reply context missing: %#v", envelope)
	}
	if envelope.CanonicalDedupe != "你有空吗？被回复：看主页加我" {
		t.Fatalf("canonical dedupe=%q", envelope.CanonicalDedupe)
	}
}

func TestDedupeKeyDoesNotNormalizePunctuationOrSpelling(t *testing.T) {
	if got := DedupeKey("a.b 免·税"); got != "a.b免·税" {
		t.Fatalf("DedupeKey changed non-emoji content: %q", got)
	}
}

func TestCandidateViewFindsVisualConfusablesWithoutChangingPolicyViews(t *testing.T) {
	raw := "https://gооgle.example/免税" // Cyrillic о
	envelope := NewTextEnvelope(raw, func(s string) string { return s })
	if envelope.Original != raw || envelope.Detection != raw {
		t.Fatalf("candidate generation changed policy-bearing views: %#v", envelope)
	}
	if len(envelope.CandidateViews) != 1 {
		t.Fatalf("candidate views=%#v, want one", envelope.CandidateViews)
	}
	candidate := envelope.CandidateViews[0]
	if candidate.Kind != "visual-confusable-ascii" || candidate.Text != "https://google.example/免税" || candidate.ChangedRunes != 2 {
		t.Fatalf("unexpected candidate: %#v", candidate)
	}
}

func TestCandidateViewsLeaveOrdinaryChineseAndUnlistedScriptsAlone(t *testing.T) {
	for _, input := range []string{
		"你好，今天聊什么？",
		"Кириллица без конфузаблов",
		"ΑΒΓΔ Ελληνικά",
		"１２３４５６",
	} {
		if got := BuildCandidateViews(input); len(got) != 0 {
			t.Errorf("unexpected candidate for %q: %#v", input, got)
		}
	}
}

func TestCandidateViewSupportsMixedFullwidthAndASCIIToken(t *testing.T) {
	got := BuildCandidateViews("gｏｏgle")
	if len(got) != 1 || got[0].Text != "google" || got[0].ChangedRunes != 2 {
		t.Fatalf("unexpected fullwidth candidate: %#v", got)
	}
}

func TestCandidateViewsAreBounded(t *testing.T) {
	if got := BuildCandidateViews(strings.Repeat("а", 8193)); len(got) != 0 {
		t.Fatalf("oversized input should not produce candidate data: %#v", got)
	}
}
