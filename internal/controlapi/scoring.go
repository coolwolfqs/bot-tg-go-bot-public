package controlapi

import (
	"sort"
	"sync"
)

// ScoringRule is the read-only control-plane projection of one automatic
// moderation rule.  It intentionally contains no matcher implementation or
// mutable threshold: the moderation domain owns those details and injects a
// snapshot through the composition root.
type ScoringRule struct {
	ID           string `json:"id"`
	DefaultScore int    `json:"defaultScore"`
	Description  string `json:"description"`
}

type ScoringProvider interface {
	ScoringRules() []ScoringRule
}

var scoringProviderState struct {
	sync.RWMutex
	provider ScoringProvider
}

// SetScoringProvider injects the moderation-owned rule catalogue without
// creating a controlapi -> moderation dependency.
func SetScoringProvider(provider ScoringProvider) {
	scoringProviderState.Lock()
	scoringProviderState.provider = provider
	scoringProviderState.Unlock()
}

func scoringRules() []ScoringRule {
	scoringProviderState.RLock()
	provider := scoringProviderState.provider
	scoringProviderState.RUnlock()
	if provider == nil {
		return nil
	}
	rules := append([]ScoringRule(nil), provider.ScoringRules()...)
	sort.Slice(rules, func(i, j int) bool { return rules[i].ID < rules[j].ID })
	return rules
}
