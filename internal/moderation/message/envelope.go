// Package message defines pure message text views shared by moderation stages.
// It deliberately has no policy or Telegram dependencies.
package message

import (
	"strings"
	"unicode"
)

// TextEnvelope keeps distinct text views so callers can choose the appropriate
// representation without silently changing moderation behavior.
//
// CombinedRaw is the text assembled for moderation, such as a message or caption
// after caller-selected reply or quote context has been appended. It
// is not necessarily the untouched Telegram payload. Detection is the existing
// normalized view used by classifiers. Dedupe is a conservative identity key
// for duplicate aggregation, where emoji and whitespace are ignored.
type TextEnvelope struct {
	Original        string
	CombinedContext string
	CombinedRaw     string // legacy alias for CombinedContext
	Detection       string
	Dedupe          string
	CanonicalDedupe string
	// CandidateViews are explicitly auxiliary interpretations for semantic
	// review. They must never be used as rule input or as a standalone action
	// trigger. Original and Detection remain the policy-bearing views.
	CandidateViews []CandidateView
}

// CandidateView records a conservative visual-confusable interpretation.
// ChangedRunes lets callers expose the small transformation to reviewers.
type CandidateView struct {
	Kind         string
	Text         string
	ChangedRunes int
}

// NewTextEnvelope constructs views while retaining the exact input in CombinedRaw.
// normalizeDetection must be the current production detection normalizer;
// this package intentionally does not define or evolve that policy.
func NewTextEnvelope(raw string, normalizeDetection func(string) string) TextEnvelope {
	return NewTextEnvelopeWithContext(raw, raw, normalizeDetection)
}

// NewTextEnvelopeWithContext preserves the untouched Telegram payload beside
// the optional reply/quote-augmented context consumed by classifiers.
func NewTextEnvelopeWithContext(original, combinedContext string, normalizeDetection func(string) string) TextEnvelope {
	detection := combinedContext
	if normalizeDetection != nil {
		detection = normalizeDetection(combinedContext)
	}
	return TextEnvelope{
		Original:        original,
		CombinedContext: combinedContext,
		CombinedRaw:     combinedContext,
		Detection:       detection,
		Dedupe:          DedupeKey(original),
		CanonicalDedupe: DedupeKey(detection),
		CandidateViews:  BuildCandidateViews(combinedContext),
	}
}

// BuildCandidateViews returns at most one auxiliary view when text contains
// known visual substitutes. It intentionally maps only fullwidth ASCII and a
// small, explicit set of Greek/Cyrillic letters that are visually close to
// ASCII. It does not use a broad compatibility normalizer, phonetic mapping,
// deletion, or language-dependent transliteration. Callers may show this to
// Qwen as a hypothesis, but must keep it out of deterministic policy.
func BuildCandidateViews(text string) []CandidateView {
	if len(text) > 8192 { // bound CPU and prompt amplification on hostile input
		return nil
	}
	// Requiring a mixed-script token avoids treating ordinary Greek/Cyrillic
	// prose, or fully fullwidth styling, as suspicious by itself.
	mixed := false
	var tokenMapped, tokenASCII bool
	flushToken := func() {
		if tokenMapped && tokenASCII {
			mixed = true
		}
		tokenMapped, tokenASCII = false, false
	}
	for _, r := range text {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flushToken()
			continue
		}
		if mapped, ok := visualConfusableRune(r); ok && mapped != r {
			tokenMapped = true
		}
		if r <= unicode.MaxASCII && ((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			tokenASCII = true
		}
	}
	flushToken()
	if !mixed {
		return nil
	}
	var b strings.Builder
	b.Grow(len(text))
	changed := 0
	for _, r := range text {
		mapped, ok := visualConfusableRune(r)
		if ok && mapped != r {
			changed++
			b.WriteRune(mapped)
		} else {
			b.WriteRune(r)
		}
	}
	if changed == 0 {
		return nil
	}
	return []CandidateView{{Kind: "visual-confusable-ascii", Text: b.String(), ChangedRunes: changed}}
}

func visualConfusableRune(r rune) (rune, bool) {
	// Fullwidth Latin letters and digits have stable one-to-one ASCII
	// counterparts. Punctuation is deliberately left intact.
	if r >= 0xFF10 && r <= 0xFF19 {
		return r - 0xFEE0, true
	}
	if r >= 0xFF21 && r <= 0xFF3A {
		return r - 0xFEE0, true
	}
	if r >= 0xFF41 && r <= 0xFF5A {
		return r - 0xFEE0, true
	}
	// Deliberately narrow visual lookalikes. Do not extend this by linguistic
	// similarity; additions need positive and ordinary-language negative cases.
	switch r {
	case 'а': // CYRILLIC SMALL A
		return 'a', true
	case 'е':
		return 'e', true
	case 'о':
		return 'o', true
	case 'р':
		return 'p', true
	case 'с':
		return 'c', true
	case 'х':
		return 'x', true
	case 'у':
		return 'y', true
	case 'і':
		return 'i', true
	case 'ј':
		return 'j', true
	case 'Α': // GREEK CAPITAL ALPHA
		return 'A', true
	case 'Β':
		return 'B', true
	case 'Ε':
		return 'E', true
	case 'Ι':
		return 'I', true
	case 'Κ':
		return 'K', true
	case 'Μ':
		return 'M', true
	case 'Ν':
		return 'N', true
	case 'Ο':
		return 'O', true
	case 'Ρ':
		return 'P', true
	case 'Τ':
		return 'T', true
	case 'Χ':
		return 'X', true
	case 'Ζ':
		return 'Z', true
	default:
		return r, false
	}
}

// DedupeKey mirrors the production duplicate-key boundary: remove Unicode
// whitespace and emoji only. It does not normalize spelling, punctuation, or
// other characters, so it is not suitable as classifier input.
func DedupeKey(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if isEmojiRune(r) || unicode.IsSpace(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// isEmojiRune is kept local to avoid importing moderation policy. Its ranges
// match the current production canonical dedupe key.
func isEmojiRune(r rune) bool {
	return (r >= 0x1F000 && r <= 0x1FAFF) ||
		(r >= 0x2600 && r <= 0x27BF) ||
		(r >= 0xFE00 && r <= 0xFE0F)
}
