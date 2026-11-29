package moderation

// R132：firstSeen 容量上限——只在超限时淘汰最旧记录（不按时间删，避免老用户被误判为新人）。

import (
	"testing"
	"time"
)

func TestPruneFirstSeenKeepsNewestWhenOverLimit(t *testing.T) {
	t.Setenv("PROBE_FIRST_SEEN_MAX", "3")
	probeMu.Lock()
	firstSeen = map[string]int64{
		"1": time.Now().Add(-100 * time.Hour).Unix(),
		"2": time.Now().Add(-50 * time.Hour).Unix(),
		"3": time.Now().Add(-10 * time.Hour).Unix(),
		"4": time.Now().Add(-1 * time.Hour).Unix(),
		"5": time.Now().Add(-30 * time.Minute).Unix(),
	}
	dropped := pruneFirstSeenLocked()
	remaining := len(firstSeen)
	_, kept1 := firstSeen["1"]
	_, kept2 := firstSeen["2"]
	_, kept3 := firstSeen["3"]
	probeMu.Unlock()

	if dropped != 2 {
		t.Fatalf("超过上限 2 条应淘汰 2 条，实际 %d", dropped)
	}
	if remaining != 3 {
		t.Fatalf("淘汰后应剩 3 条，实际 %d", remaining)
	}
	if kept1 || kept2 || !kept3 {
		t.Fatalf("应淘汰最旧两条、保留较新三条（kept1=%v kept2=%v kept3=%v）", kept1, kept2, kept3)
	}
}

func TestPruneFirstSeenNoopUnderLimit(t *testing.T) {
	t.Setenv("PROBE_FIRST_SEEN_MAX", "100")
	probeMu.Lock()
	firstSeen = map[string]int64{"1": time.Now().Unix(), "2": time.Now().Unix()}
	dropped := pruneFirstSeenLocked()
	n := len(firstSeen)
	probeMu.Unlock()
	if dropped != 0 || n != 2 {
		t.Fatalf("未超限不应淘汰：dropped=%d remaining=%d", dropped, n)
	}
}
