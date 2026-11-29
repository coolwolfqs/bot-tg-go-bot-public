package moderation

import (
	"testing"
	"time"
)

func TestGroupBurstShieldActivatesAndExpires(t *testing.T) {
	resetGroupBurstStatesForTest()
	t.Cleanup(resetGroupBurstStatesForTest)

	chatID := int64(-1001000000001)
	base := time.Date(2026, 11, 28, 18, 30, 0, 0, time.UTC)

	// Same user twice does not activate shield.
	if recordGroupBurstRestrictAt(chatID, 1001, base) {
		t.Fatal("1 user must not activate burst shield")
	}
	if recordGroupBurstRestrictAt(chatID, 1001, base.Add(10*time.Second)) {
		t.Fatal("same user repeated must not activate burst shield")
	}
	if recordGroupBurstRestrictAt(chatID, 1002, base.Add(20*time.Second)) {
		t.Fatal("2 distinct users must not activate burst shield")
	}
	if isGroupBurstShieldActiveAt(chatID, base.Add(30*time.Second)) {
		t.Fatal("shield should still be inactive")
	}

	// 3rd distinct user within 5m activates 10m shield.
	if !recordGroupBurstRestrictAt(chatID, 1003, base.Add(2*time.Minute)) {
		t.Fatal("3 distinct users within 5m should activate burst shield")
	}
	if !isGroupBurstShieldActiveAt(chatID, base.Add(5*time.Minute)) {
		t.Fatal("shield should be active within TTL")
	}
	// Expires automatically after TTL.
	if isGroupBurstShieldActiveAt(chatID, base.Add(13*time.Minute)) {
		t.Fatal("shield should expire after 10m TTL")
	}
}
