package tgapi

import "time"

// nextRetryUnix converts a sub-second retry delay to a durable Unix-second
// deadline without truncating it back into the current second. The old
// time.Now().Add(delay).Unix() expression turned the first 500ms retry into an
// immediate retry, which let a transient Telegram failure create a burst.
func nextRetryUnix(now time.Time, delay time.Duration) int64 {
	if delay < 0 {
		delay = 0
	}
	target := now.Add(delay)
	due := target.Unix()
	if time.Unix(due, 0).Before(target) {
		due++
	}
	if due <= now.Unix() {
		due = now.Unix() + 1
	}
	return due
}
