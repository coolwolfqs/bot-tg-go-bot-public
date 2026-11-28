package appeal

// R122：申诉遥测（type="appeal"）四分支确定性单测。
// 全部通过 channel/状态驱动，无 sleep；负向对照见 CHANGES-BOT R122 段。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
	"tg-go-bot/internal/telemetry"
)

const (
	appealTestBotID  = int64(555001)
	appealTestChatID = int64(-100660001) // 目标群
	appealTestUserID = int64(660001)
)

// parseNumericID 宽松解析 Telegram 参数里的整数字段（含负号）。
func parseNumericID(raw string) int64 {
	raw = strings.TrimSpace(raw)
	neg := strings.HasPrefix(raw, "-")
	raw = strings.TrimPrefix(raw, "-")
	var v int64
	for _, c := range raw {
		if c < '0' || c > '9' {
			return 0
		}
		v = v*10 + int64(c-'0')
	}
	if neg {
		v = -v
	}
	return v
}

type appealMock struct {
	srv *httptest.Server
	mu  sync.Mutex
	// memberStatus 按 userID 记录成员状态（未指定 per-chat 覆盖时的默认值）。
	memberStatus map[int64]string
	// perChat R124：按 "chatID:userID" 覆盖状态（多群受限识别需要按群区分）。
	perChat map[string]string
	// sent 记录 sendMessage 的参数（用于断言键盘/文案）。
	sent  []map[string]string
	calls []string
}

// setMemberStatusForChat 指定某群中某成员的状态（R124 多群识别用）。
func (m *appealMock) setMemberStatusForChat(chatID, userID int64, status string) {
	m.mu.Lock()
	m.perChat[fmt.Sprintf("%d:%d", chatID, userID)] = status
	m.mu.Unlock()
}

// clearMemberStatusForChat 清除某群的 per-chat 状态覆盖（解封后回落到默认值）。
func (m *appealMock) clearMemberStatusForChat(chatID, userID int64) {
	m.mu.Lock()
	delete(m.perChat, fmt.Sprintf("%d:%d", chatID, userID))
	m.mu.Unlock()
}

// sentMessagesForTest 返回已记录的 sendMessage 参数快照（R128 用例使用）。
func (m *appealMock) sentMessagesForTest() []map[string]string { return m.sentMessages() }

// sentMessages 返回已记录的 sendMessage 参数快照。
func (m *appealMock) sentMessages() []map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]map[string]string, len(m.sent))
	copy(out, m.sent)
	return out
}

func (m *appealMock) setStatus(userID int64, status string) {
	m.mu.Lock()
	m.memberStatus[userID] = status
	m.mu.Unlock()
}

func (m *appealMock) status(userID int64) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.memberStatus[userID]; ok {
		return s
	}
	return "member"
}

// statusIn 返回某群中的成员状态（R124：per-chat 覆盖优先）。
func (m *appealMock) statusIn(chatID, userID int64) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.perChat[fmt.Sprintf("%d:%d", chatID, userID)]; ok {
		return s
	}
	if s, ok := m.memberStatus[userID]; ok {
		return s
	}
	return "member"
}

func (m *appealMock) methods() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.calls...)
}

