package appeal

// R142：验证超时自助解封不受累计解封上限限制。

import "testing"

func TestCaptchaTimeoutBypassesAppealLimit(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	const user, chat = int64(991001), int64(-100991001)
	appealMu.Lock()
	appealCount[user] = 5
	appealMu.Unlock()

	if !appealLimitReached(user, chat, 3) {
		t.Fatal("无超时标记时应受累计上限约束")
	}
	SetCaptchaTimeoutLookup(func(userID, chatID int64) bool { return userID == user && chatID == chat })
	t.Cleanup(func() { SetCaptchaTimeoutLookup(nil) })
	if appealLimitReached(user, chat, 3) {
		t.Fatal("验证超时自助解封不应受累计上限限制")
	}
	// 其它群仍受限制
	if !appealLimitReached(user, int64(-100991002), 3) {
		t.Fatal("非超时群仍应受累计上限约束")
	}
}
