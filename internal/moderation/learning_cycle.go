package moderation

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"tg-go-bot/internal/common"
	modelcenter "tg-go-bot/internal/model"
	"tg-go-bot/internal/telemetry"
)

const (
	learningInterval  = 2 * time.Hour
	learningMaxEvents = 500
	learningMaxText   = 240
)

type LearningEvent struct {
	At      string `json:"at"`
	Text    string `json:"text"`
	Verdict string `json:"verdict"`
	Source  string `json:"source"`
}

type LearningProposal struct {
	Pattern         string  `json:"pattern"`
	Category        string  `json:"category"`
	Confidence      float64 `json:"confidence"`
	Reason          string  `json:"reason"`
	Evidence        int     `json:"evidence"`
	NormalConflicts int     `json:"normalConflicts"`
	Status          string  `json:"status"`
}

type LearningReport struct {
	SchemaVersion int                `json:"schemaVersion"`
	GeneratedAt   string             `json:"generatedAt"`
	InputHash     string             `json:"inputHash"`
	EventCount    int                `json:"eventCount"`
	SpamCount     int                `json:"spamCount"`
	NormalCount   int                `json:"normalCount"`
	Summary       string             `json:"summary"`
	Proposals     []LearningProposal `json:"proposals"`
	Warnings      []string           `json:"warnings"`
}

var (
	learningFileMu sync.Mutex
	learningRunMu  sync.Mutex
)

func learningEventsPath() string {
	if p := os.Getenv("LEARNING_EVENTS_PATH"); p != "" {
		return p
	}
	return filepath.Join(filepath.Dir(modelPath()), "learning_events.jsonl")
}

func learningReportPath() string {
	if p := os.Getenv("LEARNING_REPORT_PATH"); p != "" {
		return p
	}
	return filepath.Join(filepath.Dir(modelPath()), "learning_proposals.json")
}

// recordLearningEvent 只接收人工最终裁决。自动规则和 AI 输出不得成为权威训练数据。
func recordLearningEvent(text, verdict, source string) {
	text = strings.TrimSpace(text)
	if text == "" || (verdict != "spam" && verdict != "normal") || (source != "admin" && source != "community") {
		return
	}
	if utf8.RuneCountInString(text) > learningMaxText {
		text = string([]rune(text)[:learningMaxText])
	}
	e := LearningEvent{At: time.Now().Format(time.RFC3339Nano), Text: text, Verdict: verdict, Source: source}
	raw, _ := json.Marshal(e)
	learningFileMu.Lock()
	defer learningFileMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(learningEventsPath()), 0o700); err != nil {
		log.Printf("[学习循环] 创建目录失败: %v", err)
		return
	}
	f, err := os.OpenFile(learningEventsPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("[学习循环] 记录人工裁决失败: %v", err)
		return
	}
	_, writeErr := f.Write(append(raw, '\n'))
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		log.Printf("[学习循环] 写入人工裁决失败: %v %v", writeErr, closeErr)
	}
}

func loadLearningEvents() []LearningEvent {
	f, err := os.Open(learningEventsPath())
	if err != nil {
		return nil
	}
	defer f.Close()
	events := make([]LearningEvent, 0, learningMaxEvents)
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 4096), 256*1024)
	for s.Scan() {
		var e LearningEvent
		if json.Unmarshal(s.Bytes(), &e) == nil && e.Text != "" && (e.Verdict == "spam" || e.Verdict == "normal") {
			events = append(events, e)
			if len(events) > learningMaxEvents {
				events = events[len(events)-learningMaxEvents:]
			}
		}
	}
	return events
}