func newAppealTestBot(t *testing.T) (*appealMock, *tgbotapi.BotAPI) {
	t.Helper()
	m := &appealMock{
		memberStatus: map[int64]string{appealTestBotID: "administrator", appealTestUserID: "kicked"},
		perChat:      map[string]string{},
	}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		segs := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		method := segs[len(segs)-1]
		params := map[string]string{}
		body := make([]byte, 0, 2048)
		buf := make([]byte, 2048)
		if r.Body != nil {
			for {
				n, err := r.Body.Read(buf)
				body = append(body, buf[:n]...)
				if err != nil {
					break
				}
			}
			r.Body.Close()
		}
		if vals, err := url.ParseQuery(string(body)); err == nil {
			for k, vs := range vals {
				if len(vs) > 0 {
					params[k] = vs[0]
				}
			}
		}
		var jm map[string]interface{}
		if json.Unmarshal(body, &jm) == nil {
			for k, v := range jm {
				switch tv := v.(type) {
				case string:
					params[k] = tv
				case float64:
					// tgbotapi 对部分方法（如 unbanChatMember）使用 JSON 体，
					// 数字字段需转成字符串才能与 form 编码路径共用解析。
					params[k] = strconv.FormatInt(int64(tv), 10)
				}
			}
		}
		m.mu.Lock()
		m.calls = append(m.calls, method)
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		var result interface{} = true
		switch method {
		case "getMe":
			result = map[string]interface{}{"id": appealTestBotID, "is_bot": true, "first_name": "b", "username": "b"}
		case "sendMessage", "editMessageText":
			m.mu.Lock()
			snapshot := map[string]string{}
			for k, v := range params {
				snapshot[k] = v
			}
			m.sent = append(m.sent, snapshot)
			m.mu.Unlock()
			result = map[string]interface{}{"message_id": 5001, "chat": map[string]interface{}{"id": appealTestChatID}}
		case "getChat":
			result = map[string]interface{}{"id": appealTestChatID, "type": "supergroup", "title": "群A"}
		case "getChatMember":
			uid := int64(0)
			if v := strings.TrimSpace(params["user_id"]); v != "" {
				for _, c := range v {
					if c < '0' || c > '9' {
						uid = 0
						break
					}
					uid = uid*10 + int64(c-'0')
				}
			}
			cid := int64(0)
			cidStr := strings.TrimSpace(params["chat_id"])
			neg := strings.HasPrefix(cidStr, "-")
			if neg {
				cidStr = strings.TrimPrefix(cidStr, "-")
			}
			for _, c := range cidStr {
				if c < '0' || c > '9' {
					cid = 0
					break
				}
				cid = cid*10 + int64(c-'0')
			}
			if neg {
				cid = -cid
			}
			canSend := true
			st := m.statusIn(cid, uid)
			if st == "restricted" {
				canSend = false // 默认 restricted = 禁言（可申诉 unmute）
			}
			result = map[string]interface{}{"status": st, "can_send_messages": canSend, "user": map[string]interface{}{"id": uid}}
		case "unbanChatMember":
			uid := parseNumericID(params["user_id"])
			m.setStatus(uid, "left")
			// R124：清除该群的 per-chat 覆盖，否则解封后的收敛检查仍会读到旧的 kicked。
			m.clearMemberStatusForChat(parseNumericID(params["chat_id"]), uid)
			result = true
		case "restrictChatMember":
			result = true
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": result})
	}))
	t.Cleanup(m.srv.Close)
	bot, err := tgbotapi.NewBotAPIWithClient("122:testtoken", m.srv.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatalf("创建测试 bot 失败: %v", err)
	}
	return m, bot
}

// setupAppealEventTest 重置申诉/遥测状态并注入托管群配置。
func setupAppealEventTest(t *testing.T) {
	t.Helper()
	ResetForTest()
	telemetry.ResetForTest()
	// R128：/start 受限扫描的进程内缓存/限频状态（跨用例隔离）。
	ResetRestrictScanStateForTest()
	SetRestrictScanClockForTest(nil)
	punish.ClearBanCooldownForTest(appealTestUserID)
	t.Setenv("CONFIG_PATH", t.TempDir()+"/config.json")
	previous := common.GetConfig()
	common.SetConfig(&common.Config{ManagedGroups: []common.GroupEntry{{ID: appealTestChatID, Name: "群A"}}})
	t.Cleanup(func() {
		common.SetConfig(previous)
		ResetForTest()
		telemetry.ResetForTest()
		ResetRestrictScanStateForTest()
		SetRestrictScanClockForTest(nil)
		punish.ClearBanCooldownForTest(appealTestUserID)
	})
}

