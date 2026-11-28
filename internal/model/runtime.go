package model

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	modelRuntimeConcurrency = 8
	modelRuntimeQueue       = 32
	modLaneConcurrency      = 6
	modLaneQueue            = 24
	agentLaneConcurrency    = 4
	agentLaneQueue          = 16
	harnessLatencyWindow    = 64
	modelCircuitFailures    = 3
	modelCircuitOpenFor     = 20 * time.Second
)

// HarnessMetrics summarizes recent runtime health and latency for a single
// built-in AI capability (e.g. ban-judgement, console-config, private-chat).
type HarnessMetrics struct {
	Requests    uint64 `json:"requests"`
	Successes   uint64 `json:"successes"`
	Failures    uint64 `json:"failures"`
	Fallbacks   uint64 `json:"fallbacks"`
	P50Ms       int64  `json:"p50Ms"`
	P95Ms       int64  `json:"p95Ms"`
	LastModelID string `json:"lastModelId,omitempty"`
	CircuitOpen bool   `json:"circuitOpen"`
}

// RuntimeSnapshot is the safe, provider-neutral health view of the model
// center. It intentionally contains counts and timestamps only; no URL,
// response body, model prompt, or credential is retained here.
type RuntimeSnapshot struct {
	Concurrency          int                       `json:"concurrency"`
	InFlight             int                       `json:"inFlight"`
	QueueDepth           int                       `json:"queueDepth"`
	QueueCapacity        int                       `json:"queueCapacity"`
	ModerationInFlight   int                       `json:"moderationInFlight"`
	ModerationQueueDepth int                       `json:"moderationQueueDepth"`
	AgentInFlight        int                       `json:"agentInFlight"`
	AgentQueueDepth      int                       `json:"agentQueueDepth"`
	Requests             uint64                    `json:"requests"`
	Successes            uint64                    `json:"successes"`
	Failures             uint64                    `json:"failures"`
	Fallbacks            uint64                    `json:"fallbacks"`
	BusyRejects          uint64                    `json:"busyRejects"`
	Timeouts             uint64                    `json:"timeouts"`
	InvalidResponses     uint64                    `json:"invalidResponses"`
	OpenCircuits         int                       `json:"openCircuits"`
	LastSuccessAt        string                    `json:"lastSuccessAt,omitempty"`
	LastFailureAt        string                    `json:"lastFailureAt,omitempty"`
	PrimaryChannelID     string                    `json:"primaryChannelId,omitempty"`
	PrimaryModelID       string                    `json:"primaryModelId,omitempty"`
	PrimaryState         string                    `json:"primaryState,omitempty"`
	PrimaryDetail        string                    `json:"primaryDetail,omitempty"`
	PrimaryFallbackOnly  bool                      `json:"primaryFallbackOnly,omitempty"`
	Harnesses            map[string]HarnessMetrics `json:"harnesses,omitempty"`
}

// BusyError is returned before an upstream call when the bounded runtime
// queue is full. Callers can distinguish overload from provider failure and
// present a retryable response instead of treating it as a bad request.
type BusyError struct {
	QueueCapacity int
}

func (e *BusyError) Error() string {
	if e != nil && e.QueueCapacity > 0 {
		return fmt.Sprintf("模型服务当前繁忙，排队上限为 %d，请稍后重试", e.QueueCapacity)
	}
	return "模型服务当前繁忙，请稍后重试"
}

func IsBusy(err error) bool {
	var target *BusyError
	return errors.As(err, &target)
}

type harnessStats struct {
	requests    uint64
	successes   uint64
	failures    uint64
	fallbacks   uint64
	lastModelID string
	latencies   []int64
}

