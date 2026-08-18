package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	modelRuntimeConcurrency = 8
	modelRuntimeQueue       = 32
	modelCircuitFailures    = 3
	modelCircuitOpenFor     = 20 * time.Second
)

// RuntimeSnapshot is the safe, provider-neutral health view of the model
// center. It intentionally contains counts and timestamps only; no URL,
// response body, model prompt, or credential is retained here.
type RuntimeSnapshot struct {
	Concurrency      int    `json:"concurrency"`
	InFlight         int    `json:"inFlight"`
	QueueDepth       int    `json:"queueDepth"`
	QueueCapacity    int    `json:"queueCapacity"`
	Requests         uint64 `json:"requests"`
	Successes        uint64 `json:"successes"`
	Failures         uint64 `json:"failures"`
	Fallbacks        uint64 `json:"fallbacks"`
	BusyRejects      uint64 `json:"busyRejects"`
	Timeouts         uint64 `json:"timeouts"`
	InvalidResponses uint64 `json:"invalidResponses"`
	OpenCircuits     int    `json:"openCircuits"`
	LastSuccessAt    string `json:"lastSuccessAt,omitempty"`
	LastFailureAt    string `json:"lastFailureAt,omitempty"`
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

type modelRuntimeState struct {
	slots chan struct{}
	queue chan struct{}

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

	healthMu sync.Mutex
	health   map[string]modelHealth
}

type modelHealth struct {
	failureStreak int
	openUntil     time.Time
}

var modelRuntime = modelRuntimeState{
	slots:  make(chan struct{}, modelRuntimeConcurrency),
	queue:  make(chan struct{}, modelRuntimeQueue),
	health: map[string]modelHealth{},
}

func nextRuntimeRequestID() string {
	return fmt.Sprintf("m-%d-%d", time.Now().UnixNano(), modelRuntime.requestSequence.Add(1))
}

func acquireRuntime(ctx context.Context) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case modelRuntime.slots <- struct{}{}:
		modelRuntime.requests.Add(1)
		return releaseRuntime, nil
	default:
	}
	select {
	case modelRuntime.queue <- struct{}{}:
		select {
		case modelRuntime.slots <- struct{}{}:
			<-modelRuntime.queue
			modelRuntime.requests.Add(1)
			return releaseRuntime, nil
		case <-ctx.Done():
			<-modelRuntime.queue
			return nil, ctx.Err()
		}
	default:
		modelRuntime.busyRejects.Add(1)
		return nil, &BusyError{QueueCapacity: modelRuntimeQueue}
	}
}

func releaseRuntime() {
	<-modelRuntime.slots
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
	modelRuntime.healthMu.Unlock()
}

func recordHealthFailure(ref ModelRef, err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	key := healthKey(ref)
	modelRuntime.healthMu.Lock()
	health := modelRuntime.health[key]
	health.failureStreak++
	if health.failureStreak >= modelCircuitFailures {
		health.openUntil = time.Now().Add(modelCircuitOpenFor)
	}
	modelRuntime.health[key] = health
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
	modelRuntime.healthMu.Lock()
	for _, health := range modelRuntime.health {
		if now.Before(health.openUntil) {
			open++
		}
	}
	modelRuntime.healthMu.Unlock()
	return RuntimeSnapshot{
		Concurrency:      modelRuntimeConcurrency,
		InFlight:         len(modelRuntime.slots),
		QueueDepth:       len(modelRuntime.queue),
		QueueCapacity:    modelRuntimeQueue,
		Requests:         modelRuntime.requests.Load(),
		Successes:        modelRuntime.successes.Load(),
		Failures:         modelRuntime.failures.Load(),
		Fallbacks:        modelRuntime.fallbacks.Load(),
		BusyRejects:      modelRuntime.busyRejects.Load(),
		Timeouts:         modelRuntime.timeouts.Load(),
		InvalidResponses: modelRuntime.invalidResponses.Load(),
		OpenCircuits:     open,
		LastSuccessAt:    runtimeTime(modelRuntime.lastSuccessAt.Load()),
		LastFailureAt:    runtimeTime(modelRuntime.lastFailureAt.Load()),
	}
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
	modelRuntime.healthMu.Unlock()
}
