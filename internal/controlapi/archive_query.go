package controlapi

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/telemetry"
)

// M4 (R184): Cross-archive multi-day trend aggregation.
// Transparently reads both active events.jsonl and daily compressed archives
// (<dataDir>/archives/events-*.jsonl.gz), deduplicating by eventId so 32MB
// rotation never causes trend blind spots.

type DailyTrendPoint struct {
	Date         string `json:"date"`
	Allows       int    `json:"allows"`
	Restrict     int    `json:"restrict"`
	Warn         int    `json:"warn"`
	Vote         int    `json:"vote"`
	Appeals      int    `json:"appeals"`
	BurstShields int    `json:"burstShields"`
}

func (s *Server) historyTrendGet(w http.ResponseWriter, r *http.Request) {
	days := 7
	if raw := strings.TrimSpace(r.URL.Query().Get("days")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v >= 1 && v <= 30 {
			days = v
		}
	}
	var chatFilter int64
	if raw := strings.TrimSpace(r.URL.Query().Get("chatId")); raw != "" {
		chatFilter, _ = strconv.ParseInt(raw, 10, 64)
	}
	points := buildHistoryTrend(telemetry.DefaultStorePath(), days, chatFilter, time.Now())
	write(w, http.StatusOK, envelope(map[string]any{
		"days":   days,
		"chatId": chatFilter,
		"series": points,
	}, common.GetBotSettings().Version))
}

func buildHistoryTrend(eventsPath string, days int, chatFilter int64, now time.Time) []DailyTrendPoint {
	cutoff := now.AddDate(0, 0, -days)
	byDay := map[string]*DailyTrendPoint{}
	seenIDs := map[string]struct{}{}

	scanReader := func(r io.Reader) {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
		for sc.Scan() {
			var ev telemetry.Event
			if json.Unmarshal(sc.Bytes(), &ev) != nil {
				continue
			}
			if chatFilter != 0 && ev.ChatID != chatFilter {
				continue
			}
			if len(ev.At) < 10 {
				continue
			}
			if t, err := time.Parse(time.RFC3339Nano, ev.At); err == nil && t.Before(cutoff) {
				continue
			}
			if ev.EventID != "" {
				if _, dup := seenIDs[ev.EventID]; dup {
					continue
				}
				seenIDs[ev.EventID] = struct{}{}
			}
			day := ev.At[:10]
			pt := byDay[day]
			if pt == nil {
				pt = &DailyTrendPoint{Date: day}
				byDay[day] = pt
			}
			switch ev.Type {
			case "message_allow":
				pt.Allows++
			case "decision":
				switch ev.Action {
				case "restrict":
					pt.Restrict++
				case "warn":
					pt.Warn++
				case "vote":
					pt.Vote++
				}
			case "appeal":
				pt.Appeals++
			case "burst_shield":
				if ev.Action == "activate" {
					pt.BurstShields++
				}
			}
		}
	}

	// 1. Scan daily .jsonl.gz archives in <dir>/archives/
	archiveDir := filepath.Join(filepath.Dir(eventsPath), "archives")
	if entries, err := os.ReadDir(archiveDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl.gz") {
				continue
			}
			f, err := os.Open(filepath.Join(archiveDir, e.Name()))
			if err != nil {
				continue
			}
			if gz, err := gzip.NewReader(f); err == nil {
				scanReader(gz)
				_ = gz.Close()
			}
			_ = f.Close()
		}
	}

	// 2. Scan active events.jsonl
	if f, err := os.Open(eventsPath); err == nil {
		scanReader(f)
		_ = f.Close()
	}

	out := make([]DailyTrendPoint, 0, len(byDay))
	for _, pt := range byDay {
		out = append(out, *pt)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out
}
