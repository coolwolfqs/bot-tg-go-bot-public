package appeal

// R124：申诉流程精简（自动识别受限群 + 未受限明确告知）—— 确定性单测。
// 全部断言基于 mock 收到的 sendMessage/editMessageText 参数与 telemetry 事件，无 sleep。

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
	"tg-go-bot/internal/telemetry"
)

const (
	r124ChatA = int64(-100661001)
	r124ChatB = int64(-100661002)
	r124ChatC = int64(-100661003)
)

// setupR124 配置 3 个托管群，并让测试用户默认**未受限**（各用例自行指定受限群）。
func setupR124(t *testing.T) (*appealMock, *tgbotapi.BotAPI) {
	t.Helper()
	ResetForTest()
	telemetry.ResetForTest()
	// R128：/start 受限扫描是进程内缓存 + 限频状态，跨用例必须重置（否则同一 userID 会命中
	// 其它用例留下的缓存/被限频，导致 R124 三条路径的断言看到旧结果）。
	ResetRestrictScanStateForTest()
	SetRestrictScanClockForTest(nil)
	punish.ClearBanCooldownForTest(appealTestUserID)
	t.Setenv("CONFIG_PATH", t.TempDir()+"/config.json")
	previous := common.GetConfig()
	common.SetConfig(&common.Config{ManagedGroups: []common.GroupEntry{
		{ID: r124ChatA, Name: "群A"}, {ID: r124ChatB, Name: "群B"}, {ID: r124ChatC, Name: "群C"},
	}})
	t.Cleanup(func() {
		common.SetConfig(previous)
		ResetForTest()
		telemetry.ResetForTest()
		ResetRestrictScanStateForTest()
		SetRestrictScanClockForTest(nil)
		punish.ClearBanCooldownForTest(appealTestUserID)
	})
	m, bot := newAppealTestBot(t)
	m.setStatus(appealTestUserID, "member") // 默认未受限
	return m, bot
}

// lastSent 返回最近一次 sendMessage/editMessageText 的参数。
func lastSent(t *testing.T, m *appealMock) map[string]string {
	t.Helper()
	msgs := m.sentMessages()
	if len(msgs) == 0 {
		t.Fatal("未捕获到任何消息发送")
	}
	return msgs[len(msgs)-1]
}

// keyboardCallbackData 解析 reply_markup 中的 callback_data（按行展开）。
func keyboardCallbackData(t *testing.T, sent map[string]string) [][]string {
	t.Helper()
	raw := strings.TrimSpace(sent["reply_markup"])
	if raw == "" {
		return nil
	}
	var kb struct {
		InlineKeyboard [][]struct {
			Text         string `json:"text"`
			CallbackData string `json:"callback_data"`
		} `json:"inline_keyboard"`
	}
	if err := json.Unmarshal([]byte(raw), &kb); err != nil {
		t.Fatalf("reply_markup 解析失败: %v (%s)", err, raw)
	}
	out := make([][]string, 0, len(kb.InlineKeyboard))
	for _, row := range kb.InlineKeyboard {
		var r []string
		for _, btn := range row {
			r = append(r, btn.CallbackData)
		}
		out = append(out, r)
	}
	return out
}

func hasAppealOutcome(outcome string) bool {
	for _, e := range appealEvents() {
		if e.Outcome == outcome {
			return true
		}
	}
	return false
}

