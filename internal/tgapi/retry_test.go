package tgapi

import (
	"testing"
	"time"
)

func TestNextRetryUnixDoesNotTruncateIntoCurrentOrPastSecond(t *testing.T) {
	now := time.Unix(1_700_000_000, 900*int64(time.Millisecond))
	target := now.Add(500 * time.Millisecond)
	due := nextRetryUnix(now, 500*time.Millisecond)
	if time.Unix(due, 0).Before(target) {
		t.Fatalf("retry deadline %d is before target %s", due, target)
	}
	if due <= now.Unix() {
		t.Fatalf("retry deadline %d is in the current second", due)
	}

	if due := nextRetryUnix(now, 0); due <= now.Unix() {
		t.Fatalf("zero-delay retry deadline %d is not in the future", due)
	}
}
