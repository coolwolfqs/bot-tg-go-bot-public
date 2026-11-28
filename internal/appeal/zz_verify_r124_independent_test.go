package appeal

// R124 独立验证（sub-agent r124-sub）——不依赖实现者测试夹具的自建 mock 与断言。
//
// 覆盖：
//  1. 单群受限 → /start 直接确认态 + 1 次点击走完 executeAppeal（解封/解禁两种动作）
//  2. 多群受限 → 键盘只含受限群；选群后动作按该群自动判定
//  3. 未受限 → 明确告知 + 无键盘 + not_restricted + 无残留会话
//  4. 判据同源 → "识别时受限、执行时状态已变"的竞态在执行侧被正确拒绝且文案不变
//  5. 向后兼容 → 旧 act_unban / act_unmute / g_<cid> 回调仍走通（旧路径仍列全部托管群）
//  6. precheck → 三个原因码/文案/顺序不变（差分对拍另见 zz_verify_r124_precheck_dump_test.go）
//  7. 遥测 → not_restricted / groups_listed / action_auto 字段正确且 detail 无隐私
//
// 全部断言基于 mock 收到的 Bot API 参数与 telemetry 事件；执行侧仅在"条件等待"里
// 使用短轮询（上限 5s），失败路径均先观察到目标消息再断言"没有下发操作"。
//
// 本文件仅测试，不改产品代码。

import (
	"encoding/json"
	"fmt"
	"io"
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
	zzvBotID  = int64(990001)
	zzvUserA  = int64(881001)
	zzvUserB  = int64(881002)
	zzvUserC  = int64(881003)
	zzvUserD  = int64(881004)
	zzvUserE  = int64(881005)
	zzvUserF  = int64(881006)
	zzvUserG  = int64(881007)
	zzvUserH  = int64(881008)
	zzvUserI  = int64(881009)
	zzvUserJ  = int64(881010)
	zzvUserK  = int64(881011)
	zzvGroupA = int64(-100881001)
	zzvGroupB = int64(-100881002)
	zzvGroupC = int64(-100881003)
	zzvNameA  = "验证群甲"
	zzvNameB  = "验证群乙"
	zzvNameC  = "验证群丙"
)

// ── 自建 mock Telegram API ────────────────────────────────

type zzvMember struct {
	Status          string
	CanSendMessages bool
}

type zzvCall struct {
	Method string
	Params map[string]string
}

type zzvMock struct {
	mu       sync.Mutex
	srv      *httptest.Server
	members  map[string]zzvMember
	failGet  map[string]bool // chat:user → getChatMember 返回错误
	failAll  bool
	calls    []zzvCall
	sent     []map[string]string
	nextMsg  int
	failDesc string
}

func zzvKey(chatID, userID int64) string {
	return strconv.FormatInt(chatID, 10) + ":" + strconv.FormatInt(userID, 10)
}

func zzvFmtParam(v interface{}) string {
	switch n := v.(type) {
	case float64:
		if n == float64(int64(n)) {
			return strconv.FormatInt(int64(n), 10)
		}
		return strconv.FormatFloat(n, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(n)
	case string:
		return n
	case map[string]interface{}, []interface{}:
		b, _ := json.Marshal(n)
		return string(b)
	default:
		return fmt.Sprintf("%v", v)
	}
}

func zzvCopyParams(p map[string]string) map[string]string {
	out := make(map[string]string, len(p))
	for k, v := range p {
		out[k] = v
	}
	return out
}

func zzvNewBot(t *testing.T) (*zzvMock, *tgbotapi.BotAPI) {
	t.Helper()
	m := &zzvMock{
		members:  map[string]zzvMember{},
		failGet:  map[string]bool{},
		failDesc: "Bad Request: CHAT_ADMIN_REQUIRED",
	}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		segs := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		method := segs[len(segs)-1]
		params := map[string]string{}
		for k, vs := range r.URL.Query() {
			if len(vs) > 0 {
				params[k] = vs[0]
			}
		}
		body, _ := io.ReadAll(r.Body)
		if len(body) > 0 {
			var jm map[string]interface{}
			if err := json.Unmarshal(body, &jm); err == nil {
				for k, v := range jm {
					params[k] = zzvFmtParam(v)
				}
			} else if vals, err := url.ParseQuery(string(body)); err == nil {
				for k, vs := range vals {
					if len(vs) > 0 {
						params[k] = vs[0]
					}
				}
			}
		}

		m.mu.Lock()
		m.calls = append(m.calls, zzvCall{Method: method, Params: zzvCopyParams(params)})
		m.nextMsg++
		msgID := m.nextMsg
		if method == "sendMessage" || method == "editMessageText" {
			m.sent = append(m.sent, zzvCopyParams(params))
		}
		var (
			ok     = true
			desc   string
			result interface{} = true
		)
		switch method {
		case "getMe":
			result = map[string]interface{}{"id": zzvBotID, "is_bot": true, "first_name": "bot", "username": "bot"}
		case "getChat":
			result = map[string]interface{}{"id": parseZZVInt(params["chat_id"]), "type": "supergroup"}
		case "getChatMember":
			uid := parseZZVInt(params["user_id"])
			cid := parseZZVInt(params["chat_id"])
			key := zzvKey(cid, uid)
			if m.failAll || m.failGet[key] {
				ok = false
				desc = m.failDesc
			} else {
				mem := m.memberLocked(cid, uid)
				res := map[string]interface{}{
					"status": mem.Status,
					"user":   map[string]interface{}{"id": uid, "first_name": "u"},
				}
				if mem.Status == "restricted" {
					res["can_send_messages"] = mem.CanSendMessages
				}
				result = res
			}
		case "unbanChatMember":
			uid := parseZZVInt(params["user_id"])
			cid := parseZZVInt(params["chat_id"])
			m.members[zzvKey(cid, uid)] = zzvMember{Status: "left", CanSendMessages: true}
			result = true
		case "restrictChatMember":
			uid := parseZZVInt(params["user_id"])
			cid := parseZZVInt(params["chat_id"])
			canSend := false
			var perms map[string]bool
			if json.Unmarshal([]byte(params["permissions"]), &perms) == nil {
				canSend = perms["can_send_messages"]
			}
			if canSend {
				m.members[zzvKey(cid, uid)] = zzvMember{Status: "member", CanSendMessages: true}
			} else {
				m.members[zzvKey(cid, uid)] = zzvMember{Status: "restricted", CanSendMessages: false}
			}
			result = true
		case "sendMessage", "editMessageText":
			result = map[string]interface{}{"message_id": msgID, "chat": map[string]interface{}{"id": parseZZVInt(params["chat_id"])}}
		}
		m.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if !ok {
			json.NewEncoder(w).Encode(map[string]interface{}{"ok": false, "error_code": 400, "description": desc})
			return
		}
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": result})
	}))
	t.Cleanup(m.srv.Close)
	bot, err := tgbotapi.NewBotAPIWithClient("999:verifytoken", m.srv.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatalf("创建验证 bot 失败: %v", err)
	}
	return m, bot
}

