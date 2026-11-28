package moderation

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tg-go-bot/internal/common"
	modelcenter "tg-go-bot/internal/model"
)

type aiEvalCase struct {
	ID       string   `json:"id"`
	Group    string   `json:"group"`
	Expected string   `json:"expected"` // "spam" | "normal"
	UserName string   `json:"userName"`
	Bio      string   `json:"bio"`
	Text     string   `json:"text"`
	History  []string `json:"history"`
	Newcomer bool     `json:"newcomer"`
}

func loadAIEvalGolden(t *testing.T) []aiEvalCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "ai_eval_golden.json"))
	if err != nil {
		t.Fatalf("read golden dataset: %v", err)
	}
	var cases []aiEvalCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("parse golden dataset: %v", err)
	}
	if len(cases) < 20 {
		t.Fatalf("golden dataset too small: %d", len(cases))
	}
	return cases
}

func TestAIEvalGoldenSuiteOffline(t *testing.T) {
	cases := loadAIEvalGolden(t)
	spamCnt, normCnt := 0, 0
	for _, tc := range cases {
		if tc.Expected == "spam" {
			spamCnt++
		} else if tc.Expected == "normal" {
			normCnt++
		} else {
			t.Fatalf("invalid expected label in %s: %q", tc.ID, tc.Expected)
		}
		uScore, uReasons := usernameScore(tc.UserName)
		bScore, bReasons := bioScore(tc.Bio)
		kw := localKeywordMatch(tc.Text)
		cScore, cReasons, _ := contentScore(tc.Text, kw, 1, false)
		prompt := buildCompactFastPromptWithProfile(
			tc.UserName, tc.Bio, tc.Text, tc.History, kw,
			uScore, cScore, uReasons, cReasons,
			1, false, 0, 0, 0, false, false,
			bScore, bReasons, tc.Newcomer, false, false,
		)
		if !strings.Contains(prompt, tc.Text) {
			t.Errorf("%s: fast prompt truncated message text", tc.ID)
		}
		if tc.Expected == "normal" && !tc.Newcomer && len(tc.History) >= 5 && uScore < 20 && bScore == 0 {
			if !strings.Contains(prompt, "正向信任信号") {
				t.Errorf("%s: veteran normal case missing positive trust prior", tc.ID)
			}
		}
		// Ensure none of the hard-negative normal cases trigger direct >=0.85 keyword ban
		if tc.Expected == "normal" && kw != nil && kw.Confidence >= 0.85 {
			t.Errorf("%s: normal case hit >=0.85 keyword directly: %+v", tc.ID, kw)
		}
	}
	if spamCnt < 15 || normCnt < 10 {
		t.Fatalf("unbalanced golden suite: spam=%d normal=%d", spamCnt, normCnt)
	}

	// Verify R164 calibration helpers
	rescued := &common.AnalysisResult{Category: "ad", Confidence: 0.62, Origin: "ai"}
	deepNormal := &common.AnalysisResult{Category: "normal", Confidence: 0.94, Origin: "ai", Reason: "老群友日常吐槽"}
	if !calibrateVeteranRescueByDeep(rescued, deepNormal, 6, 0, 0, nil, false, false, false) || rescued.Category != "normal" {
		t.Fatalf("expected veteran rescue to flip borderline ad -> normal: %+v", rescued)
	}
	// Strong profile spam calibration
	borderline := &common.AnalysisResult{Category: "ad", Confidence: 0.62, Origin: "ai"}
	if !calibrateUncertainSpamWithStrongProfile(borderline, 45, 0, false) || borderline.Confidence < 0.70 {
		t.Fatalf("expected strong profile calibration >= 0.70: %+v", borderline)
	}
}

// TestLiveAIEvalBenchmark runs the 30-case golden benchmark against the real configured
// moderation model (opt-in via RUN_LIVE_AI_EVAL=1, read-only).
func TestLiveAIEvalBenchmark(t *testing.T) {
	if os.Getenv("RUN_LIVE_AI_EVAL") != "1" {
		t.Skip("set RUN_LIVE_AI_EVAL=1 to run live AI accuracy benchmark")
	}
	regPath := os.Getenv("EVAL_MODEL_REGISTRY")
	secPath := os.Getenv("EVAL_MODEL_SECRETS")
	if regPath == "" {
		regPath = "/opt/tg-unban-bot/model-registry.json"
	}
	if secPath == "" {
		secPath = "/opt/tg-unban-bot/model-secrets.json"
	}
	if err := modelcenter.Configure(regPath, secPath, ""); err != nil {
		t.Fatalf("configure model center: %v", err)
	}
	if err := modelcenter.Load(); err != nil {
		t.Fatalf("load model center: %v", err)
	}
	defer modelcenter.ResetForTest()

	cases := loadAIEvalGolden(t)
	var tp, fp, tn, fn int
	var totalMs int64
	for _, tc := range cases {
		uScore, uReasons := usernameScore(tc.UserName)
		bScore, bReasons := bioScore(tc.Bio)
		kw := localKeywordMatch(tc.Text)
		cScore, cReasons, _ := contentScore(tc.Text, kw, 1, false)
		started := time.Now()
		res := aiAnalyzeWithSignalsTwoStageCorrelation(
			0, tc.Text, tc.History, tc.UserName, kw, uScore, cScore, uReasons, cReasons,
			1, false, 0, 0, 0, false, false,
			tc.Bio, bScore, bReasons, tc.Newcomer, false, false, nil, "eval-"+tc.ID,
		)
		elapsed := time.Since(started).Milliseconds()
		totalMs += elapsed

		predSpam := res != nil && (res.Category == "ad" || res.Category == "porn") && res.Confidence >= 0.55
		wantSpam := tc.Expected == "spam"
		switch {
		case wantSpam && predSpam:
			tp++
		case !wantSpam && predSpam:
			fp++
			t.Logf("[FP 误伤] %s (%s): cat=%s conf=%.2f reason=%q | text=%q", tc.ID, tc.Group, res.Category, res.Confidence, res.Reason, tc.Text)
		case !wantSpam && !predSpam:
			tn++
		case wantSpam && !predSpam:
			fn++
			cat, conf, reason := "nil", 0.0, ""
			if res != nil {
				cat, conf, reason = res.Category, res.Confidence, res.Reason
			}
			t.Logf("[FN 漏判] %s (%s): cat=%s conf=%.2f reason=%q | user=%q bio=%q text=%q", tc.ID, tc.Group, cat, conf, reason, tc.UserName, tc.Bio, tc.Text)
		}
	}
	precision := float64(tp) / float64(max(1, tp+fp))
	recall := float64(tp) / float64(max(1, tp+fn))
	f1 := 0.0
	if precision+recall > 0 {
		f1 = 2 * precision * recall / (precision + recall)
	}
	fpr := float64(fp) / float64(max(1, fp+tn))
	avgMs := totalMs / int64(len(cases))
	t.Logf("=== LIVE AI EVAL SUMMARY (%d cases) ===", len(cases))
	t.Logf("TP=%d FP=%d TN=%d FN=%d | Precision=%.1f%% Recall=%.1f%% F1=%.1f%% FPR=%.1f%% | AvgLatency=%dms",
		tp, fp, tn, fn, precision*100, recall*100, f1*100, fpr*100, avgMs)
	if fp > 0 {
		t.Errorf("FPR gate failed: %d false positives (want 0)", fp)
	}
	if recall < 0.90 {
		t.Errorf("Recall gate failed: %.1f%% < 90%%", recall*100)
	}
}
