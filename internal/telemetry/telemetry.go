// Package telemetry contains the small, dependency-free operations telemetry
// layer shared by the Telegram transport, moderation engine and Control API.
// It deliberately owns no business decisions: it only records outcomes and
// exposes bounded snapshots for the 8099 console.
package telemetry

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type CallMetrics struct {
	Attempts    int64   `json:"attempts"`
	Success     int64   `json:"success"`
	Failures    int64   `json:"failures"`
	Timeouts    int64   `json:"timeouts"`
	EOF         int64   `json:"eof"`
	RateLimited int64   `json:"rateLimited"`
	HTTP5xx     int64   `json:"http5xx"`
	LastError   string  `json:"lastError,omitempty"`
	LastAt      string  `json:"lastAt,omitempty"`
	P50Ms       float64 `json:"p50Ms"`
	P95Ms       float64 `json:"p95Ms"`
	MaxMs       float64 `json:"maxMs"`
}

type ActionMetrics struct {
	Attempts    int64          `json:"attempts"`
	Success     int64          `json:"success"`
	Failures    int64          `json:"failures"`
	Pending     int            `json:"pending"`
	InFlight    int            `json:"inFlight"`
	ByKind      map[string]int `json:"byKind,omitempty"`
	ByError     map[string]int `json:"byError,omitempty"`
	LastError   string         `json:"lastError,omitempty"`
	LastErrorAt string         `json:"lastErrorAt,omitempty"`
}

type CacheMetrics struct {
	Groups        int    `json:"groups"`
	LastSuccessAt string `json:"lastSuccessAt,omitempty"`
	LastFailureAt string `json:"lastFailureAt,omitempty"`
	Refreshes     int64  `json:"refreshes"`
	Failures      int64  `json:"failures"`
	Stale         bool   `json:"stale"`
}

type LearningMetrics struct {
	LastRunAt     string `json:"lastRunAt,omitempty"`
	Events        int    `json:"events"`
	Spam          int    `json:"spam"`
	Normal        int    `json:"normal"`
	Proposals     int    `json:"proposals"`
	NormalMissing bool   `json:"normalMissing"`
}

type Event struct {
	SchemaVersion   int            `json:"schemaVersion,omitempty"`
	EventID         string         `json:"eventId,omitempty"`
	At              string         `json:"at"`
	Type            string         `json:"type"`
	ChatID          int64          `json:"chatId,omitempty"`
	UserID          int64          `json:"userId,omitempty"`
	Action          string         `json:"action,omitempty"`
	Method          string         `json:"method,omitempty"`
	Duration        int64          `json:"durationMs,omitempty"`
	Outcome         string         `json:"outcome,omitempty"`
	Error           string         `json:"error,omitempty"`
	Detail          string         `json:"detail,omitempty"`
	Actor           string         `json:"actor,omitempty"`
	CorrelationID   string         `json:"correlationId,omitempty"`
	ResourceVersion int64          `json:"resourceVersion,omitempty"`
	Payload         map[string]any `json:"payload,omitempty"`
}

type OperationsSnapshot struct {
	GeneratedAt string                 `json:"generatedAt"`
	Telegram    map[string]CallMetrics `json:"telegram"`
	Actions     ActionMetrics          `json:"actions"`
	AdminCache  CacheMetrics           `json:"adminCache"`
	Learning    LearningMetrics        `json:"learning"`
	Recent      []Event                `json:"recent"`
}

type callState struct {
	Attempts, Success, Failures, Timeouts, EOF, RateLimited, HTTP5xx int64
	LastError                                                        string
	LastAt                                                           time.Time
	Durations                                                        []float64
}

type state struct {
	sync.Mutex
	calls    map[string]*callState
	actions  ActionMetrics
	cache    CacheMetrics
	learning LearningMetrics
	events   []Event
}

var global = state{calls: map[string]*callState{}, actions: ActionMetrics{ByKind: map[string]int{}, ByError: map[string]int{}}}

var eventStore struct {
	sync.RWMutex
	path      string
	persistMu sync.Mutex
}
var eventSequence atomic.Uint64

const (
	eventStoreMaxBytes  = 16 << 20
	eventStoreKeepBytes = 8 << 20
)

// DefaultStorePath keeps operational events in the bot-owned data directory.
// The console only sees a projection through Control API; it never reads this
// file directly.
func DefaultStorePath() string {
	if path := strings.TrimSpace(os.Getenv("EVENTS_PATH")); path != "" {
		return path
	}
	if path := strings.TrimSpace(os.Getenv("CONFIG_PATH")); path != "" {
		return filepath.Join(filepath.Dir(path), "events.jsonl")
	}
	return "/var/lib/tg-go-bot/events.jsonl"
}

