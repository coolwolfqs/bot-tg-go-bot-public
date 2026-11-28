package appeal

// R128：/start 受限扫描的 60s 突发限频（**不做缓存**，lead 裁决）—— 确定性单测。
// 用 mock 统计 getChatMember 次数（真实全量扫描 = 托管群数量），并用注入时钟推进窗口。

import (
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

// scanMethodCount 统计 mock 收到的 getChatMember 次数（= 真实扫描的群次数）。
func scanMethodCount(mock *appealMock) int {
	n := 0
	for _, m := range mock.methods() {
		if m == "getChatMember" {
			n++
		}
	}
	return n
}

// fakeClock 可推进的测试时钟（避免 sleep）。
type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// setupR128 在 R124 的 3 群夹具上重置限频状态并冻结时钟。
func setupR128(t *testing.T) (*appealMock, *fakeClock, *tgbotapi.BotAPI) {
	t.Helper()
	mock, bot := setupR124(t)
	ResetRestrictScanStateForTest()
	clock := &fakeClock{now: time.Now()}
	SetRestrictScanClockForTest(clock.Now)
	t.Cleanup(func() {
		SetRestrictScanClockForTest(nil)
		ResetRestrictScanStateForTest()
	})
	return mock, clock, bot
}

// ① 60s 内前 5 次 /start 各真实扫描 1 次；第 6 次 → 0 次扫描 + 限频文案 + throttled 遥测。
func TestStartScanBurstLimit(t *testing.T) {
	mock, clock, bot := setupR128(t)
	groups := len(common.GetManagedGroupIDs())
	if groups == 0 {
		t.Fatal("测试需要至少 1 个托管群")
	}
	mock.setMemberStatusForChat(r124ChatB, appealTestUserID, "kicked")

	// 前 5 次（每次仅推进 1s，仍在 60s 窗口内）：每次都实时扫描（**无缓存**）。
	for i := 0; i < restrictScanBurstMax; i++ {
		handleStart(bot, appealTestUserID, appealTestUserID, "用户")
		clock.Advance(time.Second)
	}
	if got := scanMethodCount(mock); got != restrictScanBurstMax*groups {
		t.Fatalf("前 %d 次 /start 应各扫描 1 轮（共 %d 次 getChatMember），got %d",
			restrictScanBurstMax, restrictScanBurstMax*groups, got)
	}

	// 第 6 次：超限 → 0 次扫描 + 限频文案。
	before := scanMethodCount(mock)
	handleStart(bot, appealTestUserID, appealTestUserID, "用户")
	if got := scanMethodCount(mock); got != before {
		t.Fatalf("超限时不得再扫描（应仍为 %d 次）, got %d", before, got)
	}
	if !lastSentContains(mock, "操作过于频繁") {
		t.Fatalf("超限应回复限频文案；已发送=%v", mock.sentMessagesForTest())
	}
	if !hasAppealOutcome(appealOutcomeThrottled) {
		t.Fatal("超限应发出 throttled 遥测")
	}
	// received 仍每次发（漏斗分母不变）。
	received := 0
	for _, e := range appealEvents() {
		if e.Outcome == appealOutcomeReceived {
			received++
		}
	}
	if received != restrictScanBurstMax+1 {
		t.Fatalf("received 应每次 /start 都发（漏斗分母不变），got %d", received)
	}
}

// ② 窗口滑出后恢复扫描（60s 后旧记录过期）。
func TestStartScanLimitWindowSlides(t *testing.T) {
	mock, clock, bot := setupR128(t)
	groups := len(common.GetManagedGroupIDs())

	for i := 0; i < restrictScanBurstMax; i++ {
		handleStart(bot, appealTestUserID, appealTestUserID, "用户")
		clock.Advance(time.Second)
	}
	handleStart(bot, appealTestUserID, appealTestUserID, "用户") // 超限
	if got := scanMethodCount(mock); got != restrictScanBurstMax*groups {
		t.Fatalf("超限后应仍为 %d 次扫描, got %d", restrictScanBurstMax*groups, got)
	}
	clock.Advance(restrictScanWindow + time.Second)
	handleStart(bot, appealTestUserID, appealTestUserID, "用户") // 窗口滑出 → 允许
	if got := scanMethodCount(mock); got != (restrictScanBurstMax+1)*groups {
		t.Fatalf("窗口滑出后应恢复扫描（共 %d 次）, got %d", (restrictScanBurstMax+1)*groups, got)
	}
}

// ③ 不同用户的限频互不影响。
func TestStartScanLimitPerUser(t *testing.T) {
	mock, clock, bot := setupR128(t)
	groups := len(common.GetManagedGroupIDs())
	other := appealTestUserID + 1

	for i := 0; i < restrictScanBurstMax; i++ {
		handleStart(bot, appealTestUserID, appealTestUserID, "用户")
		clock.Advance(time.Second)
	}
	// A 已超限；B 仍应正常扫描。
	before := scanMethodCount(mock)
	handleStart(bot, appealTestUserID, appealTestUserID, "用户")
	if got := scanMethodCount(mock); got != before {
		t.Fatalf("A 超限后不应再扫描, got %d", got)
	}
	handleStart(bot, other, other, "用户B")
	if got := scanMethodCount(mock); got != before+groups {
		t.Fatalf("B 未超限应正常扫描（+%d 次）, got %d", groups, got)
	}
}

// ④ userID==0 直通（不计数、不扫描；R124 既有行为）。
func TestStartScanZeroUserPassthrough(t *testing.T) {
	mock, _, bot := setupR128(t)

	handleStart(bot, 0, 0, "匿名")
	handleStart(bot, 0, 0, "匿名")
	if got := scanMethodCount(mock); got != 0 {
		t.Fatalf("userID==0 不应触发扫描（R124 既有行为）, got %d", got)
	}
	groups, throttled := detectRestrictedGroupsLimited(bot, 0)
	if throttled || len(groups) != 0 {
		t.Fatalf("userID==0 应直通: groups=%v throttled=%v", groups, throttled)
	}
}

// lastSentContains 判断最近一次 sendMessage 文本是否包含 sub。
func lastSentContains(mock *appealMock, sub string) bool {
	msgs := mock.sentMessagesForTest()
	if len(msgs) == 0 {
		return false
	}
	for _, m := range msgs {
		if strings.Contains(m["text"], sub) {
			return true
		}
	}
	return false
}
