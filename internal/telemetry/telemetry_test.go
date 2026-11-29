package telemetry

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestEventPolicyVersionIsSerializedWithoutAddingOtherData(t *testing.T) {
	event := Event{Type: "scoring", Action: "final", Outcome: "review", CorrelationID: "corr-policy-test", PolicyVersion: 7}
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["policyVersion"] != float64(7) || decoded["correlationId"] != "corr-policy-test" {
		t.Fatalf("policy metadata missing from serialized event: %s", data)
	}
	for _, forbidden := range []string{"chatId", "userId", "text", "username", "payload"} {
		if _, ok := decoded[forbidden]; ok {
			t.Fatalf("unexpected field %q in scoring metadata: %s", forbidden, data)
		}
	}
}

// resetTelemetryForTest 清空包级累加器，使绝对计数断言在 `-count=N` 下仍成立
// （R117：这些累加器是进程级单例，不重置会在第 2..N 轮累加）。
func resetTelemetryForTest(t *testing.T) {
	t.Helper()
	ResetForTest()
	t.Cleanup(ResetForTest)
}

func TestObserveTelegramCallAndSnapshot(t *testing.T) {
	resetTelemetryForTest(t)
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

func TestObserveQueueUsesBoundedStagesAndCopiesSnapshot(t *testing.T) {
	resetTelemetryForTest(t)
	ObserveQueue("moderation_ai", 3, 10, true)
	ObserveQueue("moderation_ai", 7, 10, false)
	ObserveQueue("moderation_ai", -1, -1, true)
	ObserveQueue("user-123", 9, 10, false) // arbitrary dimensions are ignored

	snapshot := Snapshot()
	got, ok := snapshot.Queues["moderation_ai"]
	if !ok {
		t.Fatal("known queue stage missing from snapshot")
	}
	if got.Depth != 0 || got.Capacity != 0 || got.HighWater != 7 || got.Admissions != 2 || got.Rejects != 1 {
		t.Fatalf("unexpected queue metrics: %+v", got)
	}
	if _, ok := snapshot.Queues["user-123"]; ok {
		t.Fatal("unbounded queue stage was retained")
	}
	snapshot.Queues["moderation_ai"] = QueueMetrics{}
	if Snapshot().Queues["moderation_ai"].HighWater != 7 {
		t.Fatal("snapshot queue map aliases internal telemetry state")
	}
}

func TestObserveQueueDepthRefreshDoesNotCountAdmission(t *testing.T) {
	resetTelemetryForTest(t)
	ObserveQueue("model_runtime", 5, 10, true)
	ObserveQueueDepth("model_runtime", 0, 10)
	got := Snapshot().Queues["model_runtime"]
	if got.Depth != 0 || got.Capacity != 10 || got.HighWater != 5 || got.Admissions != 1 || got.Rejects != 0 {
		t.Fatalf("dequeue depth refresh changed admission metrics or lost high water: %+v", got)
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
	resetTelemetryForTest(t)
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
	// R122：appeal 事件词汇统一为 received/granted/rejected/limit_reached。
	// received（流程进入）不计入"尝试数"，避免被 /start 次数放大；终态才计数。
	RecordEvent(Event{Type: "appeal", ChatID: -1001, UserID: 7, Action: "none", Outcome: "received"})
	RecordEvent(Event{Type: "appeal", ChatID: -1001, UserID: 7, Action: "unban", Outcome: "granted", Duration: 20})
	RecordEvent(Event{Type: "appeal", ChatID: -1001, UserID: 8, Action: "unban", Outcome: "rejected", Duration: 30})
	RecordEvent(Event{Type: "appeal", ChatID: -1001, UserID: 9, Action: "unban", Outcome: "limit_reached"})
	RecordEvent(Event{Type: "review_verdict", Action: "clean", Outcome: "human_confirmed", StrategyFingerprint: "strategy-a"})
	RecordEvent(Event{Type: "review_verdict", Action: "spam", Outcome: "human_confirmed", StrategyFingerprint: "strategy-a"})

	rows, err := LoadEvents(10)
	if err != nil || len(rows) != 8 || rows[0].SchemaVersion != 1 || rows[0].EventID == "" {
		t.Fatalf("durable events=%d err=%v rows=%+v", len(rows), err, rows)
	}
	metrics, err := BusinessSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if metrics.DecisionCount != 1 || metrics.ActionSuccess != 1 || metrics.Review.AppealAttempts != 3 || metrics.Review.AppealSuccesses != 1 || metrics.Review.AppealSuccessRate == nil || *metrics.Review.AppealSuccessRate < .333 || *metrics.Review.AppealSuccessRate > .334 || !metrics.Review.Available || metrics.Review.Reviewed != 2 || metrics.Review.ConfirmedFalsePositives != 1 || metrics.Review.ConfirmedSpam != 1 || metrics.Review.FalsePositiveRate == nil || *metrics.Review.FalsePositiveRate != .5 {
		t.Fatalf("business metrics=%+v", metrics)
	}
	if len(metrics.GroupRiskRank) != 1 || metrics.GroupRiskRank[0].ChatID != -1001 || metrics.ActionLatencyP50Ms != 12 {
		t.Fatalf("risk/latency projection=%+v", metrics)
	}
}
