// Package risk provides the pure, deterministic scoring contract used by
// automatic moderation.  It deliberately owns no Telegram client, storage,
// group policy, or mutable runtime state: rules emit signals here and the
// moderation executor decides how to carry out the resulting disposition.
package risk

import (
	"fmt"
	"sort"
	"strings"
)

// Disposition is the automatic outcome of a score assessment.  Restrict means
// the high-confidence automatic enforcement tier; the actual Telegram action
// is selected by the punishment domain and may include a local restriction and
// an optional cross-group ban according to group policy.
type Disposition string

const (
	Allow    Disposition = "allow"
	Warn     Disposition = "warn"
	Review   Disposition = "review"
	Restrict Disposition = "restrict"
)

// Policy is the versioned score-to-disposition mapping.  Scores are integer
// points on a 0-MaxScore scale.  The default deliberately aligns a keyword
// confidence of .50/.85 with the historical review/restrict boundaries, so
// existing hot wordlists preserve their meaning while gaining one shared
// execution path.
type Policy struct {
	Version    int `json:"version"`
	WarnAt     int `json:"warnAt"`
	ReviewAt   int `json:"reviewAt"`
	RestrictAt int `json:"restrictAt"`
	MaxScore   int `json:"maxScore"`
}

// DefaultPolicy is intentionally small and stable.  New automatic rules add
// or remove Signals; they do not add new Telegram side-effect branches.
func DefaultPolicy() Policy {
	return Policy{
		Version:    1,
		WarnAt:     40,
		ReviewAt:   50,
		RestrictAt: 85,
		MaxScore:   100,
	}
}

// Validate verifies that a policy can map every score to exactly one
// disposition.
func (p Policy) Validate() error {
	if p.Version < 1 {
		return fmt.Errorf("risk policy version must be positive")
	}
	if p.WarnAt < 1 {
		return fmt.Errorf("warn threshold must be at least 1")
	}
	if p.ReviewAt <= p.WarnAt {
		return fmt.Errorf("review threshold must exceed warn threshold")
	}
	if p.RestrictAt <= p.ReviewAt {
		return fmt.Errorf("restrict threshold must exceed review threshold")
	}
	if p.MaxScore < p.RestrictAt {
		return fmt.Errorf("maximum score must reach restrict threshold")
	}
	return nil
}

// Signal is one independently explainable rule result.  RuleID is a stable
// identifier rather than a display string.  Signals from the same RuleID are
// deduplicated by keeping only the strongest one, preventing a single rule
// from increasing its own score merely because it emitted duplicate evidence.
type Signal struct {
	RuleID   string `json:"ruleId"`
	Points   int    `json:"points"`
	Category string `json:"category,omitempty"`
	Source   string `json:"source,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// Assessment is a deterministic, serializable scoring result.  Signals are
// sorted by RuleID so audit output remains stable across map iteration order.
type Assessment struct {
	PolicyVersion int         `json:"policyVersion"`
	Score         int         `json:"score"`
	Disposition   Disposition `json:"disposition"`
	Signals       []Signal    `json:"signals,omitempty"`
}

// Assess combines independent signals under p.  Empty or malformed signals
// are ignored.  If p is invalid, it safely returns allow instead of inventing
// a punitive outcome; callers should validate policies at construction time.
func (p Policy) Assess(signals ...Signal) Assessment {
	assessment := Assessment{PolicyVersion: p.Version, Disposition: Allow}
	if p.Validate() != nil {
		return assessment
	}

	strongest := make(map[string]Signal, len(signals))
	for _, signal := range signals {
		signal.RuleID = strings.TrimSpace(signal.RuleID)
		if signal.RuleID == "" || signal.Points <= 0 {
			continue
		}
		if signal.Points > p.MaxScore {
			signal.Points = p.MaxScore
		}
		if previous, ok := strongest[signal.RuleID]; !ok || signal.Points > previous.Points {
			strongest[signal.RuleID] = signal
		}
	}

	assessment.Signals = make([]Signal, 0, len(strongest))
	for _, signal := range strongest {
		assessment.Signals = append(assessment.Signals, signal)
		assessment.Score += signal.Points
	}
	sort.Slice(assessment.Signals, func(i, j int) bool {
		return assessment.Signals[i].RuleID < assessment.Signals[j].RuleID
	})
	if assessment.Score > p.MaxScore {
		assessment.Score = p.MaxScore
	}
	assessment.Disposition = p.DispositionFor(assessment.Score)
	return assessment
}

// DispositionFor maps a score to its single automatic disposition.
func (p Policy) DispositionFor(score int) Disposition {
	if p.Validate() != nil || score < p.WarnAt {
		return Allow
	}
	if score < p.ReviewAt {
		return Warn
	}
	if score < p.RestrictAt {
		return Review
	}
	return Restrict
}