func ConfigureStore(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("事件存储路径为空")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_ = f.Chmod(0o600)
	if err := f.Close(); err != nil {
		return err
	}
	eventStore.Lock()
	eventStore.path = path
	eventStore.Unlock()
	return nil
}

// ObserveTelegramCall records one complete HTTP exchange. The bounded latency
// sample keeps the hot path allocation small while still providing useful P50/P95
// values to operators.
func ObserveTelegramCall(method string, started time.Time, status int, err error) {
	if method == "" {
		method = "unknown"
	}
	d := float64(time.Since(started).Microseconds()) / 1000
	global.Lock()
	c := global.calls[method]
	if c == nil {
		c = &callState{}
		global.calls[method] = c
	}
	c.Attempts++
	if err == nil && status >= 200 && status < 300 {
		c.Success++
	} else {
		c.Failures++
		if status == http.StatusTooManyRequests {
			c.RateLimited++
		}
		if status >= 500 {
			c.HTTP5xx++
		}
		msg := strings.ToLower(strings.TrimSpace(errString(err)))
		if strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline") {
			c.Timeouts++
		}
		if strings.Contains(msg, "eof") {
			c.EOF++
		}
		if msg == "" {
			msg = "http status " + http.StatusText(status)
		}
		c.LastError = msg
		c.LastAt = time.Now()
	}
	c.Durations = append(c.Durations, d)
	if len(c.Durations) > 512 {
		c.Durations = c.Durations[len(c.Durations)-512:]
	}
	global.Unlock()
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func ObserveAction(kind, outcome, errCategory string) {
	global.Lock()
	global.actions.Attempts++
	if outcome == "success" {
		global.actions.Success++
	} else {
		global.actions.Failures++
	}
	if kind != "" {
		global.actions.ByKind[kind]++
	}
	if errCategory != "" {
		global.actions.ByError[errCategory]++
		global.actions.LastError = errCategory
		global.actions.LastErrorAt = time.Now().Format(time.RFC3339Nano)
	}
	global.Unlock()
}

func SetActionQueue(pending, inFlight int) {
	global.Lock()
	global.actions.Pending, global.actions.InFlight = pending, inFlight
	global.Unlock()
}

func SetAdminCache(m CacheMetrics)  { global.Lock(); global.cache = m; global.Unlock() }
func SetLearning(m LearningMetrics) { global.Lock(); global.learning = m; global.Unlock() }

func RecordEvent(e Event) {
	if e.SchemaVersion == 0 {
		e.SchemaVersion = 1
	}
	if e.EventID == "" {
		e.EventID = fmt.Sprintf("evt-%d-%d", time.Now().UnixNano(), eventSequence.Add(1))
	}
	if e.At == "" {
		e.At = time.Now().Format(time.RFC3339Nano)
	}
	if raw, err := json.Marshal(e); err == nil {
		log.Printf("[运行事件] %s", raw)
	}
	persistEvent(e)
	global.Lock()
	global.events = append(global.events, e)
	if len(global.events) > 128 {
		global.events = global.events[len(global.events)-128:]
	}
	global.Unlock()
}

func persistEvent(event Event) {
	eventStore.RLock()
	path := eventStore.path
	eventStore.RUnlock()
	if path == "" {
		return
	}
	raw, err := json.Marshal(event)
	if err != nil {
		return
	}
	eventStore.persistMu.Lock()
	defer eventStore.persistMu.Unlock()
	if info, statErr := os.Stat(path); statErr == nil && info.Size() >= eventStoreMaxBytes {
		compactEventStore(path)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("[运行事件] 持久化失败: %v", err)
		return
	}
	_ = f.Chmod(0o600)
	if _, err := f.Write(append(raw, '\n')); err != nil {
		log.Printf("[运行事件] 写入失败: %v", err)
	}
	_ = f.Close()
}

func compactEventStore(path string) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) <= eventStoreKeepBytes {
		return
	}
	keep := raw[len(raw)-eventStoreKeepBytes:]
	if index := bytesIndexNewline(keep); index >= 0 && index+1 < len(keep) {
		keep = keep[index+1:]
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".events-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(keep); err != nil || tmp.Close() != nil {
		_ = tmp.Close()
		return
	}
	_ = os.Rename(tmpName, path)
}

