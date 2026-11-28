package moderation

import (
	"encoding/hex"
	"testing"

	"tg-go-bot/internal/common"
)

func TestStrategyFingerprintIsStableAndTracksBuildRevision(t *testing.T) {
	original := strategyBuildRevision
	t.Cleanup(func() { SetStrategyBuildRevision(original) })

	SetStrategyBuildRevision("test-revision-a")
	a := StrategyFingerprint()
	if len(a) != 64 {
		t.Fatalf("fingerprint length=%d, want 64 hex chars", len(a))
	}
	if _, err := hex.DecodeString(a); err != nil {
		t.Fatalf("fingerprint is not hex: %v", err)
	}
	if got := StrategyFingerprint(); got != a {
		t.Fatalf("fingerprint changed without a strategy change: %s != %s", got, a)
	}
	SetStrategyBuildRevision("test-revision-b")
	if b := StrategyFingerprint(); b == a {
		t.Fatal("fingerprint did not change with source revision")
	}
}

func TestStrategyFingerprintTracksActiveKeywordCatalogue(t *testing.T) {
	original := common.KeywordCatalogSnapshot()
	t.Cleanup(func() { common.ReloadKeywordAC(original) })
	originalRevision := strategyBuildRevision
	t.Cleanup(func() { SetStrategyBuildRevision(originalRevision) })
	SetStrategyBuildRevision("keyword-catalog-test")
	baseline := StrategyFingerprint()
	updated := append(append([]common.KeywordHit(nil), original...), common.KeywordHit{Pattern: "fingerprint-test-only", Category: "ad", Confidence: .7})
	common.ReloadKeywordAC(updated)
	if got := StrategyFingerprint(); got == baseline {
		t.Fatal("fingerprint did not change after active keyword catalogue reload")
	}
}
