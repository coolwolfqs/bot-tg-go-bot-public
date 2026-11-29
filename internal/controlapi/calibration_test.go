package controlapi

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCalibrationSamplesAndMECEReport(t *testing.T) {
	dir := t.TempDir()
	evPath := filepath.Join(dir, "events.jsonl")
	lblPath := filepath.Join(dir, "calibration-labels.jsonl")
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	events := "" +
		`{"eventId":"e1","at":"` + ts + `","type":"decision","chatId":-1001,"userId":11,"action":"restrict","payload":{"ruleId":"profile.account-signature","textExcerpt":"夜课特惠"}}` + "\n" +
		`{"eventId":"e2","at":"` + ts + `","type":"message_allow","chatId":-1001,"userId":12,"action":"allow","payload":{"isNewcomer":true,"textExcerpt":"大家好"}}` + "\n"
	if err := os.WriteFile(evPath, []byte(events), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := appendCalibrationLabel(lblPath, CalibrationLabel{SampleID: "e1", Label: "ad", LabeledAt: ts}); err != nil {
		t.Fatal(err)
	}
	if err := appendCalibrationLabel(lblPath, CalibrationLabel{SampleID: "e2", Label: "normal", LabeledAt: ts}); err != nil {
		t.Fatal(err)
	}
	samples, err := loadCalibrationSamples(evPath, lblPath, -1001, "", false, 50)
	if err != nil {
		t.Fatalf("loadCalibrationSamples error: %v", err)
	}
	if len(samples) != 2 {
		t.Fatalf("expected 2 samples, got %d", len(samples))
	}
	rep := buildCalibrationReport(samples)
	if rep["adRecall"].(float64) != 1.0 || rep["normalFPRate"].(float64) != 0.0 || rep["degradedToRestrict"].(int) != 0 {
		t.Fatalf("unexpected report: %+v", rep)
	}
}

func TestHistoricalAssessmentBlocksInsufficientSamples(t *testing.T) {
	for _, report := range []map[string]any{
		buildCalibrationReport(nil),
		{"normalCount": 299, "adCount": 30, "restrictFP": 0, "warnFP": 0, "degradedToRestrict": 0},
	} {
		assessCalibrationHistory(report, 0.01, 0.05)
		if report["gatePass"] != false || report["historicalStatus"] != "insufficient_samples" {
			t.Fatalf("insufficient samples must block: %+v", report)
		}
	}
	report := map[string]any{"normalCount": 300, "adCount": 30, "restrictFP": 0, "warnFP": 0, "degradedToRestrict": 0}
	assessCalibrationHistory(report, 0.01, 0.05)
	if report["gatePass"] != false || report["historicalStatus"] != "within_thresholds" {
		t.Fatalf("historical assessment must never authorize release: %+v", report)
	}
}