// ① 单群受限 → 1 次点击即可入队并执行（3 次点击 → 1 次）。
func TestAppealStartAutoSingleGroupOneClick(t *testing.T) {
	m, bot := setupR124(t)
	m.setMemberStatusForChat(r124ChatB, appealTestUserID, "kicked")

	handleStart(bot, appealTestUserID, appealTestUserID, "用户")

	sent := lastSent(t, m)
	if !strings.Contains(sent["text"], "群B") || !strings.Contains(sent["text"], "封禁") {
		t.Fatalf("单群受限文案应点名群与限制类型: %q", sent["text"])
	}
	rows := keyboardCallbackData(t, sent)
	if len(rows) != 1 || len(rows[0]) != 2 || rows[0][0] != "yes" {
		t.Fatalf("单群受限应只给 1 个确认按钮（1 次点击）: %v", rows)
	}
	if !hasAppealOutcome(appealOutcomeActionAuto) {
		t.Fatal("单群受限应发出 action_auto 遥测")
	}

	// 1 次点击 → 入队并执行（mock 收到 unbanChatMember）。
	HandleCallback(bot, &tgbotapi.CallbackQuery{
		ID: "cb-r124-yes", Data: "yes",
		From:    &tgbotapi.User{ID: appealTestUserID, FirstName: "用户"},
		Message: &tgbotapi.Message{MessageID: 4001, Chat: &tgbotapi.Chat{ID: appealTestUserID, Type: "private"}},
	})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if m.statusIn(r124ChatB, appealTestUserID) != "kicked" {
			break
		}
		time.Sleep(10 * time.Millisecond) // 条件驱动等待（上限仅安全网）
	}
	if got := m.statusIn(r124ChatB, appealTestUserID); got == "kicked" {
		t.Fatalf("1 次点击应完成解封执行（mock 状态仍为 %s, calls=%v）", got, m.methods())
	}
}

// ② 多群受限 → 键盘只含受限群（且动作按群自动判定）。
func TestAppealStartMultiGroupListsOnlyRestricted(t *testing.T) {
	m, bot := setupR124(t)
	m.setMemberStatusForChat(r124ChatA, appealTestUserID, "restricted") // 禁言 → unmute
	m.setMemberStatusForChat(r124ChatB, appealTestUserID, "kicked")     // 封禁 → unban

	handleStart(bot, appealTestUserID, appealTestUserID, "用户")

	sent := lastSent(t, m)
	rows := keyboardCallbackData(t, sent)
	var data []string
	for _, r := range rows {
		data = append(data, r...)
	}
	wantA, wantB, wantC := "g_"+formatCID(r124ChatA), "g_"+formatCID(r124ChatB), "g_"+formatCID(r124ChatC)
	joined := strings.Join(data, ",")
	if !strings.Contains(joined, wantA) || !strings.Contains(joined, wantB) {
		t.Fatalf("多群受限应列出受限群 %s/%s: %v", wantA, wantB, data)
	}
	if strings.Contains(joined, wantC) {
		t.Fatalf("未受限的群 C 不应出现在键盘里: %v", data)
	}
	if !hasAppealOutcome(appealOutcomeGroupsListed) {
		t.Fatal("多群受限应发出 groups_listed 遥测")
	}

	// 选择群 A（禁言）→ 动作自动判定为 unmute，进入确认。
	HandleCallback(bot, &tgbotapi.CallbackQuery{
		ID: "cb-r124-gA", Data: wantA,
		From:    &tgbotapi.User{ID: appealTestUserID, FirstName: "用户"},
		Message: &tgbotapi.Message{MessageID: 4001, Chat: &tgbotapi.Chat{ID: appealTestUserID, Type: "private"}},
	})
	confirm := lastSent(t, m)
	if !strings.Contains(confirm["text"], "解除禁言") {
		t.Fatalf("选群后应按该群限制类型自动判定动作（禁言）: %q", confirm["text"])
	}
}

// ③ 未受限 → 明确文案 + **无键盘** + not_restricted 遥测。
func TestAppealStartNotRestrictedNoKeyboard(t *testing.T) {
	m, bot := setupR124(t)

	handleStart(bot, appealTestUserID, appealTestUserID, "用户")

	sent := lastSent(t, m)
	if !strings.Contains(sent["text"], "你当前没有被限制") {
		t.Fatalf("未受限应明确告知: %q", sent["text"])
	}
	if strings.TrimSpace(sent["reply_markup"]) != "" {
		t.Fatalf("未受限不得展示键盘: %q", sent["reply_markup"])
	}
	if !hasAppealOutcome(appealOutcomeNotRestricted) {
		t.Fatal("未受限应发出 not_restricted 遥测")
	}
	if getAppeal(appealTestUserID) != nil {
		t.Fatal("未受限不应留下申诉会话状态")
	}
}