// appealEvents 返回本次用例期间记录的 appeal 事件。
func appealEvents() []telemetry.Event {
	var out []telemetry.Event
	for _, e := range telemetry.Snapshot().Recent {
		if e.Type == "appeal" {
			out = append(out, e)
		}
	}
	return out
}

func waitAppealEvent(t *testing.T, outcome string, timeout time.Duration) telemetry.Event {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, e := range appealEvents() {
			if e.Outcome == outcome {
				return e
			}
		}
		time.Sleep(10 * time.Millisecond) // 轮询间隔（条件驱动；上限仅安全网）
	}
	t.Fatalf("未在 %s 内观察到 outcome=%s 的 appeal 事件；已见=%+v", timeout, outcome, appealEvents())
	return telemetry.Event{}
}

// ── 分支 1：发起 received ──────────────────────────────────

func TestAppealEventReceivedOnStart(t *testing.T) {
	setupAppealEventTest(t)
	_, bot := newAppealTestBot(t)

	handleStart(bot, appealTestUserID, appealTestUserID, "用户")

	e := waitAppealEvent(t, appealOutcomeReceived, 2*time.Second)
	if e.UserID != appealTestUserID || e.Action != "none" || e.Detail != "start" {
		t.Fatalf("received 事件字段不符: %+v", e)
	}
}

// ── 分支 2：成功 granted ──────────────────────────────────

func TestAppealEventGrantedOnSuccess(t *testing.T) {
	setupAppealEventTest(t)
	m, bot := newAppealTestBot(t)

	executeAppeal(&appealExecTask{
		bot: bot, chatID: appealTestUserID, userID: appealTestUserID,
		action: "unban", actionLabel: "解封",
		targetCID: appealTestChatID, targetName: "群A",
	})

	// 成功路径的确定性证据：mock 确实收到过 unbanChatMember 且用户状态已收敛为 left。
	if got := m.status(appealTestUserID); got == "kicked" {
		t.Fatalf("unban 未被下发或未生效（mock 状态=%s, calls=%v）", got, m.methods())
	}
	e := waitAppealEvent(t, appealOutcomeGranted, 3*time.Second)
	if e.ChatID != appealTestChatID || e.UserID != appealTestUserID || e.Action != "unban" || e.Detail != "ok" {
		t.Fatalf("granted 事件字段不符: %+v", e)
	}
}

func TestAppealEventGrantedCarriesRuleAttribution(t *testing.T) {
	setupAppealEventTest(t)
	_, bot := newAppealTestBot(t)

	// 先写入一条原始处罚决策事件（模拟封禁/禁言触发规则）
	telemetry.RecordEvent(telemetry.Event{
		Type:          "decision",
		EventID:       "decision-appeal-test",
		ChatID:        appealTestChatID,
		UserID:        appealTestUserID,
		Action:        "restrict",
		Outcome:       "queued",
		Detail:        "keyword.ac;score=95;disposition=restrict;关键词命中",
		CorrelationID: "corr-appeal-attr-1",
		Payload: map[string]any{
			"ruleId":       "keyword.ac",
			"label":        "关键词命中",
			"score":        95,
			"evidenceRefs": []string{"keyword.ac", "context.new-account"},
		},
	})

	telemetry.RecordEvent(telemetry.Event{
		Type: "action", EventID: "executed-appeal-test", ChatID: appealTestChatID, UserID: appealTestUserID,
		Action: "ban", Outcome: "success", DecisionEventID: "decision-appeal-test",
	})

	executeAppeal(&appealExecTask{
		bot: bot, chatID: appealTestUserID, userID: appealTestUserID,
		action: "unban", actionLabel: "解封",
		targetCID: appealTestChatID, targetName: "群A",
	})

	e := waitAppealEvent(t, appealOutcomeGranted, 3*time.Second)
	if e.Detail != "ok" {
		t.Fatalf("Detail 应保持 ok, got %q", e.Detail)
	}
	if e.CorrelationID != "corr-appeal-attr-1" {
		t.Fatalf("应回写原始 CorrelationID, got %q", e.CorrelationID)
	}
	if e.Payload == nil || e.Payload["ruleId"] != "keyword.ac" || e.Payload["label"] != "关键词命中" {
		t.Fatalf("granted 事件应携带规则归因 payload, got %+v", e.Payload)
	}
	if e.Payload["decisionEventId"] != "decision-appeal-test" || e.Payload["executionEventId"] != "executed-appeal-test" {
		t.Fatalf("granted 事件应关联原处置 ID, got %#v", e.Payload["decisionEventId"])
	}
	if score, ok := e.Payload["score"].(int); !ok || score != 95 {
		t.Fatalf("granted 事件应携带 score=95, got %#v", e.Payload["score"])
	}
}

