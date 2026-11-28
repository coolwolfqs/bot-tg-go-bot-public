package moderation

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRecordAndFlushWordPatternHits(t *testing.T) {
	resetWordHitsForTest()
	t.Cleanup(resetWordHitsForTest)

	path := filepath.Join(t.TempDir(), "word_hits.json")
	t.Setenv("WORD_HITS_PATH", path)

	recordWordPatternHits([]string{"开元棋牌", "极品甜妹"})
	recordWordPatternHits([]string{"开元棋牌"})
	flushWordHits()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read word_hits.json: %v", err)
	}
	var f wordHitsFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("unmarshal word_hits.json: %v", err)
	}
	if f.Patterns["开元棋牌"].Hits != 2 || f.Patterns["极品甜妹"].Hits != 1 {
		t.Fatalf("unexpected hit counts: %+v", f.Patterns)
	}
}
