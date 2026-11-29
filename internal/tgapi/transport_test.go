package tgapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestInstrumentTransportOpensMethodCircuitAfterTransientFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()

	method := "circuitProbe"
	telegramCircuit.Lock()
	delete(telegramCircuit.byMethod, method)
	telegramCircuit.Unlock()
	t.Cleanup(func() {
		telegramCircuit.Lock()
		delete(telegramCircuit.byMethod, method)
		telegramCircuit.Unlock()
	})

	client := &http.Client{Transport: InstrumentTransport(http.DefaultTransport)}
	for i := 0; i < 5; i++ {
		resp, err := client.Get(server.URL + "/botredacted/" + method)
		if err != nil {
			t.Fatalf("failure %d should still reach upstream: %v", i+1, err)
		}
		_ = resp.Body.Close()
	}
	if _, err := client.Get(server.URL + "/botredacted/" + method); err == nil || !strings.Contains(err.Error(), "circuit open") {
		t.Fatalf("sixth request should be short-circuited, err=%v", err)
	}
}

func TestInstrumentTransportBoundsAggregateConcurrency(t *testing.T) {
	method := "concurrencyProbe"
	telegramCircuit.Lock()
	delete(telegramCircuit.byMethod, method)
	telegramCircuit.Unlock()
	t.Cleanup(func() {
		telegramCircuit.Lock()
		delete(telegramCircuit.byMethod, method)
		telegramCircuit.Unlock()
	})

	var active, maxActive atomic.Int32
	base := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		current := active.Add(1)
		for {
			old := maxActive.Load()
			if current <= old || maxActive.CompareAndSwap(old, current) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		active.Add(-1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{}`)),
			Header:     make(http.Header),
			Request:    req,
		}, nil
	})
	client := &http.Client{Transport: InstrumentTransport(base)}

	const requests = 24
	var wg sync.WaitGroup
	for i := 0; i < requests; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := client.Get("https://example.test/botredacted/" + method)
			if err != nil {
				t.Errorf("bounded request failed: %v", err)
				return
			}
			_ = resp.Body.Close()
		}()
	}
	wg.Wait()

	if got := maxActive.Load(); got > telegramMaxInFlight {
		t.Fatalf("aggregate Telegram concurrency=%d, want <=%d", got, telegramMaxInFlight)
	}
}