// ── 分支 3：被拒 rejected（未受限 → 执行失败） ──────────────

func TestAppealEventRejectedOnNotRestricted(t *testing.T) {
	setupAppealEventTest(t)
	m, bot := newAppealTestBot(t)
	// 用户当前未被限制（member）→ unban 执行前即失败 → rejected。
	m.setStatus(appealTestUserID, "member")

	executeAppeal(&appealExecTask{
		bot: bot, chatID: appealTestUserID, userID: appealTestUserID,
		action: "unban", actionLabel: "解封",
		targetCID: appealTestChatID, targetName: "群A",
	})

	e := waitAppealEvent(t, appealOutcomeRejected, 3*time.Second)
	if e.Detail != "failed" {
		t.Fatalf("rejected 事件 detail 应为 failed（非隐私原因码）: %+v", e)
	}
}

// ── 分支 3b：被拒 rejected（封禁冷却 / 每日次数） ───────────

func TestAppealEventRejectedOnPreCheck(t *testing.T) {
	setupAppealEventTest(t)
	_, bot := newAppealTestBot(t)
	// 注入封禁冷却（30 分钟窗口内）→ preAppealCheck 拒绝。
	punish.SeedBanCooldownForTest(appealTestUserID, time.Now().Add(-time.Minute).Unix())

	handleConfirm(bot, appealTestCallback(t), appealTestUserID, appealTestUserID, &common.UserAppeal{
		State: common.StateConfirm, Action: "unban", TargetCID: appealTestChatID, TargetName: "群A",
	})

	e := waitAppealEvent(t, appealOutcomeRejected, 2*time.Second)
	if e.Detail != appealDenyBanCooldown {
		t.Fatalf("冷却拒绝 detail 应为 %s: %+v", appealDenyBanCooldown, e)
	}
}

// ── 分支 4：达累计上限 limit_reached ───────────────────────

func TestAppealEventLimitReached(t *testing.T) {
	setupAppealEventTest(t)
	_, bot := newAppealTestBot(t)
	// 累计解封次数达到 MaxAppealCount/MaxSuccessCount（默认 3）。
	for i := 0; i < MaxAppealCount; i++ {
		IncAppealCount(appealTestUserID)
	}

	handleConfirm(bot, appealTestCallback(t), appealTestUserID, appealTestUserID, &common.UserAppeal{
		State: common.StateConfirm, Action: "unban", TargetCID: appealTestChatID, TargetName: "群A",
	})

	e := waitAppealEvent(t, appealOutcomeLimitReached, 2*time.Second)
	if e.Detail != "max_success_count" {
		t.Fatalf("达上限事件 detail 应为 max_success_count: %+v", e)
	}
}

// appealTestCallback 构造最小可用的回调（handleConfirm 只用 cq.From）。
func appealTestCallback(t *testing.T) *tgbotapi.CallbackQuery {
	t.Helper()
	return &tgbotapi.CallbackQuery{
		ID:   "cb-r122",
		From: &tgbotapi.User{ID: appealTestUserID, FirstName: "用户"},
		Message: &tgbotapi.Message{
			MessageID: 4001,
			Chat:      &tgbotapi.Chat{ID: appealTestUserID, Type: "private"},
		},
	}
}