func parseZZVInt(s string) int64 {
	n, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return n
}

func (m *zzvMock) memberLocked(chatID, userID int64) zzvMember {
	if mem, ok := m.members[zzvKey(chatID, userID)]; ok {
		if mem.Status == "" {
			mem.Status = "member"
		}
		return mem
	}
	return zzvMember{Status: "member", CanSendMessages: true}
}

func (m *zzvMock) setMember(chatID, userID int64, status string, canSendMessages bool) {
	m.mu.Lock()
	m.members[zzvKey(chatID, userID)] = zzvMember{Status: status, CanSendMessages: canSendMessages}
	m.mu.Unlock()
}

func (m *zzvMock) setGetMemberFailure(chatID, userID int64, fail bool) {
	m.mu.Lock()
	m.failGet[zzvKey(chatID, userID)] = fail
	m.mu.Unlock()
}

func (m *zzvMock) setAllGetMemberFailures(fail bool) {
	m.mu.Lock()
	m.failAll = fail
	m.mu.Unlock()
}

func (m *zzvMock) statusIn(chatID, userID int64) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.memberLocked(chatID, userID).Status
}

func (m *zzvMock) callsOf(method string) []zzvCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []zzvCall
	for _, c := range m.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

// callsOfChat 返回指定方法且 chat_id 匹配的调用。
func (m *zzvMock) callsOfChat(method string, chatID int64) []zzvCall {
	var out []zzvCall
	for _, c := range m.callsOf(method) {
		if parseZZVInt(c.Params["chat_id"]) == chatID {
			out = append(out, c)
		}
	}
	return out
}

func (m *zzvMock) sentMessages() []map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]map[string]string, len(m.sent))
	copy(out, m.sent)
	return out
}

// ── 夹具 ──────────────────────────────────────────────────

func zzvSetup(t *testing.T) (*zzvMock, *tgbotapi.BotAPI) {
	t.Helper()
	t.Setenv("CONFIG_PATH", t.TempDir()+"/config.json")
	telemetry.ResetForTest()
	punish.ResetBanCooldownsForTest()
	punish.ResetAutomaticBansForTest()
	ResetForTest()
	prev := common.GetConfig()
	common.SetConfig(&common.Config{ManagedGroups: []common.GroupEntry{
		{ID: zzvGroupA, Name: zzvNameA},
		{ID: zzvGroupB, Name: zzvNameB},
		{ID: zzvGroupC, Name: zzvNameC},
	}})
	t.Cleanup(func() {
		common.SetConfig(prev)
		ResetForTest()
		telemetry.ResetForTest()
		punish.ResetBanCooldownsForTest()
	})
	m, bot := zzvNewBot(t)
	for _, g := range []int64{zzvGroupA, zzvGroupB, zzvGroupC} {
		m.setMember(g, zzvBotID, "administrator", true)
	}
	return m, bot
}

// zzvStart 走真实入口 HandlePrivateMessage（私聊 chatID == userID）。
func zzvStart(bot *tgbotapi.BotAPI, uid int64, firstName string) {
	HandlePrivateMessage(bot, &tgbotapi.Message{
		MessageID: 100,
		From:      &tgbotapi.User{ID: uid, FirstName: firstName},
		Chat:      &tgbotapi.Chat{ID: uid, Type: "private"},
		Text:      "/start",
	})
}

func zzvClick(bot *tgbotapi.BotAPI, uid int64, data string, msgID int) {
	HandleCallback(bot, &tgbotapi.CallbackQuery{
		ID:   "cb-" + data,
		Data: data,
		From: &tgbotapi.User{ID: uid, FirstName: "验证用户", UserName: "zzv_verify"},
		Message: &tgbotapi.Message{
			MessageID: msgID,
			Chat:      &tgbotapi.Chat{ID: uid, Type: "private"},
		},
	})
}

func zzvLastSent(t *testing.T, m *zzvMock) map[string]string {
	t.Helper()
	msgs := m.sentMessages()
	if len(msgs) == 0 {
		t.Fatal("未捕获到任何 sendMessage/editMessageText 调用")
	}
	return msgs[len(msgs)-1]
}

type zzvBtn struct {
	Text string
	Data string
}

func zzvKeyboard(t *testing.T, sent map[string]string) [][]zzvBtn {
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
	out := make([][]zzvBtn, 0, len(kb.InlineKeyboard))
	for _, row := range kb.InlineKeyboard {
		var r []zzvBtn
		for _, b := range row {
			r = append(r, zzvBtn{Text: b.Text, Data: b.CallbackData})
		}
		out = append(out, r)
	}
	return out
}

func zzvFlatButtons(rows [][]zzvBtn) []zzvBtn {
	var out []zzvBtn
	for _, r := range rows {
		out = append(out, r...)
	}
	return out
}

func zzvHasButton(t *testing.T, rows [][]zzvBtn, data string) bool {
	for _, b := range zzvFlatButtons(rows) {
		if b.Data == data {
			return true
		}
	}
	return false
}

