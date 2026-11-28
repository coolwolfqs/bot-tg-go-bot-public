package moderation

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tg-go-bot/internal/common"
)

var learningFixtureMu sync.Mutex

func appendLearningFixtureEvent(t *testing.T, text, verdict, source string) {
	t.Helper()
	text = strings.TrimSpace(text)
	if text == "" || (verdict != "spam" && verdict != "normal") || (source != "admin" && source != "community") {
		return
	}
	if len([]rune(text)) > learningMaxText {
		text = string([]rune(text)[:learningMaxText])
	}
	e := LearningEvent{At: "2026-10-13T00:00:00Z", Text: text, Verdict: verdict, Source: source}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	learningFixtureMu.Lock()
	defer learningFixtureMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(learningEventsPath()), 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(learningEventsPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func learningFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("LEARNING_EVENTS_PATH", filepath.Join(dir, "learning_events.jsonl"))
	t.Setenv("LEARNING_REPORT_PATH", filepath.Join(dir, "learning_proposals.json"))
	previous := common.GetConfig()
	t.Cleanup(func() { common.SetConfig(previous) })
	return dir
}

func TestLearningAnalysisExtractsSharedPatternAndRejectsConflicts(t *testing.T) {
	learningFixture(t)
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "兼职返利加我") || !strings.Contains(string(body), "高薪返利加我") {
			t.Errorf("AI 学习请求必须包含人工裁决样本: %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		inner, _ := json.Marshal(map[string]any{
			"summary": "识别返利引流结构",
			"proposals": []map[string]any{
				{"pattern": "返利加我", "category": "ad", "confidence": 0.88},
				{"pattern": "返利", "category": "ad", "confidence": 0.9},
				{"pattern": "只出现一次", "category": "ad", "confidence": 0.9},
			},
		})
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]string{"content": string(inner)}}}})
	}))
	defer server.Close()
	common.SetConfig(&common.Config{APIBase: server.URL, APIKey: "test-key", AIModel: "primary"})
	appendLearningFixtureEvent(t, "兼职返利加我", "spam", "admin")
	appendLearningFixtureEvent(t, "高薪返利加我", "spam", "community")
	appendLearningFixtureEvent(t, "返利活动是骗局吗", "normal", "admin")

	runLearningAnalysis()
	report := LearningSnapshot()
	if calls != 1 {
		t.Fatalf("首次分析应调用一次 AI, got %d", calls)
	}
	if report.EventCount != 3 || report.SpamCount != 2 || report.NormalCount != 1 {
		t.Fatalf("学习统计不正确: %+v", report)
	}
	if len(report.Proposals) != 1 || report.Proposals[0].Pattern != "返利加我" || report.Proposals[0].Status != "pending_changeset" {
		t.Fatalf("只应保留重复垃圾且无正常冲突的候选: %+v", report.Proposals)
	}
	if report.Proposals[0].Evidence != 2 || report.Proposals[0].NormalConflicts != 0 {
		t.Fatalf("候选证据未正确回填: %+v", report.Proposals[0])
	}

	runLearningAnalysis()
	if calls != 1 {
		t.Fatalf("相同输入哈希不应重复调用 AI, got %d", calls)
	}
}

func TestLearningAnalysisFallsBackAndKeepsProposalPending(t *testing.T) {
	learningFixture(t)
	var models []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &payload)
		models = append(models, payload.Model)
		if payload.Model == "primary" {
			http.Error(w, "primary unavailable", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"summary\":\"fallback ok\",\"proposals\":[{\"pattern\":\"代理返利加我\",\"category\":\"ad\",\"confidence\":0.8}]}"}}]}`))
	}))
	defer server.Close()
	common.SetConfig(&common.Config{APIBase: server.URL, APIKey: "test-key", AIModel: "primary", AIFallbackModels: []string{"fallback"}})
	appendLearningFixtureEvent(t, "代理返利加我", "spam", "admin")
	appendLearningFixtureEvent(t, "代理返利加我马上联系", "spam", "admin")

	runLearningAnalysis()
	report := LearningSnapshot()
	if len(models) != 2 || models[0] != "primary" || models[1] != "fallback" {
		t.Fatalf("学习分析应按主备模型回退: %v", models)
	}
	if report.Summary != "fallback ok" || len(report.Proposals) != 1 || report.Proposals[0].Status != "pending_changeset" {
		t.Fatalf("fallback 候选应保留待 ChangeSet 状态: %+v", report)
	}
}

func TestLearningEventsAreBoundedAndConcurrentWritesStayValid(t *testing.T) {
	learningFixture(t)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			appendLearningFixtureEvent(t, strings.Repeat("长", 241)+string(rune('A'+i)), "spam", "community")
		}(i)
	}
	wg.Wait()
	events := loadLearningEvents()
	if len(events) != 32 {
		t.Fatalf("并发人工裁决丢失或重复: got %d", len(events))
	}
	for _, event := range events {
		if len([]rune(event.Text)) != learningMaxText {
			t.Fatalf("样本应截断到 %d 个字符, got %d", learningMaxText, len([]rune(event.Text)))
		}
	}
	raw, err := os.ReadFile(learningEventsPath())
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		t.Fatalf("人工裁决文件未落盘: err=%v", err)
	}
}

func TestLearningEventsRejectAutomatedVerdicts(t *testing.T) {
	learningFixture(t)
	appendLearningFixtureEvent(t, "AI 自动判断的样本", "spam", "ai")
	appendLearningFixtureEvent(t, "规则自动处置的样本", "ad", "rule")
	appendLearningFixtureEvent(t, "非法分类", "ad", "admin")
	if events := loadLearningEvents(); len(events) != 0 {
		t.Fatalf("automated or invalid labels must not be treated as authoritative training data: %+v", events)
	}
}
