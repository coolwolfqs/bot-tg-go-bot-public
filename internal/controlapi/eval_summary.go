package controlapi

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/telemetry"
)

type EvalVisionSummary struct {
	PhotoObservations int     `json:"photoObservations"`
	UncaptionedPhotos int     `json:"uncaptionedPhotos"`
	VisionTriggered   int     `json:"visionTriggered"`
	VisionUnavailable int     `json:"visionUnavailable"`
	VisionAvgMs       float64 `json:"visionAvgMs"`
}

type EvalRuleCount struct {
	RuleID string `json:"ruleId"`
	Count  int    `json:"count"`
}

type EvalAppealSummary struct {
	Total          int             `json:"total"`
	CaptchaTimeout int             `json:"captchaTimeout"`
	TopRules       []EvalRuleCount `json:"topRules,omitempty"`
}

// EvalSummaryResponse exposes Phase 1-3 & Sprint 1-3 operational evaluation
// metrics to the 8099 console without exposing raw user message text.
type EvalSummaryResponse struct {
	GeneratedAt            string            `json:"generatedAt"`
	WindowHours            int               `json:"windowHours"`
	ChatID                 int64             `json:"chatId,omitempty"`
	EventsScanned          int               `json:"eventsScanned"`
	Allows                 int               `json:"allows"`
	DecisionsByAction      map[string]int    `json:"decisionsByAction"`
	BurstShieldActivations int               `json:"burstShieldActivations"`
	Vision                 EvalVisionSummary `json:"vision"`
	Appeals                EvalAppealSummary `json:"appeals"`
	StrategyFingerprint    string            `json:"strategyFingerprint,omitempty"`
}

func (s *Server) evalSummary(w http.ResponseWriter, r *http.Request) {
	hours := 24
	if raw := strings.TrimSpace(r.URL.Query().Get("hours")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v >= 1 && v <= 168 {
			hours = v
		}
	}
	var chatFilter int64
	if raw := strings.TrimSpace(r.URL.Query().Get("chatId")); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
			chatFilter = v
		}
	}
	summary, err := buildEvalSummary(telemetry.DefaultStorePath(), hours, chatFilter, time.Now())
	if err != nil {
		write(w, http.StatusServiceUnavailable, map[string]any{"error": "评测汇总不可用", "detail": err.Error()})
		return
	}
	write(w, http.StatusOK, envelope(summary, common.GetBotSettings().Version))
}

func buildEvalSummary(path string, hours int, chatFilter int64, now time.Time) (EvalSummaryResponse, error) {
	resp := EvalSummaryResponse{
		GeneratedAt:       now.UTC().Format(time.RFC3339Nano),
		WindowHours:       hours,
		ChatID:            chatFilter,
		DecisionsByAction: map[string]int{},
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return resp, nil
		}
		return resp, err
	}
	defer f.Close()

	cutoff := now.Add(-time.Duration(hours) * time.Hour)
	var visionDurSum int64
	var visionDurCount int
	lastRuleByUser := map[int64]string{}
	appealRules := map[string]int{}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev telemetry.Event
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		if ev.At != "" {
			if t, err := time.Parse(time.RFC3339Nano, ev.At); err == nil && t.Before(cutoff) {
				continue
			}
		}
		if chatFilter != 0 && ev.ChatID != chatFilter {
			continue
		}
		resp.EventsScanned++
		if ev.StrategyFingerprint != "" {
			resp.StrategyFingerprint = ev.StrategyFingerprint
		}
		switch ev.Type {
		case "message_allow":
			resp.Allows++
		case "burst_shield":
			if ev.Action == "activate" {
				resp.BurstShieldActivations++
			}
		case "decision":
			act := ev.Action
			if act == "" {
				act = "other"
			}
			resp.DecisionsByAction[act]++
			if ev.UserID > 0 {
				ruleID, _ := ev.Payload["ruleId"].(string)
				if ruleID == "" && ev.Detail != "" {
					ruleID = strings.Split(ev.Detail, ";")[0]
				}
				if ruleID != "" {
					lastRuleByUser[ev.UserID] = ruleID
				}
			}
		case "model_observation":
			if b, _ := ev.Payload["hasPhoto"].(bool); b {
				resp.Vision.PhotoObservations++
			}
			if b, _ := ev.Payload["uncaptionedPhoto"].(bool); b {
				resp.Vision.UncaptionedPhotos++
			}
			if b, _ := ev.Payload["visionTriggered"].(bool); b {
				resp.Vision.VisionTriggered++
				if ev.Outcome == "fallback" || ev.Outcome == "error" || ev.Outcome == "timeout" {
					resp.Vision.VisionUnavailable++
				}
				if ev.Duration > 0 {
					visionDurSum += ev.Duration
					visionDurCount++
				}
			}
		case "appeal":
			resp.Appeals.Total++
			if strings.Contains(ev.Detail, "captcha_timeout") {
				resp.Appeals.CaptchaTimeout++
			}
			if ev.UserID > 0 {
				if rID := lastRuleByUser[ev.UserID]; rID != "" {
					appealRules[rID]++
				}
			}
		}
	}
	if visionDurCount > 0 {
		resp.Vision.VisionAvgMs = float64(visionDurSum) / float64(visionDurCount)
	}
	if len(appealRules) > 0 {
		list := make([]EvalRuleCount, 0, len(appealRules))
		for k, v := range appealRules {
			list = append(list, EvalRuleCount{RuleID: k, Count: v})
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].Count != list[j].Count {
				return list[i].Count > list[j].Count
			}
			return list[i].RuleID < list[j].RuleID
		})
		if len(list) > 10 {
			list = list[:10]
		}
		resp.Appeals.TopRules = list
	}
	return resp, sc.Err()
}