// ④ 向后兼容：旧消息上的 act_* / g_<cid> 回调仍工作（完整 4 步流程可用）。
func TestAppealOldCallbacksStillWork(t *testing.T) {
	m, bot := setupR124(t)
	m.setMemberStatusForChat(r124ChatB, appealTestUserID, "kicked")

	cb := func(data string) {
		HandleCallback(bot, &tgbotapi.CallbackQuery{
			ID: "cb-r124-" + data, Data: data,
			From:    &tgbotapi.User{ID: appealTestUserID, FirstName: "用户"},
			Message: &tgbotapi.Message{MessageID: 4001, Chat: &tgbotapi.Chat{ID: appealTestUserID, Type: "private"}},
		})
	}

	// 旧入口：act_unban → 仍列出**全部**托管群（旧行为不变）。
	cb("act_unban")
	rows := keyboardCallbackData(t, lastSent(t, m))
	var data []string
	for _, r := range rows {
		data = append(data, r...)
	}
	joined := strings.Join(data, ",")
	for _, cid := range []int64{r124ChatA, r124ChatB, r124ChatC} {
		if !strings.Contains(joined, "g_"+formatCID(cid)) {
			t.Fatalf("旧流程 act_unban 应列出全部托管群（含 %d）: %v", cid, data)
		}
	}

	// 旧流程：g_<cid> → 确认键盘（动作来自 act_* 选择）。
	cb("g_" + formatCID(r124ChatB))
	if confirm := lastSent(t, m); !strings.Contains(confirm["text"], "解封") {
		t.Fatalf("旧流程选群后应进入解封确认: %q", confirm["text"])
	}

	// 旧流程：yes → 执行。
	cb("yes")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if m.statusIn(r124ChatB, appealTestUserID) != "kicked" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := m.statusIn(r124ChatB, appealTestUserID); got == "kicked" {
		t.Fatalf("旧流程 4 步仍应可完成解封（mock 状态 %s）", got)
	}
}

// ⑤ preAppealCheckWithReason 的判定与原因码不变（R124 未触碰该逻辑）。
func TestAppealPreCheckReasonsUnchanged(t *testing.T) {
	setupR124(t)

	// 1) 累计上限 → max_appeal_count（limit_reached）。
	for i := 0; i < MaxAppealCount; i++ {
		IncAppealCount(appealTestUserID)
	}
	if _, ok, reason := preAppealCheckWithReason(appealTestUserID); ok || reason != appealDenyMaxAppealCount {
		t.Fatalf("累计上限原因码应为 %s, got ok=%v reason=%s", appealDenyMaxAppealCount, ok, reason)
	}
	ResetForTest()

	// 2) 封禁冷却 → ban_cooldown。
	punish.SeedBanCooldownForTest(appealTestUserID, time.Now().Add(-time.Minute).Unix())
	if _, ok, reason := preAppealCheckWithReason(appealTestUserID); ok || reason != appealDenyBanCooldown {
		t.Fatalf("封禁冷却原因码应为 %s, got ok=%v reason=%s", appealDenyBanCooldown, ok, reason)
	}
	punish.ClearBanCooldownForTest(appealTestUserID)
	ResetForTest()

	// 3) 每日尝试上限 → daily_attempts（第 maxAttemptsPerDay+1 次）。
	reason := ""
	for i := 0; i <= maxAttemptsPerDay; i++ {
		_, ok, r := preAppealCheckWithReason(appealTestUserID)
		if !ok {
			reason = r
			break
		}
	}
	if reason != appealDenyDailyAttempts {
		t.Fatalf("每日次数上限原因码应为 %s, got %q", appealDenyDailyAttempts, reason)
	}
	ResetForTest()
}

// 未受限时的遥测 detail 不得含隐私（只允许固定原因码）。
func TestAppealFunnelTelemetryDetailsAreNonPrivate(t *testing.T) {
	_, bot := setupR124(t)
	handleStart(bot, appealTestUserID, appealTestUserID, "用户")
	for _, e := range appealEvents() {
		if e.Type != "appeal" {
			continue
		}
		switch e.Detail {
		case "start", "no_restriction", "multi_group", "single_group", "ok", "failed",
			"auto_disabled", "ban_cooldown", "daily_attempts", "queue_full",
			"max_appeal_count", "max_success_count":
		default:
			t.Fatalf("appeal 事件 detail 应为固定原因码，got %q (%+v)", e.Detail, e)
		}
	}
	_ = fmt.Sprint() // 保留 fmt 导入（诊断输出用）
}
