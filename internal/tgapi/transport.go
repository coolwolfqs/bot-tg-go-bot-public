package tgapi

import (
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"tg-go-bot/internal/telemetry"
)

// instrumentedTransport is shared by polling, raw Telegram calls and the
// durable action queues. It measures the real API exchange (not just TCP
// reachability) and applies a short per-method circuit breaker when a proxy or
// upstream is repeatedly unavailable.
type instrumentedTransport struct {
	base http.RoundTripper
}

type circuitState struct {
	failures  int
	openUntil time.Time
}

// Telegram's endpoint on 61 is reached through a transparent proxy that can
// become unreliable when the independent polling, callback, action, delete
// and send lanes all open connections at once. Bound aggregate admission so a
// single upstream incident cannot be amplified by every queue at the same
// time.
const telegramMaxInFlight = 8

var telegramSlots = make(chan struct{}, telegramMaxInFlight)

// R137：answerCallbackQuery 是"按钮反馈"的 UI 心跳，必须优先于审核/删除等
// 重流量。当前代理路径单次请求 3–4s，若与其它调用共用 8 个槽位，回调应答会
// 被挤到超时（实测 p95 4001ms，失败率 62%，用户表现为"点了没反应"）。
// 给它独立的小通道，确保始终有可用并发。
const callbackMaxInFlight = 3

var callbackSlots = make(chan struct{}, callbackMaxInFlight)

func isCallbackMethod(method string) bool { return method == "answerCallbackQuery" }

var telegramCircuit struct {
	sync.Mutex
	byMethod map[string]circuitState
}

func init() { telegramCircuit.byMethod = map[string]circuitState{} }

// InstrumentTransport wraps an HTTP transport used for Telegram Bot API calls.
// It is exported so cmd/bot can use the same instrumentation for getUpdates and
// bot.Send, while this package uses it for its native JSON calls.
func InstrumentTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	if _, ok := base.(*instrumentedTransport); ok {
		return base
	}
	return &instrumentedTransport{base: base}
}

func (t *instrumentedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	method := telegramMethod(req.URL.Path)
	started := time.Now()
	if !allowTelegramCall(method) {
		err := errors.New("telegram circuit open")
		telemetry.ObserveTelegramCall(method, started, 0, err)
		ObserveTelegramNetwork(method, 0, err)
		return nil, err
	}
	if err := acquireTelegramSlot(req, method); err != nil {
		telemetry.ObserveTelegramCall(method, started, 0, err)
		ObserveTelegramNetwork(method, 0, err)
		return nil, err
	}
	defer releaseTelegramSlot(method)
	resp, err := t.base.RoundTrip(req)
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	telemetry.ObserveTelegramCall(method, started, status, err)
	ObserveTelegramNetwork(method, status, err)
	recordTelegramResult(method, status, err)
	return resp, err
}

func acquireTelegramSlot(req *http.Request, method string) error {
	slots := telegramSlots
	if isCallbackMethod(method) {
		slots = callbackSlots
	}
	select {
	case slots <- struct{}{}:
		return nil
	case <-req.Context().Done():
		return fmt.Errorf("telegram transport admission canceled: %w", req.Context().Err())
	}
}

func releaseTelegramSlot(method string) {
	if isCallbackMethod(method) {
		<-callbackSlots
		return
	}
	<-telegramSlots
}

func telegramMethod(raw string) string {
	parts := strings.Split(strings.Trim(path.Clean(raw), "/"), "/")
	if len(parts) == 0 || parts[len(parts)-1] == "" {
		return "unknown"
	}
	return parts[len(parts)-1]
}

func allowTelegramCall(method string) bool {
	telegramCircuit.Lock()
	defer telegramCircuit.Unlock()
	s := telegramCircuit.byMethod[method]
	return s.openUntil.IsZero() || time.Now().After(s.openUntil)
}

func recordTelegramResult(method string, status int, err error) {
	failure := err != nil || status == 429 || status >= 500
	telegramCircuit.Lock()
	defer telegramCircuit.Unlock()
	s := telegramCircuit.byMethod[method]
	if !failure {
		s.failures = 0
		s.openUntil = time.Time{}
		telegramCircuit.byMethod[method] = s
		return
	}
	s.failures++
	// Five consecutive transient failures open the method for three seconds.
	// This prevents a burst from creating a second failure storm while the
	// durable queue/polling loop performs its own backoff.
	if s.failures >= 5 {
		s.openUntil = time.Now().Add(3 * time.Second)
	}
	telegramCircuit.byMethod[method] = s
}
