package controlapi

import (
	"testing"
)

// TestPollingWarningKeepsHealthOK verifies P0-3 debounce semantics:
// a transient "warning" on a blocking component (polling) records LastFailureAt
// for observability without flipping aggregate /control/v1/health OK to false,
// whereas "degraded" marks the service unhealthy.
func TestPollingWarningKeepsHealthOK(t *testing.T) {
	ResetComponentHealthForTest()
	t.Cleanup(ResetComponentHealthForTest)

	SetComponentHealth("polling", "warning", "Telegram GetUpdates 瞬时失败 (1/3): timeout")
	snap := healthSnapshot()
	if !snap.OK {
		t.Fatalf("expected OK=true when polling is warning, got false: %+v", snap.Checks)
	}
	var found bool
	for _, c := range snap.Checks {
		if c.Key == "polling" {
			found = true
			if c.Status != "warning" || c.LastFailureAt == "" {
				t.Fatalf("expected polling status=warning with LastFailureAt, got %+v", c)
			}
		}
	}
	if !found {
		t.Fatal("expected polling check in snapshot")
	}

	SetComponentHealth("polling", "degraded", "Telegram GetUpdates 连续失败 3 次: timeout")
	snap = healthSnapshot()
	if snap.OK {
		t.Fatalf("expected OK=false when polling is degraded, got true")
	}

	SetComponentHealth("polling", "ready", "Telegram GetUpdates 正常")
	snap = healthSnapshot()
	if !snap.OK {
		t.Fatalf("expected OK=true after polling recovers to ready")
	}
}
