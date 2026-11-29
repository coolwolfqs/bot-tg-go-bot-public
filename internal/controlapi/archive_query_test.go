package controlapi

import (
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBuildHistoryTrendDeduplicatesAcrossArchives(t *testing.T) {
	dir := t.TempDir()
	archDir := filepath.Join(dir, "archives")
	if err := os.MkdirAll(archDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	ts := now.Format(time.RFC3339Nano)
	line1 := `{"eventId":"evt-1","at":"` + ts + `","type":"decision","chatId":-1001,"action":"restrict"}` + "\n"
	line2 := `{"eventId":"evt-2","at":"` + ts + `","type":"burst_shield","chatId":-1001,"action":"activate"}` + "\n"

	// Write evt-1 into compressed archive
	gzFile, err := os.Create(filepath.Join(archDir, "events-2026-11-29.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(gzFile)
	_, _ = gz.Write([]byte(line1))
	_ = gz.Close()
	_ = gzFile.Close()

	// Write both evt-1 (duplicate) and evt-2 into active events.jsonl
	evPath := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(evPath, []byte(line1+line2), 0o600); err != nil {
		t.Fatal(err)
	}

	pts := buildHistoryTrend(evPath, 7, -1001, now)
	if len(pts) != 1 || pts[0].Restrict != 1 || pts[0].BurstShields != 1 {
		t.Fatalf("unexpected trend points (dedup failed?): %+v", pts)
	}
}