func zzvWaitMessage(t *testing.T, m *zzvMock, substr string, timeout time.Duration) map[string]string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for i := len(m.sentMessages()) - 1; i >= 0; i-- {
			msgs := m.sentMessages()
			if strings.Contains(msgs[i]["text"], substr) {
				return msgs[i]
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	msgs := m.sentMessages()
	var texts []string
	for _, s := range msgs {
		texts = append(texts, s["text"])
	}
	t.Fatalf("未在 %s 内观察到包含 %q 的消息；已发送=%q", timeout, substr, texts)
	return nil
}

func zzvWaitStatusChange(t *testing.T, m *zzvMock, chatID, userID int64, from string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if m.statusIn(chatID, userID) != from {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待群 %d 用户 %d 状态离开 %q 超时（当前 %q, calls=%v）",
		chatID, userID, from, m.statusIn(chatID, userID), m.callsOf("getChatMember"))
}

func zzvAppealEvents() []telemetry.Event {
	var out []telemetry.Event
	for _, e := range telemetry.Snapshot().Recent {
		if e.Type == "appeal" {
			out = append(out, e)
		}
	}
	return out
}

func zzvEventsByOutcome(outcome string) []telemetry.Event {
	var out []telemetry.Event
	for _, e := range zzvAppealEvents() {
		if e.Outcome == outcome {
			out = append(out, e)
		}
	}
	return out
}

// zzvEventsForUser 只保留归属本用例用户的事件。telemetry 环形缓冲是进程级的，
// 而上一个用例留下的后台处理（action worker / release 退避重试）可能在本用例
// telemetry.ResetForTest() 之后才补写事件；直接对全量缓冲做精确计数或逐条
// 归属断言就会按调度时序随机失败（CI 上 TestZZR124NotRestricted 已实测到）。
func zzvEventsForUser(events []telemetry.Event, uid int64) []telemetry.Event {
	var out []telemetry.Event
	for _, e := range events {
		if e.UserID == uid {
			out = append(out, e)
		}
	}
	return out
}

func zzvEventCount(events []telemetry.Event, outcome string) int {
	n := 0
	for _, e := range events {
		if e.Outcome == outcome {
			n++
		}
	}
	return n
}

// ① 单群受限（封禁）→ /start 即确认态，1 次点击完成 executeAppeal。
func TestZZR124SingleGroupUnbanOneClick(t *testing.T) {
	m, bot := zzvSetup(t)
	uid := zzvUserA
	m.setMember(zzvGroupB, uid, "kicked", false)

	zzvStart(bot, uid, "张三")

	sent := zzvLastSent(t, m)
	if !strings.Contains(sent["text"], zzvNameB) || !strings.Contains(sent["text"], "封禁") {
		t.Fatalf("单群封禁文案应点名群与限制类型，got %q", sent["text"])
	}
	if !strings.Contains(sent["text"], "点击下方按钮") {
		t.Fatalf("单群受限应提示可直接确认，got %q", sent["text"])
	}
	rows := zzvKeyboard(t, sent)
	if len(rows) != 1 || len(rows[0]) != 2 {
		t.Fatalf("单群受限应给出确认行（确认+取消），got %+v", rows)
	}
	if rows[0][0].Data != "yes" || rows[0][1].Data != "cancel" {
		t.Fatalf("确认键盘应为 yes/cancel，got %+v", rows)
	}
	// 无需再点 act_/g_：状态必须已经直接进入确认态（群+动作自动判定）。
	st := getAppeal(uid)
	if st == nil || st.State != common.StateConfirm || st.Action != "unban" ||
		st.TargetCID != zzvGroupB || st.TargetName != zzvNameB {
		t.Fatalf("单群受限应直接进入确认态（群/动作自动判定），got %+v", st)
	}
	auto := zzvEventsByOutcome(appealOutcomeActionAuto)
	if len(auto) != 1 || auto[0].Action != "unban" || auto[0].Detail != "single_group" {
		t.Fatalf("单群受限应发出 action_auto/unban/single_group，got %+v", auto)
	}

	// 1 次点击 → 入队 → executeAppeal → 收敛 → 成功回执。
	zzvClick(bot, uid, "yes", 4001)
	zzvWaitStatusChange(t, m, zzvGroupB, uid, "kicked", 5*time.Second)
	zzvWaitMessage(t, m, "解封成功", 3*time.Second)

	unbans := m.callsOfChat("unbanChatMember", zzvGroupB)
	if len(unbans) == 0 {
		t.Fatal("确认后应真正下发 unbanChatMember 到群 B")
	}
	if got := unbans[0].Params["user_id"]; got != strconv.FormatInt(uid, 10) {
		t.Fatalf("unbanChatMember user_id 应为 %d，got %q", uid, got)
	}
	if n := len(m.callsOfChat("restrictChatMember", zzvGroupB)); n != 0 {
		t.Fatalf("解封路径不应下发 restrictChatMember，got %d 次", n)
	}
}

// ①b 单群受限（禁言）→ 动作自动判定为 unmute，1 次点击完成解禁。
func TestZZR124SingleGroupUnmuteOneClick(t *testing.T) {
	m, bot := zzvSetup(t)
	uid := zzvUserB
	m.setMember(zzvGroupA, uid, "restricted", false)

	zzvStart(bot, uid, "李四")

	sent := zzvLastSent(t, m)
	if !strings.Contains(sent["text"], zzvNameA) || !strings.Contains(sent["text"], "禁言") {
		t.Fatalf("单群禁言文案应点名群与限制类型，got %q", sent["text"])
	}
	st := getAppeal(uid)
	if st == nil || st.State != common.StateConfirm || st.Action != "unmute" || st.TargetCID != zzvGroupA {
		t.Fatalf("禁言应自动判定为 unmute，got %+v", st)
	}
	if e := zzvEventsByOutcome(appealOutcomeActionAuto); len(e) != 1 || e[0].Action != "unmute" {
		t.Fatalf("禁言单群应发出 action_auto/unmute，got %+v", e)
	}

	zzvClick(bot, uid, "yes", 4002)
	zzvWaitStatusChange(t, m, zzvGroupA, uid, "restricted", 5*time.Second)
	zzvWaitMessage(t, m, "解除禁言成功", 3*time.Second)

	restricts := m.callsOfChat("restrictChatMember", zzvGroupA)
	if len(restricts) == 0 {
		t.Fatal("确认后应真正下发 restrictChatMember 到群 A")
	}
	var perms map[string]bool
	if err := json.Unmarshal([]byte(restricts[0].Params["permissions"]), &perms); err != nil {
		t.Fatalf("restrictChatMember permissions 解析失败: %v (%q)", err, restricts[0].Params["permissions"])
	}
	if !perms["can_send_messages"] {
		t.Fatalf("解除禁言必须下发 can_send_messages=true，got %v", perms)
	}
	if n := len(m.callsOfChat("unbanChatMember", zzvGroupA)); n != 0 {
		t.Fatalf("解禁路径不应下发 unbanChatMember，got %d 次", n)
	}
}

// ② 多群受限 → 键盘只含受限群（未受限群不得出现）。
func TestZZR124MultiGroupKeyboardOnlyRestricted(t *testing.T) {
	m, bot := zzvSetup(t)
	uid := zzvUserC
	m.setMember(zzvGroupA, uid, "restricted", false) // 禁言
	m.setMember(zzvGroupB, uid, "kicked", false)     // 封禁
	// 群 C 未受限（member）

	zzvStart(bot, uid, "王五")

	sent := zzvLastSent(t, m)
	if !strings.Contains(sent["text"], "2 个群") {
		t.Fatalf("多群受限文案应报告 2 个受限群，got %q", sent["text"])
	}
	rows := zzvKeyboard(t, sent)
	buttons := zzvFlatButtons(rows)
	if len(buttons) != 3 { // A + B + 取消
		t.Fatalf("键盘应只有 2 个受限群 + 取消，got %+v", buttons)
	}
	wantA := "g_" + formatCID(zzvGroupA)
	wantB := "g_" + formatCID(zzvGroupB)
	wantC := "g_" + formatCID(zzvGroupC)
	if !zzvHasButton(t, rows, wantA) || !zzvHasButton(t, rows, wantB) {
		t.Fatalf("键盘应列出受限群 A/B，got %+v", buttons)
	}
	if zzvHasButton(t, rows, wantC) {
		t.Fatalf("未受限的群 C 不得出现在键盘中，got %+v", buttons)
	}
	// 标签应标注限制类型
	for _, b := range buttons {
		if b.Data == wantA && !strings.Contains(b.Text, "禁言") {
			t.Fatalf("群 A 按钮应标注禁言，got %q", b.Text)
		}
		if b.Data == wantB && !strings.Contains(b.Text, "封禁") {
			t.Fatalf("群 B 按钮应标注封禁，got %q", b.Text)
		}
	}
	st := getAppeal(uid)
	if st == nil || st.State != common.StateGroup || st.Action != "" {
		t.Fatalf("多群路径应处于选群态且尚未定动作，got %+v", st)
	}
	if st.RestrictedActions[zzvGroupA] != "unmute" || st.RestrictedActions[zzvGroupB] != "unban" {
		t.Fatalf("RestrictedActions 应记录每群动作，got %+v", st.RestrictedActions)
	}
	if _, ok := st.RestrictedActions[zzvGroupC]; ok {
		t.Fatalf("未受限群 C 不应出现在 RestrictedActions，got %+v", st.RestrictedActions)
	}
	if e := zzvEventsByOutcome(appealOutcomeGroupsListed); len(e) != 1 || e[0].Action != "none" || e[0].Detail != "multi_group" {
		t.Fatalf("多群路径应发出 groups_listed/none/multi_group，got %+v", e)
	}

	// 构造回调点击未受限的群 C：动作无法补齐 → 不得进入确认态，也不得写入 TargetCID。
	zzvClick(bot, uid, wantC, 4003)
	zzvWaitMessage(t, m, "会话已过期", 2*time.Second)
	if st := getAppeal(uid); st == nil || st.State == common.StateConfirm {
		t.Fatalf("点击未受限群不得进入确认态，got %+v", st)
	}
}

// ②b 多群选群后动作按该群自动判定：A 禁言→unmute，B 封禁→unban，且各自执行成功。
func TestZZR124MultiGroupActionAutoPerGroup(t *testing.T) {
	t.Run("禁言群→unmute", func(t *testing.T) {
		m, bot := zzvSetup(t)
		uid := zzvUserD
		m.setMember(zzvGroupA, uid, "restricted", false)
		m.setMember(zzvGroupB, uid, "kicked", false)
		zzvStart(bot, uid, "赵六")
		zzvClick(bot, uid, "g_"+formatCID(zzvGroupA), 4010)
		edit := zzvLastSent(t, m)
		if !strings.Contains(edit["text"], "解除禁言") || !strings.Contains(edit["text"], zzvNameA) {
			t.Fatalf("选禁言群后确认页应显示解除禁言/群名，got %q", edit["text"])
		}
		st := getAppeal(uid)
		if st == nil || st.State != common.StateConfirm || st.Action != "unmute" || st.TargetCID != zzvGroupA {
			t.Fatalf("选群后动作应自动判定 unmute，got %+v", st)
		}
		zzvClick(bot, uid, "yes", 4011)
		zzvWaitStatusChange(t, m, zzvGroupA, uid, "restricted", 5*time.Second)
		if len(m.callsOfChat("restrictChatMember", zzvGroupA)) == 0 {
			t.Fatal("应真正下发 restrictChatMember 到群 A")
		}
		if len(m.callsOfChat("unbanChatMember", zzvGroupA)) != 0 {
			t.Fatal("禁言群不应下发 unbanChatMember")
		}
	})
	t.Run("封禁群→unban", func(t *testing.T) {
		m, bot := zzvSetup(t)
		uid := zzvUserE
		m.setMember(zzvGroupA, uid, "restricted", false)
		m.setMember(zzvGroupB, uid, "kicked", false)
		zzvStart(bot, uid, "钱七")
		zzvClick(bot, uid, "g_"+formatCID(zzvGroupB), 4020)
		edit := zzvLastSent(t, m)
		if !strings.Contains(edit["text"], "解封") || !strings.Contains(edit["text"], zzvNameB) {
			t.Fatalf("选封禁群后确认页应显示解封/群名，got %q", edit["text"])
		}
		st := getAppeal(uid)
		if st == nil || st.State != common.StateConfirm || st.Action != "unban" || st.TargetCID != zzvGroupB {
			t.Fatalf("选群后动作应自动判定 unban，got %+v", st)
		}
		zzvClick(bot, uid, "yes", 4021)
		zzvWaitStatusChange(t, m, zzvGroupB, uid, "kicked", 5*time.Second)
		if len(m.callsOfChat("unbanChatMember", zzvGroupB)) == 0 {
			t.Fatal("应真正下发 unbanChatMember 到群 B")
		}
		if len(m.callsOfChat("restrictChatMember", zzvGroupB)) != 0 {
			t.Fatal("封禁群不应下发 restrictChatMember")
		}
	})
}

// ③ 未受限 → 明确告知 + 无键盘 + not_restricted + 无残留会话（旧 yes/g_ 回调不再进入流程）。
func TestZZR124NotRestrictedNoKeyboardNoState(t *testing.T) {
	m, bot := zzvSetup(t)
	uid := zzvUserF
	// 三个群都是 member

	zzvStart(bot, uid, "孙八")

	sent := zzvLastSent(t, m)
	if !strings.Contains(sent["text"], "你当前没有被限制") || !strings.Contains(sent["text"], "无需申诉") {
		t.Fatalf("未受限应明确告知，got %q", sent["text"])
	}
	if strings.TrimSpace(sent["reply_markup"]) != "" {
		t.Fatalf("未受限不得展示键盘，got %q", sent["reply_markup"])
	}
	if getAppeal(uid) != nil {
		t.Fatalf("未受限不得留下会话状态，got %+v", getAppeal(uid))
	}
	events := zzvEventsForUser(zzvAppealEvents(), uid)
	if n := zzvEventCount(events, appealOutcomeNotRestricted); n != 1 {
		t.Fatalf("应发出 1 条 not_restricted，got %d (%+v)", n, events)
	}
	for _, e := range events {
		if e.UserID != uid || e.ChatID != uid {
			t.Fatalf("事件归属字段应为私聊 user/chat=%d，got %+v", uid, e)
		}
	}

	// 旧消息上的 yes / g_<cid> 点击：无会话状态 → 只提示过期，不进入流程、不重建状态。
	zzvClick(bot, uid, "yes", 4100)
	zzvWaitMessage(t, m, "对话已过期", 2*time.Second)
	zzvClick(bot, uid, "g_"+formatCID(zzvGroupB), 4101)
	zzvWaitMessage(t, m, "会话已过期", 2*time.Second)
	if getAppeal(uid) != nil {
		t.Fatalf("过期回调不得重建会话状态，got %+v", getAppeal(uid))
	}
	if len(m.callsOf("unbanChatMember")) != 0 || len(m.callsOf("restrictChatMember")) != 0 {
		t.Fatal("未受限用户点击旧回调不得触发任何解封/解禁操作")
	}
}

// ③b 未受限的新 /start 必须清掉先前的进行中会话（避免残留确认态）。
func TestZZR124NotRestrictedClearsPriorSession(t *testing.T) {
	m, bot := zzvSetup(t)
	uid := zzvUserG
	m.setMember(zzvGroupB, uid, "kicked", false)
	zzvStart(bot, uid, "周九")
	if st := getAppeal(uid); st == nil || st.State != common.StateConfirm {
		t.Fatalf("前置条件：应先进入确认态，got %+v", st)
	}
	// 限制在两次 /start 之间被解除。
	m.setMember(zzvGroupB, uid, "member", true)
	zzvStart(bot, uid, "周九")
	if !strings.Contains(zzvLastSent(t, m)["text"], "你当前没有被限制") {
		t.Fatalf("解除限制后 /start 应告知未受限，got %q", zzvLastSent(t, m)["text"])
	}
	if st := getAppeal(uid); st != nil {
		t.Fatalf("未受限路径必须清理旧会话，got %+v", st)
	}
}

// ④ 判据同源竞态：识别为禁言、点击确认时已变为封禁 → 执行侧拒绝且文案不变。
func TestZZR124RaceDetectedUnmuteThenBanned(t *testing.T) {
	m, bot := zzvSetup(t)
	uid := zzvUserH
	m.setMember(zzvGroupA, uid, "restricted", false)
	zzvStart(bot, uid, "吴十")
	if st := getAppeal(uid); st == nil || st.Action != "unmute" {
		t.Fatalf("前置条件：应自动判定 unmute，got %+v", st)
	}
	// 识别之后、确认之前：用户被改判为封禁。
	m.setMember(zzvGroupA, uid, "kicked", false)
	zzvClick(bot, uid, "yes", 4200)
	want := fmt.Sprintf("❌ 你在「%s」当前不是可自动解除的禁言状态（当前: kicked）。", zzvNameA)
	zzvWaitMessage(t, m, want, 5*time.Second)
	if len(m.callsOfChat("restrictChatMember", zzvGroupA)) != 0 {
		t.Fatal("竞态下不得下发 restrictChatMember")
	}
	if len(m.callsOfChat("unbanChatMember", zzvGroupA)) != 0 {
		t.Fatal("竞态下不得擅自改走 unbanChatMember")
	}
	if got := m.statusIn(zzvGroupA, uid); got != "kicked" {
		t.Fatalf("用户状态不应被改变，got %q", got)
	}
	if e := zzvEventsByOutcome(appealOutcomeRejected); len(e) == 0 || e[len(e)-1].Detail != "failed" {
		t.Fatalf("竞态拒绝应发出 rejected/failed 终态事件，got %+v", e)
	}
}

// ④b 识别为封禁、确认时已变为禁言 → 执行侧拒绝且提示改选解除禁言。
func TestZZR124RaceDetectedUnbanThenMuted(t *testing.T) {
	m, bot := zzvSetup(t)
	uid := zzvUserI
	m.setMember(zzvGroupA, uid, "kicked", false)
	zzvStart(bot, uid, "郑一")
	if st := getAppeal(uid); st == nil || st.Action != "unban" {
		t.Fatalf("前置条件：应自动判定 unban，got %+v", st)
	}
	m.setMember(zzvGroupA, uid, "restricted", false)
	zzvClick(bot, uid, "yes", 4210)
	want := fmt.Sprintf("❌ 你在「%s」当前是禁言状态，请选择「解除禁言」，不是「解封」。", zzvNameA)
	zzvWaitMessage(t, m, want, 5*time.Second)
	if len(m.callsOfChat("unbanChatMember", zzvGroupA)) != 0 {
		t.Fatal("竞态下不得下发 unbanChatMember")
	}
	if len(m.callsOfChat("restrictChatMember", zzvGroupA)) != 0 {
		t.Fatal("竞态下不得擅自改走 restrictChatMember")
	}
	if got := m.statusIn(zzvGroupA, uid); got != "restricted" {
		t.Fatalf("用户状态不应被改变，got %q", got)
	}
}

// ④c 识别为禁言、确认时限制已解除 → 执行侧拒绝（无需重复解除）。
func TestZZR124RaceDetectedUnmuteThenLifted(t *testing.T) {
	m, bot := zzvSetup(t)
	uid := zzvUserJ
	m.setMember(zzvGroupA, uid, "restricted", false)
	zzvStart(bot, uid, "冯二")
	m.setMember(zzvGroupA, uid, "member", true)
	zzvClick(bot, uid, "yes", 4220)
	want := fmt.Sprintf("❌ 你在「%s」当前不是可自动解除的禁言状态（当前: member）。", zzvNameA)
	zzvWaitMessage(t, m, want, 5*time.Second)
	if len(m.callsOfChat("restrictChatMember", zzvGroupA)) != 0 {
		t.Fatal("限制已解除时不得再下发 restrictChatMember")
	}
}

// ④d 识别为封禁、确认时封禁已解除 → 执行侧拒绝（无需重复解封）。
func TestZZR124RaceDetectedUnbanThenLifted(t *testing.T) {
	m, bot := zzvSetup(t)
	uid := zzvUserK
	m.setMember(zzvGroupA, uid, "kicked", false)
	zzvStart(bot, uid, "陈三")
	m.setMember(zzvGroupA, uid, "member", true)
	zzvClick(bot, uid, "yes", 4230)
	want := fmt.Sprintf("❌ 你在「%s」当前未被封禁（当前: member）。", zzvNameA)
	zzvWaitMessage(t, m, want, 5*time.Second)
	if len(m.callsOfChat("unbanChatMember", zzvGroupA)) != 0 {
		t.Fatal("封禁已解除时不得再下发 unbanChatMember")
	}
}

// ④e 判据边界：restricted 但 can_send_messages=true 视为未受限（识别与执行同源）。
func TestZZR124RestrictedButCanSendIsNotRestricted(t *testing.T) {
	m, bot := zzvSetup(t)
	uid := zzvUserA                                 // 已在本用例内重新 setup，用户号可复用
	m.setMember(zzvGroupA, uid, "restricted", true) // 受限但可发言

	zzvStart(bot, uid, "边界用户")
	if !strings.Contains(zzvLastSent(t, m)["text"], "你当前没有被限制") {
		t.Fatalf("restricted+可发言应视为未受限，got %q", zzvLastSent(t, m)["text"])
	}
	if getAppeal(uid) != nil {
		t.Fatalf("未受限不得留会话，got %+v", getAppeal(uid))
	}

	// 执行侧同一判据：即便有人构造 unmute 任务，也必须拒绝并给出"已经可以发言"文案。
	executeAppeal(&appealExecTask{
		bot: bot, chatID: uid, userID: uid, action: "unmute", actionLabel: "解除禁言",
		targetCID: zzvGroupA, targetName: zzvNameA,
	})
	want := fmt.Sprintf("❌ 你在「%s」当前已经可以发言，无需重复解除禁言。", zzvNameA)
	zzvWaitMessage(t, m, want, 5*time.Second)
	if len(m.callsOfChat("restrictChatMember", zzvGroupA)) != 0 {
		t.Fatal("restricted+可发言不得下发 restrictChatMember")
	}
}

// ④f kicked（即便 can_send 字段为 true）仍按封禁处理（判据优先级）。
func TestZZR124KickedWinsOverCanSend(t *testing.T) {
	m, bot := zzvSetup(t)
	uid := zzvUserB
	m.setMember(zzvGroupB, uid, "kicked", true)
	zzvStart(bot, uid, "优先级")
	st := getAppeal(uid)
	if st == nil || st.Action != "unban" || st.TargetCID != zzvGroupB {
		t.Fatalf("kicked 应优先判定为 unban，got %+v", st)
	}
}

// ⑤ 向后兼容：旧 act_unban → 全部托管群 → g_<cid> → yes 完整走通。
func TestZZR124LegacyUnbanCallbacksStillWork(t *testing.T) {
	m, bot := zzvSetup(t)
	uid := zzvUserC
	m.setMember(zzvGroupB, uid, "kicked", false)

	zzvClick(bot, uid, "act_unban", 4300)
	edit := zzvLastSent(t, m)
	if !strings.Contains(edit["text"], "解封") {
		t.Fatalf("act_unban 应提示解封，got %q", edit["text"])
	}
	rows := zzvKeyboard(t, edit)
	for _, cid := range []int64{zzvGroupA, zzvGroupB, zzvGroupC} {
		if !zzvHasButton(t, rows, "g_"+formatCID(cid)) {
			t.Fatalf("旧路径 act_unban 应列出全部托管群（含 %d），got %+v", cid, zzvFlatButtons(rows))
		}
	}
	if st := getAppeal(uid); st == nil || st.State != common.StateGroup || st.Action != "unban" {
		t.Fatalf("旧路径应进入选群态且动作=unban，got %+v", st)
	}

	zzvClick(bot, uid, "g_"+formatCID(zzvGroupB), 4301)
	confirm := zzvLastSent(t, m)
	if !strings.Contains(confirm["text"], "解封") || !strings.Contains(confirm["text"], zzvNameB) {
		t.Fatalf("旧路径选群后应进入解封确认，got %q", confirm["text"])
	}
	zzvClick(bot, uid, "yes", 4302)
	zzvWaitStatusChange(t, m, zzvGroupB, uid, "kicked", 5*time.Second)
	if len(m.callsOfChat("unbanChatMember", zzvGroupB)) == 0 {
		t.Fatal("旧路径 yes 后应真正下发 unbanChatMember")
	}
}

// ⑤b 向后兼容：旧 act_unmute → 全部托管群 → g_<cid> → yes 完整走通。
func TestZZR124LegacyUnmuteCallbacksStillWork(t *testing.T) {
	m, bot := zzvSetup(t)
	uid := zzvUserD
	m.setMember(zzvGroupA, uid, "restricted", false)

	zzvClick(bot, uid, "act_unmute", 4310)
	rows := zzvKeyboard(t, zzvLastSent(t, m))
	for _, cid := range []int64{zzvGroupA, zzvGroupB, zzvGroupC} {
		if !zzvHasButton(t, rows, "g_"+formatCID(cid)) {
			t.Fatalf("旧路径 act_unmute 应列出全部托管群（含 %d），got %+v", cid, zzvFlatButtons(rows))
		}
	}
	zzvClick(bot, uid, "g_"+formatCID(zzvGroupA), 4311)
	if !strings.Contains(zzvLastSent(t, m)["text"], "解除禁言") {
		t.Fatalf("旧路径选群后应进入解除禁言确认，got %q", zzvLastSent(t, m)["text"])
	}
	zzvClick(bot, uid, "yes", 4312)
	zzvWaitStatusChange(t, m, zzvGroupA, uid, "restricted", 5*time.Second)
	if len(m.callsOfChat("restrictChatMember", zzvGroupA)) == 0 {
		t.Fatal("旧路径 yes 后应真正下发 restrictChatMember")
	}
}

// ⑤c 旧 g_<cid> 在无会话时只提示过期（不 panic、不进入流程）。
func TestZZR124LegacyGroupCallbackWithoutState(t *testing.T) {
	m, bot := zzvSetup(t)
	uid := zzvUserE
	zzvClick(bot, uid, "g_"+formatCID(zzvGroupA), 4320)
	zzvWaitMessage(t, m, "会话已过期", 2*time.Second)
	if getAppeal(uid) != nil {
		t.Fatalf("无会话的 g_ 回调不得创建状态，got %+v", getAppeal(uid))
	}
}

// ⑥ precheck：三个原因码的判定/文案/顺序不变（差分对拍见 dump 测试）。
func TestZZR124PrecheckReasonsAndOrderUnchanged(t *testing.T) {
	zzvSetup(t)
	uid := int64(882001)

	// 基线：放行。
	if msg, ok, reason := preAppealCheckWithReason(uid); !ok || msg != "" || reason != "" {
		t.Fatalf("基线应放行，got ok=%v msg=%q reason=%q", ok, msg, reason)
	}

	// 1) 累计上限：文案与原因码。
	for i := 0; i < MaxAppealCount; i++ {
		IncAppealCount(uid)
	}
	msg, ok, reason := preAppealCheckWithReason(uid)
	wantMax := fmt.Sprintf("❌ 你已累计解封 %d 次。\n为避免滥用，后续解封请联系群管理员处理。", MaxAppealCount)
	if ok || reason != appealDenyMaxAppealCount || msg != wantMax {
		t.Fatalf("累计上限行为/文案不符: ok=%v reason=%q msg=%q want=%q", ok, reason, msg, wantMax)
	}
	// 顺序：累计上限优先于封禁冷却。
	punish.SeedBanCooldownForTest(uid, time.Now().Add(-time.Minute).Unix())
	if _, ok, reason := preAppealCheckWithReason(uid); ok || reason != appealDenyMaxAppealCount {
		t.Fatalf("累计上限应优先于冷却，got ok=%v reason=%q", ok, reason)
	}
	punish.ClearBanCooldownForTest(uid)
	ResetForTest()

	// 2) 封禁冷却：文案前缀 + 原因码。
	punish.SeedBanCooldownForTest(uid, time.Now().Add(-time.Minute).Unix())
	msg, ok, reason = preAppealCheckWithReason(uid)
	if ok || reason != appealDenyBanCooldown {
		t.Fatalf("冷却应拒绝且原因码=%s，got ok=%v reason=%q", appealDenyBanCooldown, ok, reason)
	}
	if !strings.HasPrefix(msg, "❌ 你刚被封禁，约 ") || !strings.HasSuffix(msg, " 分钟后才可自动解封。\n如需立即处理，请联系群管理员。") {
		t.Fatalf("冷却文案不符合原格式: %q", msg)
	}
	// 被冷却拒绝不得消耗每日尝试次数（否则冷却结束后会莫名少一次机会）。
	for i := 0; i < maxAttemptsPerDay+2; i++ {
		if _, ok, _ := preAppealCheckWithReason(uid); ok {
			t.Fatalf("冷却期间第 %d 次检查不应放行", i+1)
		}
	}
	punish.ClearBanCooldownForTest(uid)
	if _, ok, reason := preAppealCheckWithReason(uid); !ok || reason != "" {
		t.Fatalf("冷却期间被拒不应消耗每日次数，冷却解除后应放行，got ok=%v reason=%q", ok, reason)
	}
	ResetForTest()

	// 3) 每日次数：恰好 maxAttemptsPerDay 次放行，第 +1 次拒绝，文案固定。
	allowed := 0
	for i := 0; i < maxAttemptsPerDay+3; i++ {
		msg, ok, reason := preAppealCheckWithReason(uid)
		if ok {
			allowed++
			continue
		}
		wantDaily := fmt.Sprintf("❌ 你今日尝试解封已达 %d 次上限。\n请联系群管理员处理，或明天再试。", maxAttemptsPerDay)
		if reason != appealDenyDailyAttempts || msg != wantDaily {
			t.Fatalf("每日次数行为/文案不符: reason=%q msg=%q want=%q", reason, msg, wantDaily)
		}
		break
	}
	if allowed != maxAttemptsPerDay {
		t.Fatalf("每日次数上限应为 %d，实际放行 %d", maxAttemptsPerDay, allowed)
	}
	// 顺序：冷却优先于每日次数（每日次数已耗尽 + 冷却 → 冷却）。
	punish.SeedBanCooldownForTest(uid, time.Now().Add(-time.Minute).Unix())
	if _, ok, reason := preAppealCheckWithReason(uid); ok || reason != appealDenyBanCooldown {
		t.Fatalf("冷却应优先于每日次数，got ok=%v reason=%q", ok, reason)
	}
	punish.ClearBanCooldownForTest(uid)
	ResetForTest()
}

// ⑥b precheck 拒绝文案在 handleConfirm 用户可见路径上保持不变（冷却 + 每日次数）。
func TestZZR124PrecheckUserVisibleMessages(t *testing.T) {
	t.Run("冷却", func(t *testing.T) {
		m, bot := zzvSetup(t)
		uid := zzvUserF
		punish.SeedBanCooldownForTest(uid, time.Now().Add(-time.Minute).Unix())
		handleConfirm(bot, &tgbotapi.CallbackQuery{
			ID: "cb-pre", From: &tgbotapi.User{ID: uid, FirstName: "验证用户"},
			Message: &tgbotapi.Message{MessageID: 4400, Chat: &tgbotapi.Chat{ID: uid}},
		}, uid, uid, &common.UserAppeal{State: common.StateConfirm, Action: "unban", TargetCID: zzvGroupA, TargetName: zzvNameA})
		msg := zzvWaitMessage(t, m, "你刚被封禁", 2*time.Second)
		if !strings.HasPrefix(msg["text"], "❌ 你刚被封禁，约 ") {
			t.Fatalf("用户可见冷却文案不符: %q", msg["text"])
		}
		if e := zzvEventsByOutcome(appealOutcomeRejected); len(e) != 1 || e[0].Detail != appealDenyBanCooldown {
			t.Fatalf("冷却拒绝事件应为 rejected/ban_cooldown，got %+v", e)
		}
		if len(m.callsOf("unbanChatMember")) != 0 {
			t.Fatal("precheck 拒绝不得入队执行")
		}
	})
	t.Run("每日次数", func(t *testing.T) {
		m, bot := zzvSetup(t)
		uid := zzvUserG
		for i := 0; i < maxAttemptsPerDay; i++ {
			if !allowAppealAttempt(uid) {
				t.Fatalf("预热每日次数第 %d 次失败", i+1)
			}
		}
		handleConfirm(bot, &tgbotapi.CallbackQuery{
			ID: "cb-pre2", From: &tgbotapi.User{ID: uid, FirstName: "验证用户"},
			Message: &tgbotapi.Message{MessageID: 4401, Chat: &tgbotapi.Chat{ID: uid}},
		}, uid, uid, &common.UserAppeal{State: common.StateConfirm, Action: "unban", TargetCID: zzvGroupA, TargetName: zzvNameA})
		want := fmt.Sprintf("❌ 你今日尝试解封已达 %d 次上限。\n请联系群管理员处理，或明天再试。", maxAttemptsPerDay)
		msg := zzvWaitMessage(t, m, "今日尝试解封已达", 2*time.Second)
		if msg["text"] != want {
			t.Fatalf("用户可见每日次数文案不符: got %q want %q", msg["text"], want)
		}
		if e := zzvEventsByOutcome(appealOutcomeRejected); len(e) != 1 || e[0].Detail != appealDenyDailyAttempts {
			t.Fatalf("每日次数拒绝事件应为 rejected/daily_attempts，got %+v", e)
		}
		if len(m.callsOf("unbanChatMember")) != 0 {
			t.Fatal("precheck 拒绝不得入队执行")
		}
	})
}

// ⑦ 遥测字段与隐私：三条新路径的 outcome/action/detail/归属，且 detail 等字段不含群名/用户名。
func TestZZR124TelemetryFieldsAndPrivacy(t *testing.T) {
	forbidden := []string{zzvNameA, zzvNameB, zzvNameC, "隐私用户", "zzv_verify"}

	t.Run("not_restricted", func(t *testing.T) {
		_, bot := zzvSetup(t)
		uid := zzvUserH
		zzvStart(bot, uid, "隐私用户")
		events := zzvEventsForUser(zzvAppealEvents(), uid)
		if len(events) != 2 {
			t.Fatalf("/start 未受限应恰好 2 条事件（received + not_restricted），got %+v", events)
		}
		if events[0].Outcome != appealOutcomeReceived || events[0].Detail != "start" || events[0].Action != "none" {
			t.Fatalf("首条应为 received/start/none，got %+v", events[0])
		}
		e := events[1]
		if e.Outcome != appealOutcomeNotRestricted || e.Action != "none" || e.Detail != "no_restriction" {
			t.Fatalf("not_restricted 字段不符: %+v", e)
		}
		if e.UserID != uid || e.ChatID != uid || e.At == "" || e.Type != "appeal" {
			t.Fatalf("not_restricted 归属/时间字段不符: %+v", e)
		}
		zzvAssertNoPrivacy(t, events, forbidden)
	})

	t.Run("groups_listed", func(t *testing.T) {
		m, bot := zzvSetup(t)
		uid := zzvUserI
		m.setMember(zzvGroupA, uid, "restricted", false)
		m.setMember(zzvGroupB, uid, "kicked", false)
		zzvStart(bot, uid, "隐私用户")
		events := zzvEventsForUser(zzvAppealEvents(), uid)
		if len(events) != 2 {
			t.Fatalf("多群应恰好 2 条事件，got %+v", events)
		}
		e := events[1]
		if e.Outcome != appealOutcomeGroupsListed || e.Action != "none" || e.Detail != "multi_group" {
			t.Fatalf("groups_listed 字段不符: %+v", e)
		}
		if e.UserID != uid || e.ChatID != uid {
			t.Fatalf("groups_listed 归属字段不符: %+v", e)
		}
		zzvAssertNoPrivacy(t, events, forbidden)
	})

	t.Run("action_auto", func(t *testing.T) {
		for _, tc := range []struct {
			status string
			can    bool
			action string
		}{
			{"restricted", false, "unmute"},
			{"kicked", false, "unban"},
		} {
			m, bot := zzvSetup(t)
			uid := zzvUserJ
			m.setMember(zzvGroupA, uid, tc.status, tc.can)
			zzvStart(bot, uid, "隐私用户")
			events := zzvEventsForUser(zzvAppealEvents(), uid)
			if len(events) != 2 {
				t.Fatalf("%s 单群应恰好 2 条事件，got %+v", tc.status, events)
			}
			e := events[1]
			if e.Outcome != appealOutcomeActionAuto || e.Action != tc.action || e.Detail != "single_group" {
				t.Fatalf("%s 的 action_auto 字段不符: %+v", tc.status, e)
			}
			if e.UserID != uid || e.ChatID != uid {
				t.Fatalf("%s 的 action_auto 归属字段不符: %+v", tc.status, e)
			}
			zzvAssertNoPrivacy(t, events, forbidden)
		}
	})
}

func zzvAssertNoPrivacy(t *testing.T, events []telemetry.Event, forbidden []string) {
	t.Helper()
	for _, e := range events {
		fields := map[string]string{
			"action": e.Action, "detail": e.Detail, "error": e.Error, "actor": e.Actor,
			"method": e.Method, "correlationId": e.CorrelationID,
			"strategyFingerprint": e.StrategyFingerprint, "modelCategory": e.ModelCategory,
		}
		for name, val := range fields {
			for _, bad := range forbidden {
				if bad != "" && strings.Contains(val, bad) {
					t.Fatalf("appeal 事件字段 %s 含隐私 %q: %q (event=%+v)", name, bad, val, e)
				}
			}
		}
	}
}

// ⑧ 识别侧网络失败按"未受限"处理（实现自述的设计取舍），不得 panic、不得展示键盘。
func TestZZR124DetectionNetworkFailureTreatedUnrestricted(t *testing.T) {
	m, bot := zzvSetup(t)
	uid := zzvUserJ
	m.setMember(zzvGroupA, uid, "kicked", false)
	m.setAllGetMemberFailures(true)

	zzvStart(bot, uid, "网络失败")
	if !strings.Contains(zzvLastSent(t, m)["text"], "你当前没有被限制") {
		t.Fatalf("网络失败应按未受限处理，got %q", zzvLastSent(t, m)["text"])
	}
	if strings.TrimSpace(zzvLastSent(t, m)["reply_markup"]) != "" {
		t.Fatal("网络失败路径不得展示键盘")
	}
	if getAppeal(uid) != nil {
		t.Fatalf("网络失败路径不得留会话，got %+v", getAppeal(uid))
	}
}

// ⑧b 部分群查询失败：仅按成功返回的受限群判定（失败群被跳过，不影响其余群）。
func TestZZR124DetectionPartialFailureSkipsOnlyFailedGroup(t *testing.T) {
	m, bot := zzvSetup(t)
	uid := zzvUserK
	m.setMember(zzvGroupA, uid, "kicked", false)
	m.setMember(zzvGroupB, uid, "kicked", false)
	m.setGetMemberFailure(zzvGroupB, uid, true)

	zzvStart(bot, uid, "部分失败")
	st := getAppeal(uid)
	if st == nil || st.State != common.StateConfirm || st.TargetCID != zzvGroupA || st.Action != "unban" {
		t.Fatalf("仅 A 查询成功时应单群确认 A，got %+v", st)
	}
}

// ⑨ 未配置托管群时的既有提示不受影响（回归）。
func TestZZR124NoManagedGroupsMessageUnchanged(t *testing.T) {
	m, bot := zzvSetup(t)
	prev := common.GetConfig()
	common.SetConfig(&common.Config{})
	defer common.SetConfig(prev)

	uid := zzvUserA
	zzvStart(bot, uid, "无群")
	sent := zzvLastSent(t, m)
	if !strings.Contains(sent["text"], "尚未配置托管群组") {
		t.Fatalf("未配置托管群时应保留原提示，got %q", sent["text"])
	}
	if strings.TrimSpace(sent["reply_markup"]) != "" {
		t.Fatalf("未配置托管群时不应展示键盘，got %q", sent["reply_markup"])
	}
	// 未配置群不是"未受限"的语义，不得发 not_restricted。
	if e := zzvEventsByOutcome(appealOutcomeNotRestricted); len(e) != 0 {
		t.Fatalf("未配置托管群不应发 not_restricted，got %+v", e)
	}
}
