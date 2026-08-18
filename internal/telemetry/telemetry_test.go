package telemetry

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestObserveTelegramCallAndSnapshot(t *testing.T) {
	method := "testTelemetryMethod"
	ObserveTelegramCall(method, time.Now().Add(-25*time.Millisecond), 200, nil)
	ObserveTelegramCall(method, time.Now().Add(-40*time.Millisecond), 0, errors.New("context deadline exceeded"))

	snapshot := Snapshot()
	metrics, ok := snapshot.Telegram[method]
	if !ok {
		t.Fatalf("missing metrics for %s", method)
	}
	if metrics.Attempts != 2 || metrics.Success != 1 || metrics.Failures != 1 {
		t.Fatalf("unexpected call metrics: %+v", metrics)
	}
	if metrics.Timeouts != 1 || metrics.P95Ms <= 0 || metrics.MaxMs < metrics.P95Ms {
		t.Fatalf("latency/error dimensions not recorded: %+v", metrics)
	}
}

func TestCategorizeErrorVocabulary(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code int
		want string
	}{
		{name: "timeout", err: errors.New("context deadline exceeded"), want: "timeout"},
		{name: "eof", err: errors.New("unexpected EOF"), want: "eof"},
		{name: "network", err: errors.New("telegram request failed"), want: "network"},
		{name: "rate", code: 429, want: "rate_limited"},
		{name: "server", code: 503, want: "telegram_5xx"},
		{name: "permission", err: errors.New("not enough rights"), want: "permission"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CategorizeError(tc.err, tc.code); got != tc.want {
				t.Fatalf("CategorizeError() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRecordEventIsBounded(t *testing.T) {
	for i := 0; i < 140; i++ {
		RecordEvent(Event{Type: "test", Detail: "bounded"})
	}
	if got := len(Snapshot().Recent); got != 128 {
		t.Fatalf("recent event ring = %d, want 128", got)
	}
}

func TestDurableEventsProjectBusinessMetrics(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := ConfigureStore(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		eventStore.Lock()
		eventStore.path = ""
		eventStore.Unlock()
	})
	RecordEvent(Event{Type: "decision", ChatID: -1001, Action: "ban", Outcome: "queued"})
	RecordEvent(Event{Type: "action", ChatID: -1001, Action: "ban", Outcome: "success", Duration: 12})
	RecordEvent(Event{Type: "appeal", ChatID: -1001, UserID: 7, Action: "unban", Outcome: "success", Duration: 20})
	RecordEvent(Event{Type: "appeal", ChatID: -1001, UserID: 8, Action: "unban", Outcome: "failure", Duration: 30})

	rows, err := LoadEvents(10)
	if err != nil || len(rows) != 4 || rows[0].SchemaVersion != 1 || rows[0].EventID == "" {
		t.Fatalf("durable events=%d err=%v rows=%+v", len(rows), err, rows)
	}
	metrics, err := BusinessSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if metrics.DecisionCount != 1 || metrics.ActionSuccess != 1 || metrics.Review.AppealAttempts != 2 || metrics.Review.AppealSuccesses != 1 || metrics.Review.AppealSuccessRate == nil || *metrics.Review.AppealSuccessRate != .5 {
		t.Fatalf("business metrics=%+v", metrics)
	}
	if len(metrics.GroupRiskRank) != 1 || metrics.GroupRiskRank[0].ChatID != -1001 || metrics.ActionLatencyP50Ms != 12 {
		t.Fatalf("risk/latency projection=%+v", metrics)
	}
}
