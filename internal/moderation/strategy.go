package moderation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/risk"
)

// These contract revisions cover code-owned behavior that cannot be derived
// from the configurable keyword catalogue. Bump the relevant value when the
// normalization, prompt, or temporal-rule contract changes materially.
const (
	normalizationContractRevision = 2
	fastPromptContractRevision    = 2
	deepReviewContractRevision    = 1
	temporalContractRevision      = 2
)

var strategyBuildRevision string

var strategyFingerprintCache struct {
	sync.Mutex
	buildRevision   string
	keywordRevision uint64
	fingerprint     string
}

// SetStrategyBuildRevision connects source provenance from the composition
// root to moderation telemetry. It is metadata only and never affects a rule.
func SetStrategyBuildRevision(revision string) {
	revision = strings.TrimSpace(revision)
	strategyFingerprintCache.Lock()
	defer strategyFingerprintCache.Unlock()
	if strategyBuildRevision == revision {
		return
	}
	strategyBuildRevision = revision
	strategyFingerprintCache.fingerprint = ""
}

type strategyManifest struct {
	BuildRevision string              `json:"buildRevision"`
	Policy        risk.Policy         `json:"policy"`
	Rules         []ScoringRule       `json:"rules"`
	Keywords      []common.KeywordHit `json:"keywords"`
	Normalization int                 `json:"normalizationRevision"`
	FastPrompt    int                 `json:"fastPromptRevision"`
	DeepReview    int                 `json:"deepReviewRevision"`
	Temporal      int                 `json:"temporalRevision"`
}

// StrategyFingerprint is a stable, privacy-safe identity for the moderation
// strategy in force: build provenance, policy thresholds, rule catalogue,
// prompt/normalizer contract and currently active keyword catalogue. It never
// includes message content, user/chat identifiers, or model credentials.
func StrategyFingerprint() string {
	keywordRevision := common.KeywordCatalogRevision()
	strategyFingerprintCache.Lock()
	defer strategyFingerprintCache.Unlock()
	buildRevision := strategyBuildRevision
	if strategyFingerprintCache.fingerprint != "" &&
		strategyFingerprintCache.buildRevision == buildRevision &&
		strategyFingerprintCache.keywordRevision == keywordRevision {
		return strategyFingerprintCache.fingerprint
	}

	keywords := common.KeywordCatalogSnapshot()
	manifest := strategyManifest{
		BuildRevision: buildRevision,
		Policy:        risk.DefaultPolicy(),
		Rules:         ScoringRuleCatalog(),
		Keywords:      keywords,
		Normalization: normalizationContractRevision,
		FastPrompt:    fastPromptContractRevision,
		DeepReview:    deepReviewContractRevision,
		Temporal:      temporalContractRevision,
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(raw)
	fingerprint := hex.EncodeToString(digest[:])
	strategyFingerprintCache.buildRevision = buildRevision
	strategyFingerprintCache.keywordRevision = keywordRevision
	strategyFingerprintCache.fingerprint = fingerprint
	return fingerprint
}