func learningHash(events []LearningEvent) string {
	raw, _ := json.Marshal(events)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func readLearningReport() LearningReport {
	var report LearningReport
	raw, err := os.ReadFile(learningReportPath())
	if err == nil {
		_ = json.Unmarshal(raw, &report)
	}
	return report
}

func LearningSnapshot() LearningReport {
	learningFileMu.Lock()
	defer learningFileMu.Unlock()
	report := readLearningReport()
	if report.SchemaVersion == 0 {
		report.SchemaVersion = 1
	}
	if report.Proposals == nil {
		report.Proposals = []LearningProposal{}
	}
	if report.Warnings == nil {
		report.Warnings = []string{}
	}
	telemetry.SetLearning(telemetry.LearningMetrics{LastRunAt: report.GeneratedAt, Events: report.EventCount, Spam: report.SpamCount, Normal: report.NormalCount, Proposals: len(report.Proposals), NormalMissing: report.EventCount > 0 && report.NormalCount == 0})
	return report
}

func writeLearningReport(report LearningReport) error {
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	target := learningReportPath()
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", target, os.Getpid())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

func validateLearningProposals(events []LearningEvent, proposals []LearningProposal) []LearningProposal {
	out := make([]LearningProposal, 0, len(proposals))
	seen := map[string]bool{}
	for _, p := range proposals {
		p.Pattern = strings.TrimSpace(p.Pattern)
		if p.Pattern == "" || utf8.RuneCountInString(p.Pattern) > 40 || (p.Category != "ad" && p.Category != "porn") || p.Confidence < .5 || p.Confidence > .95 || seen[p.Pattern] {
			continue
		}
		spam, normal := 0, 0
		for _, e := range events {
			if strings.Contains(e.Text, p.Pattern) {
				if e.Verdict == "spam" {
					spam++
				} else {
					normal++
				}
			}
		}
		p.Evidence, p.NormalConflicts = spam, normal
		if spam < 2 || normal > 0 {
			continue
		}
		p.Status = "pending_changeset"
		seen[p.Pattern] = true
		out = append(out, p)
	}
	return out
}

func runLearningAnalysis() {
	learningRunMu.Lock()
	defer learningRunMu.Unlock()
	learningFileMu.Lock()
	events := loadLearningEvents()
	current := readLearningReport()
	learningFileMu.Unlock()
	if len(events) == 0 {
		return
	}
	hash := learningHash(events)
	if current.InputHash == hash {
		return
	}
	spam, normal := 0, 0
	for _, e := range events {
		if e.Verdict == "spam" {
			spam++
		} else {
			normal++
		}
	}
	report := LearningReport{SchemaVersion: 1, GeneratedAt: time.Now().Format(time.RFC3339Nano), InputHash: hash, EventCount: len(events), SpamCount: spam, NormalCount: normal, Proposals: []LearningProposal{}}
	cfg := common.GetConfig()
	if !modelcenter.Ready() && (cfg == nil || cfg.APIBase == "" || cfg.APIKey == "") {
		report.Warnings = []string{"AI 未配置，保留人工样本等待下个周期"}
		learningFileMu.Lock()
		_ = writeLearningReport(report)
		learningFileMu.Unlock()
		return
	}
	rawEvents, _ := json.Marshal(events)
	prompt := "按 ad/porn 和关键词/结构/行为分类分析人工最终裁决，只提取重复出现且可解释的短模式；不要把正常问题、城市名或单个泛词当关键词。返回JSON：{\"summary\":\"...\",\"proposals\":[{\"pattern\":\"短模式\",\"category\":\"ad|porn\",\"confidence\":0.5,\"reason\":\"...\"}]}。人工裁决：" + string(rawEvents)
	payload := map[string]interface{}{"messages": []map[string]string{{"role": "system", "content": "你是审核规则分析器，只返回JSON，不自动发布规则。"}, {"role": "user", "content": prompt}}, "temperature": .1, "max_tokens": 1200}
	if modelcenter.Ready() {
		if content, ok := aiRequestContent(cfg, "", payload); ok {
			start, end := strings.Index(content, "{"), strings.LastIndex(content, "}")
			if start >= 0 && end > start {
				var parsed struct {
					Summary   string             `json:"summary"`
					Proposals []LearningProposal `json:"proposals"`
				}
				if json.Unmarshal([]byte(content[start:end+1]), &parsed) == nil {
					report.Summary = parsed.Summary
					report.Proposals = validateLearningProposals(events, parsed.Proposals)
				}
			}
		}
	} else {
		models := append([]string{cfg.AIModel}, cfg.AIFallbackModels...)
		for _, model := range models {
			if model == "" {
				continue
			}
			content, ok := aiRequestContent(cfg, model, payload)
			if !ok {
				continue
			}
			start, end := strings.Index(content, "{"), strings.LastIndex(content, "}")
			if start < 0 || end <= start {
				continue
			}
			var parsed struct {
				Summary   string             `json:"summary"`
				Proposals []LearningProposal `json:"proposals"`
			}
			if json.Unmarshal([]byte(content[start:end+1]), &parsed) != nil {
				continue
			}
			report.Summary = parsed.Summary
			report.Proposals = validateLearningProposals(events, parsed.Proposals)
			break
		}
	}
	if report.Summary == "" {
		report.Warnings = append(report.Warnings, "AI 分析失败，未形成规则候选")
	}
	if normal == 0 {
		report.Warnings = append(report.Warnings, "本周期没有正常样本，暂不建议扩大自动拦截范围")
	}
	learningFileMu.Lock()
	err := writeLearningReport(report)
	learningFileMu.Unlock()
	if err != nil {
		log.Printf("[学习循环] 写入分析报告失败: %v", err)
		return
	}
	log.Printf("[学习循环] 两小时分析完成: 人工样本%d 垃圾%d 正常%d 候选%d（等待ChangeSet审核）", len(events), spam, normal, len(report.Proposals))
}

func StartLearningCycle() {
	StartLearningCycleContext(context.Background())
}

// StartLearningCycleContext makes the long-running analysis loop cancellable;
// the immediate startup analysis remains unchanged.
func StartLearningCycleContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		defer common.RecoverGoroutine("learningCycle")
		// 启动即补跑一次，避免服务在两小时内频繁重启导致分析长期饥饿。
		runLearningAnalysis()
		t := time.NewTicker(learningInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				runLearningAnalysis()
			}
		}
	}()
}