func bytesIndexNewline(value []byte) int {
	for index, item := range value {
		if item == '\n' {
			return index
		}
	}
	return -1
}

// LoadEvents returns the newest durable events. It is deliberately bounded so
// the metrics endpoint remains predictable even after a long-running bot.
func LoadEvents(limit int) ([]Event, error) {
	if limit <= 0 {
		limit = 1000
	}
	eventStore.RLock()
	path := eventStore.path
	eventStore.RUnlock()
	if path == "" {
		global.Lock()
		defer global.Unlock()
		if len(global.events) <= limit {
			return append([]Event(nil), global.events...), nil
		}
		return append([]Event(nil), global.events[len(global.events)-limit:]...), nil
	}
	eventStore.persistMu.Lock()
	defer eventStore.persistMu.Unlock()
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []Event{}, nil
		}
		return nil, err
	}
	defer f.Close()
	rows := make([]Event, 0, limit)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var event Event
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			continue
		}
		rows = append(rows, event)
		if len(rows) > limit {
			rows = rows[1:]
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

type ReviewMetrics struct {
	Available         bool     `json:"available"`
	Reviewed          int      `json:"reviewed"`
	FalsePositiveRate *float64 `json:"falsePositiveRate,omitempty"`
	AppealAttempts    int      `json:"appealAttempts"`
	AppealSuccesses   int      `json:"appealSuccesses"`
	AppealSuccessRate *float64 `json:"appealSuccessRate,omitempty"`
	CoverageNote      string   `json:"coverageNote,omitempty"`
}

type GroupRisk struct {
	ChatID         int64 `json:"chatId"`
	Score          int   `json:"score"`
	Decisions      int   `json:"decisions"`
	Warnings       int   `json:"warnings"`
	Bans           int   `json:"bans"`
	ActionFailures int   `json:"actionFailures"`
}

type BusinessMetrics struct {
	GeneratedAt        string        `json:"generatedAt"`
	EventCount         int           `json:"eventCount"`
	DecisionCount      int           `json:"decisionCount"`
	ActionAttempts     int64         `json:"actionAttempts"`
	ActionSuccess      int64         `json:"actionSuccess"`
	ActionFailures     int64         `json:"actionFailures"`
	ActionSuccessRate  float64       `json:"actionSuccessRate"`
	ActionLatencyP50Ms float64       `json:"actionLatencyP50Ms"`
	ActionLatencyP95Ms float64       `json:"actionLatencyP95Ms"`
	Review             ReviewMetrics `json:"review"`
	GroupRiskRank      []GroupRisk   `json:"groupRiskRank"`
	Coverage           []string      `json:"coverage"`
}

func BusinessSnapshot() (BusinessMetrics, error) {
	events, err := LoadEvents(10000)
	if err != nil {
		return BusinessMetrics{}, err
	}
	metrics := BusinessMetrics{GeneratedAt: time.Now().UTC().Format(time.RFC3339Nano), EventCount: len(events), Coverage: []string{"decision", "action", "appeal"}}
	actionDurations := make([]float64, 0, len(events))
	appealAttempts, appealSuccesses := 0, 0
	type riskState struct {
		GroupRisk
	}
	risks := map[int64]*riskState{}
	for _, event := range events {
		switch event.Type {
		case "decision":
			metrics.DecisionCount++
			if event.ChatID != 0 {
				state := risks[event.ChatID]
				if state == nil {
					state = &riskState{GroupRisk: GroupRisk{ChatID: event.ChatID}}
					risks[event.ChatID] = state
				}
				state.Decisions++
				state.Score++
				switch event.Action {
				case "warn":
					state.Warnings++
					state.Score += 2
				case "ban", "vote_spam":
					state.Bans++
					state.Score += 4
				}
			}
		case "action":
			if event.Outcome == "success" {
				metrics.ActionSuccess++
			} else if event.Outcome == "failure" {
				metrics.ActionFailures++
			}
			if event.Duration > 0 {
				actionDurations = append(actionDurations, float64(event.Duration))
			}
			if event.ChatID != 0 && event.Outcome == "failure" {
				state := risks[event.ChatID]
				if state == nil {
					state = &riskState{GroupRisk: GroupRisk{ChatID: event.ChatID}}
					risks[event.ChatID] = state
				}
				state.ActionFailures++
				state.Score += 2
			}
		case "appeal":
			appealAttempts++
			if event.Outcome == "success" {
				appealSuccesses++
			}
		}
	}
	metrics.ActionAttempts = metrics.ActionSuccess + metrics.ActionFailures
	if metrics.ActionAttempts > 0 {
		metrics.ActionSuccessRate = float64(metrics.ActionSuccess) / float64(metrics.ActionAttempts)
	}
	metrics.ActionLatencyP50Ms = percentileSorted(actionDurations, .50)
	metrics.ActionLatencyP95Ms = percentileSorted(actionDurations, .95)
	metrics.Review = ReviewMetrics{Available: false, AppealAttempts: appealAttempts, AppealSuccesses: appealSuccesses, CoverageNote: "当前已接入申诉结果；人工误判复核事件尚未接入，falsePositiveRate 不估算"}
	if appealAttempts > 0 {
		rate := float64(appealSuccesses) / float64(appealAttempts)
		metrics.Review.AppealSuccessRate = &rate
	}
	for _, state := range risks {
		metrics.GroupRiskRank = append(metrics.GroupRiskRank, state.GroupRisk)
	}
	sort.Slice(metrics.GroupRiskRank, func(i, j int) bool {
		if metrics.GroupRiskRank[i].Score != metrics.GroupRiskRank[j].Score {
			return metrics.GroupRiskRank[i].Score > metrics.GroupRiskRank[j].Score
		}
		return metrics.GroupRiskRank[i].ChatID < metrics.GroupRiskRank[j].ChatID
	})
	if len(metrics.GroupRiskRank) > 20 {
		metrics.GroupRiskRank = metrics.GroupRiskRank[:20]
	}
	return metrics, nil
}

func percentileSorted(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sort.Float64s(values)
	return values[int(float64(len(values)-1)*p)]
}

func Snapshot() OperationsSnapshot {
	global.Lock()
	defer global.Unlock()
	telegram := make(map[string]CallMetrics, len(global.calls))
	for method, c := range global.calls {
		vals := append([]float64(nil), c.Durations...)
		sort.Float64s(vals)
		telegram[method] = CallMetrics{Attempts: c.Attempts, Success: c.Success, Failures: c.Failures, Timeouts: c.Timeouts, EOF: c.EOF, RateLimited: c.RateLimited, HTTP5xx: c.HTTP5xx, LastError: c.LastError, LastAt: formatTime(c.LastAt), P50Ms: percentile(vals, .50), P95Ms: percentile(vals, .95), MaxMs: max(vals)}
	}
	events := append([]Event(nil), global.events...)
	return OperationsSnapshot{GeneratedAt: time.Now().Format(time.RFC3339Nano), Telegram: telegram, Actions: cloneActions(global.actions), AdminCache: global.cache, Learning: global.learning, Recent: events}
}

func cloneActions(a ActionMetrics) ActionMetrics {
	out := a
	out.ByKind = map[string]int{}
	for k, v := range a.ByKind {
		out.ByKind[k] = v
	}
	out.ByError = map[string]int{}
	for k, v := range a.ByError {
		out.ByError[k] = v
	}
	return out
}
func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339Nano)
}
func max(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	return v[len(v)-1]
}
func percentile(v []float64, p float64) float64 {
	if len(v) == 0 {
		return 0
	}
	i := int(float64(len(v)-1) * p)
	return v[i]
}

// CategorizeError is shared by retry queues and the dashboard. It intentionally
// returns a small stable vocabulary instead of exposing transport internals.
func CategorizeError(err error, status int) string {
	if status == http.StatusTooManyRequests {
		return "rate_limited"
	}
	if status >= 500 {
		return "telegram_5xx"
	}
	s := strings.ToLower(errString(err))
	switch {
	case strings.Contains(s, "timeout") || strings.Contains(s, "deadline"):
		return "timeout"
	case strings.Contains(s, "eof"):
		return "eof"
	case strings.Contains(s, "circuit open"):
		return "circuit_open"
	case strings.Contains(s, "request failed") || strings.Contains(s, "request canceled") || strings.Contains(s, "context canceled") || strings.Contains(s, "connection reset") || strings.Contains(s, "connection refused") || strings.Contains(s, "broken pipe") || strings.Contains(s, "transport is closing") || strings.Contains(s, "no such host"):
		return "network"
	case strings.Contains(s, "not enough rights") || strings.Contains(s, "administrator rights"):
		return "permission"
	case strings.Contains(s, "not found") || strings.Contains(s, "not participant"):
		return "not_found"
	case s == "":
		return "unknown"
	default:
		return "rejected"
	}
}