type modelRuntimeState struct {
	// Bulkhead pools: moderation keeps dedicated priority slots (modSlots/modQueue)
	// while agent/chat requests use slots/queue so bursty chats never starve spam checks.
	modSlots chan struct{}
	modQueue chan struct{}
	slots    chan struct{}
	queue    chan struct{}

	requests         atomic.Uint64
	successes        atomic.Uint64
	failures         atomic.Uint64
	fallbacks        atomic.Uint64
	busyRejects      atomic.Uint64
	timeouts         atomic.Uint64
	invalidResponses atomic.Uint64
	lastSuccessAt    atomic.Int64
	lastFailureAt    atomic.Int64
	requestSequence  atomic.Uint64

	healthMu     sync.Mutex
	health       map[string]modelHealth
	outcomes     map[string]modelOutcome
	harnessStats map[string]*harnessStats
}

type modelHealth struct {
	failureStreak int
	openUntil     time.Time
}

type modelOutcome struct {
	success bool
	at      time.Time
}

var modelRuntime = modelRuntimeState{
	modSlots:     make(chan struct{}, modLaneConcurrency),
	modQueue:     make(chan struct{}, modLaneQueue),
	slots:        make(chan struct{}, agentLaneConcurrency),
	queue:        make(chan struct{}, agentLaneQueue),
	health:       map[string]modelHealth{},
	outcomes:     map[string]modelOutcome{},
	harnessStats: map[string]*harnessStats{},
}

func nextRuntimeRequestID() string {
	return fmt.Sprintf("m-%d-%d", time.Now().UnixNano(), modelRuntime.requestSequence.Add(1))
}

func acquireRuntime(ctx context.Context) (func(), error) {
	return acquireRuntimeFor(ctx, false)
}

func acquireRuntimeFor(ctx context.Context, moderationLane bool) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	slots, queue, capQ := modelRuntime.slots, modelRuntime.queue, agentLaneQueue
	if moderationLane {
		slots, queue, capQ = modelRuntime.modSlots, modelRuntime.modQueue, modLaneQueue
	}
	select {
	case slots <- struct{}{}:
		modelRuntime.requests.Add(1)
		return func() { <-slots }, nil
	default:
	}
	select {
	case queue <- struct{}{}:
		select {
		case slots <- struct{}{}:
			<-queue
			modelRuntime.requests.Add(1)
			return func() { <-slots }, nil
		case <-ctx.Done():
			<-queue
			return nil, ctx.Err()
		}
	default:
		modelRuntime.busyRejects.Add(1)
		return nil, &BusyError{QueueCapacity: capQ}
	}
}

func recordHarnessOutcome(harnessID, modelID string, latencyMs int64, ok, fallback bool) {
	id := strings.TrimSpace(harnessID)
	if id == "" {
		return
	}
	modelRuntime.healthMu.Lock()
	defer modelRuntime.healthMu.Unlock()
	if modelRuntime.harnessStats == nil {
		modelRuntime.harnessStats = map[string]*harnessStats{}
	}
	st := modelRuntime.harnessStats[id]
	if st == nil {
		st = &harnessStats{}
		modelRuntime.harnessStats[id] = st
	}
	st.requests++
	if ok {
		st.successes++
		if fallback {
			st.fallbacks++
		}
		if modelID != "" {
			st.lastModelID = modelID
		}
		if latencyMs >= 0 {
			st.latencies = append(st.latencies, latencyMs)
			if len(st.latencies) > harnessLatencyWindow {
				st.latencies = st.latencies[len(st.latencies)-harnessLatencyWindow:]
			}
		}
	} else {
		st.failures++
	}
}

func percentileMs(samples []int64, pct float64) int64 {
	if len(samples) == 0 {
		return 0
	}
	cp := append([]int64(nil), samples...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	idx := int(float64(len(cp)-1) * pct)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

func recordRuntimeSuccess() {
	modelRuntime.successes.Add(1)
	modelRuntime.lastSuccessAt.Store(time.Now().UnixNano())
}

func recordRuntimeFailure() {
	modelRuntime.failures.Add(1)
	modelRuntime.lastFailureAt.Store(time.Now().UnixNano())
}

func recordRuntimeFallback() { modelRuntime.fallbacks.Add(1) }

func recordRuntimeReason(reason string) {
	if reason == "timeout" {
		modelRuntime.timeouts.Add(1)
	}
	if reason == "invalid_response" {
		modelRuntime.invalidResponses.Add(1)
	}
}

func healthKey(ref ModelRef) string {
	return strings.TrimSpace(ref.ChannelID) + "\x00" + strings.TrimSpace(ref.ModelID)
}

func circuitOpen(ref ModelRef) bool {
	key := healthKey(ref)
	modelRuntime.healthMu.Lock()
	defer modelRuntime.healthMu.Unlock()
	health := modelRuntime.health[key]
	if health.openUntil.IsZero() {
		return false
	}
	if time.Now().Before(health.openUntil) {
		return true
	}
	health.openUntil = time.Time{}
	health.failureStreak = 0
	modelRuntime.health[key] = health
	return false
}

func recordHealthSuccess(ref ModelRef) {
	key := healthKey(ref)
	modelRuntime.healthMu.Lock()
	delete(modelRuntime.health, key)
	if modelRuntime.outcomes == nil {
		modelRuntime.outcomes = map[string]modelOutcome{}
	}
	modelRuntime.outcomes[key] = modelOutcome{success: true, at: time.Now()}
	modelRuntime.healthMu.Unlock()
}

func recordHealthFailure(ref ModelRef, err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	key := healthKey(ref)
	now := time.Now()
	modelRuntime.healthMu.Lock()
	health := modelRuntime.health[key]
	health.failureStreak++
	if health.failureStreak >= modelCircuitFailures {
		health.openUntil = now.Add(modelCircuitOpenFor)
	}
	modelRuntime.health[key] = health
	if modelRuntime.outcomes == nil {
		modelRuntime.outcomes = map[string]modelOutcome{}
	}
	modelRuntime.outcomes[key] = modelOutcome{success: false, at: now}
	modelRuntime.healthMu.Unlock()
}

func runtimeTime(value int64) string {
	if value <= 0 {
		return ""
	}
	return time.Unix(0, value).UTC().Format(time.RFC3339Nano)
}

// RuntimeStatus returns an inexpensive lock-free queue/counter view plus
// a short locked read of circuit state. It is safe to call from a health poll.
func RuntimeStatus() RuntimeSnapshot {
	open := 0
	now := time.Now()
	cfg := Snapshot()
	routeMap := routesToMap(cfg.Routes)
	harnesses := make(map[string]HarnessMetrics, len(cfg.Harnesses))

	modelRuntime.healthMu.Lock()
	for _, health := range modelRuntime.health {
		if now.Before(health.openUntil) {
			open++
		}
	}
	for _, h := range cfg.Harnesses {
		m := HarnessMetrics{}
		if st := modelRuntime.harnessStats[h.ID]; st != nil {
			m.Requests = st.requests
			m.Successes = st.successes
			m.Failures = st.failures
			m.Fallbacks = st.fallbacks
			m.LastModelID = st.lastModelID
			m.P50Ms = percentileMs(st.latencies, 0.50)
			m.P95Ms = percentileMs(st.latencies, 0.95)
		}
		if r, ok := routeMap[h.RouteID]; ok {
			if hl := modelRuntime.health[healthKey(r.Primary)]; now.Before(hl.openUntil) {
				m.CircuitOpen = true
			}
		}
		harnesses[h.ID] = m
	}
	modelRuntime.healthMu.Unlock()
	requests := modelRuntime.requests.Load()
	successes := modelRuntime.successes.Load()
	failures := modelRuntime.failures.Load()
	fallbacks := modelRuntime.fallbacks.Load()
	primaryChannelID, primaryModelID, primaryState, primaryDetail := primaryRuntimeHealth(requests, successes, failures, fallbacks)
	modInFlight, modQ := len(modelRuntime.modSlots), len(modelRuntime.modQueue)
	agentInFlight, agentQ := len(modelRuntime.slots), len(modelRuntime.queue)
	return RuntimeSnapshot{
		Concurrency:          modLaneConcurrency + agentLaneConcurrency,
		InFlight:             modInFlight + agentInFlight,
		QueueDepth:           modQ + agentQ,
		QueueCapacity:        modLaneQueue + agentLaneQueue,
		ModerationInFlight:   modInFlight,
		ModerationQueueDepth: modQ,
		AgentInFlight:        agentInFlight,
		AgentQueueDepth:      agentQ,
		Requests:             requests,
		Successes:            successes,
		Failures:             failures,
		Fallbacks:            fallbacks,
		BusyRejects:          modelRuntime.busyRejects.Load(),
		Timeouts:             modelRuntime.timeouts.Load(),
		InvalidResponses:     modelRuntime.invalidResponses.Load(),
		OpenCircuits:         open,
		LastSuccessAt:        runtimeTime(modelRuntime.lastSuccessAt.Load()),
		LastFailureAt:        runtimeTime(modelRuntime.lastFailureAt.Load()),
		PrimaryChannelID:     primaryChannelID,
		PrimaryModelID:       primaryModelID,
		PrimaryState:         primaryState,
		PrimaryDetail:        primaryDetail,
		PrimaryFallbackOnly:  requests > 0 && fallbacks >= requests,
		Harnesses:            harnesses,
	}
}

// primaryRuntimeHealth describes the configured default route separately from
// aggregate process counters. The counters are intentionally process-wide, so
// the detail calls out that limitation; a future per-route metric can refine
// it without changing the public contract.
func primaryRuntimeHealth(requests, successes, failures, fallbacks uint64) (string, string, string, string) {
	ref := firstDefaultRef(Snapshot().Channels)
	if ref.ChannelID == "" || ref.ModelID == "" {
		return "", "", "failed", "默认主模型未配置"
	}
	if circuitOpen(ref) {
		return ref.ChannelID, ref.ModelID, "degraded", "默认主模型熔断中，等待恢复或使用备用模型"
	}
	outcome, observed := primaryModelOutcome(ref)
	if observed {
		if outcome.success {
			// A process-wide failure counter may belong to an older request or a
			// different route. The primary model's latest outcome is the health
			// signal the console actually needs.
			return ref.ChannelID, ref.ModelID, "ready", "默认主模型最近有成功请求"
		}
		if failures >= requests || successes == 0 {
			return ref.ChannelID, ref.ModelID, "failed", "默认主模型最近失败且没有成功完成的运行时请求"
		}
		return ref.ChannelID, ref.ModelID, "degraded", "默认主模型最近失败，备用模型可能已接管"
	}
	if requests == 0 {
		return ref.ChannelID, ref.ModelID, "starting", "模型中心已加载，尚未完成运行时请求探测"
	}
	if failures >= requests {
		return ref.ChannelID, ref.ModelID, "failed", "最近运行时请求全部失败"
	}
	if fallbacks >= requests {
		return ref.ChannelID, ref.ModelID, "degraded", "最近运行时请求全部使用备用模型；主模型尚未完成探测"
	}
	if successes == 0 {
		return ref.ChannelID, ref.ModelID, "starting", "尚未观察到默认主模型的成功结果"
	}
	return ref.ChannelID, ref.ModelID, "ready", "默认主模型最近有成功请求"
}

func primaryModelOutcome(ref ModelRef) (modelOutcome, bool) {
	key := healthKey(ref)
	modelRuntime.healthMu.Lock()
	outcome, ok := modelRuntime.outcomes[key]
	modelRuntime.healthMu.Unlock()
	return outcome, ok
}

func resetRuntimeForTest() {
	modelRuntime.requests.Store(0)
	modelRuntime.successes.Store(0)
	modelRuntime.failures.Store(0)
	modelRuntime.fallbacks.Store(0)
	modelRuntime.busyRejects.Store(0)
	modelRuntime.timeouts.Store(0)
	modelRuntime.invalidResponses.Store(0)
	modelRuntime.lastSuccessAt.Store(0)
	modelRuntime.lastFailureAt.Store(0)
	modelRuntime.requestSequence.Store(0)
	modelRuntime.healthMu.Lock()
	modelRuntime.health = map[string]modelHealth{}
	modelRuntime.outcomes = map[string]modelOutcome{}
	modelRuntime.harnessStats = map[string]*harnessStats{}
	modelRuntime.healthMu.Unlock()
}
