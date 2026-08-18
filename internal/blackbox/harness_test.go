// Package blackbox 全量黑盒测试（08-09）：
// 通过真实注册表装配 + mock Telegram API（HTTP 传输层）+ mock AI 服务器，
// 只从「用户可见」角度驱动全部功能（Dispatch 合成 Update），断言 mock 收到的 API 调用。
// 不接触任何包内部实现——行为即规范。
package blackbox

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/admin"
	"tg-go-bot/internal/appeal"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/moderation"
	"tg-go-bot/internal/platform"
	"tg-go-bot/internal/registry"
	"tg-go-bot/internal/tgapi"
)

// ── mock Telegram API 服务器（真实 httptest，bot 库与 tgapi raw 调用都能打到） ──

type tgCall struct {
	Method    string
	Params    map[string]string // 合并 query + body 参数
	RespMsgID int               // sendMessage 返回的消息 ID（供回调引用）
	Buttons   []string          // reply_markup 内联键盘按钮文案
}

type mockTG struct {
	mu      sync.Mutex
	server  *httptest.Server
	calls   []tgCall
	nextMsg int // sendMessage 返回的自增消息 ID
	// 可控状态
	memberStatus map[string]string // "chat:user" -> "member"/"administrator"/"kicked"/"creator"
	bio          map[int64]string  // userID -> bio
	adminUsers   []int64           // 当前 mock 返回的群管理员
	// AI 服务器（可选；nil = AI 配置未启用）
	aiVerdict      func(prompt string) map[string]interface{} // 返回 AI JSON
	aiServer       *httptest.Server
	answerFailures int // answerCallbackQuery 模拟的临时失败次数
}

func newMockTG() *mockTG {
	m := &mockTG{
		nextMsg:      1000,
		memberStatus: map[string]string{},
		adminUsers:   []int64{adminU},
		bio:          map[int64]string{},
	}
	m.server = httptest.NewServer(http.HandlerFunc(m.serve))
	// mock AI 服务器（始终启动；默认 normal 放行，测试可覆盖 aiVerdict）
	m.aiServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var verdict map[string]interface{}
		m.mu.Lock()
		fn := m.aiVerdict
		m.mu.Unlock()
		if fn != nil {
			verdict = fn(string(body))
		} else {
			verdict = map[string]interface{}{"category": "normal", "confidence": 0.99}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{
				{"message": map[string]interface{}{"content": mustJSON(verdict)}},
			},
		})
	}))
	return m
}

func mustJSON(v map[string]interface{}) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// serve 处理 /bot<token>/<method>：记录调用并返回罐头响应
func (m *mockTG) serve(w http.ResponseWriter, r *http.Request) {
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
		ct := r.Header.Get("Content-Type")
		if strings.Contains(ct, "json") {
			var jm map[string]interface{}
			if json.Unmarshal(body, &jm) == nil {
				for k, v := range jm {
					params[k] = fmtParam(v)
				}
			}
		} else {
			// form-urlencoded：解析 + 保留原始文本字段
			vals, _ := url.ParseQuery(string(body))
			for k, vs := range vals {
				if len(vs) > 0 {
					params[k] = vs[0]
				}
			}
		}
	}

	m.mu.Lock()
	m.calls = append(m.calls, tgCall{Method: method, Params: params})
	nextMsg := m.nextMsg
	m.nextMsg++
	failAnswer := method == "answerCallbackQuery" && m.answerFailures > 0
	if failAnswer {
		m.answerFailures--
	}
	status := m.memberStatus[params["chat_id"]+":"+params["user_id"]]
	bio := m.bio[parseID(params["chat_id"])]
	adminUsers := append([]int64(nil), m.adminUsers...)
	if method == "sendMessage" || method == "editMessageText" {
		m.calls[len(m.calls)-1].RespMsgID = nextMsg
	}
	// 解析内联键盘按钮文案（供黑盒断言用户可点击的选项）
	if rm := params["reply_markup"]; rm != "" {
		var kb struct {
			Rows [][]struct {
				Text string `json:"text"`
			} `json:"inline_keyboard"`
		}
		if json.Unmarshal([]byte(rm), &kb) == nil {
			for _, row := range kb.Rows {
				for _, b := range row {
					m.calls[len(m.calls)-1].Buttons = append(m.calls[len(m.calls)-1].Buttons, b.Text)
				}
			}
		}
	}
	m.mu.Unlock()
	if failAnswer {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": false, "description": "temporary upstream failure"})
		return
	}

	var result interface{}
	switch method {
	case "getMe":
		result = map[string]interface{}{"id": 777000, "is_bot": true, "first_name": "bbot", "username": "testbot"}
	case "getChat":
		r := map[string]interface{}{"id": parseID(params["chat_id"]), "type": "private"}
		if bio != "" {
			r["bio"] = bio
		}
		result = r
	case "getChatMember":
		st := status
		if st == "" {
			st = "member"
		}
		result = map[string]interface{}{
			"status": st,
			"user":   map[string]interface{}{"id": parseID(params["user_id"]), "first_name": "u"},
		}
	case "getChatAdministrators":
		// 黑盒夹具提供可变管理员列表，既能验证缓存命中，也能验证投票
		// 点击时的按群即时刷新。
		admins := make([]interface{}, 0, len(adminUsers))
		for _, id := range adminUsers {
			admins = append(admins, map[string]interface{}{
				"status": "administrator",
				"user": map[string]interface{}{
					"id":         id,
					"first_name": "管理员",
				},
			})
		}
		result = admins
	case "sendMessage", "editMessageText", "answerCallbackQuery", "editMessageReplyMarkup", "deleteMessage",
		"restrictChatMember", "banChatMember", "unbanChatMember", "deleteWebhook",
		"getUpdates", "setChatPermissions", "exportChatInviteLink":
		if method == "sendMessage" || method == "editMessageText" {
			result = map[string]interface{}{"message_id": nextMsg, "chat": map[string]interface{}{"id": parseID(params["chat_id"])}}
		} else {
			result = map[string]interface{}{}
		}
	default:
		result = map[string]interface{}{}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": result})
}

func (m *mockTG) setMember(chatID int64, userID int64, status string) {
	m.mu.Lock()
	m.memberStatus[strconv.FormatInt(chatID, 10)+":"+strconv.FormatInt(userID, 10)] = status
	m.mu.Unlock()
}

func (m *mockTG) setAdministrators(ids ...int64) {
	m.mu.Lock()
	m.adminUsers = append([]int64(nil), ids...)
	m.mu.Unlock()
}

// setBio 设置用户简介（getChat 返回，供简介评分链路）
func (m *mockTG) setBio(userID int64, bio string) {
	m.mu.Lock()
	m.bio[userID] = bio
	m.mu.Unlock()
}

func (m *mockTG) callsOf(method string) []tgCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []tgCall
	for _, c := range m.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func (m *mockTG) called(method string) bool {
	return len(m.callsOf(method)) > 0
}

func (m *mockTG) setAIVerdict(category string, confidence float64) {
	m.mu.Lock()
	m.aiVerdict = func(string) map[string]interface{} {
		return map[string]interface{}{"category": category, "confidence": confidence}
	}
	m.mu.Unlock()
}

func (m *mockTG) setAnswerFailures(n int) {
	m.mu.Lock()
	m.answerFailures = n
	m.mu.Unlock()
}

func parseID(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

// fmtParam JSON 值转字符串：整数保持十进制（%v 会把 float64 打成科学计数法 -1.001001e+06）
func fmtParam(v interface{}) string {
	switch n := v.(type) {
	case float64:
		if n == float64(int64(n)) {
			return strconv.FormatInt(int64(n), 10)
		}
		return strconv.FormatFloat(n, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(n)
	case map[string]interface{}, []interface{}:
		b, _ := json.Marshal(n)
		return string(b)
	default:
		return fmt.Sprintf("%v", v)
	}
}

const (
	groupA = int64(-1001001)
	groupB = int64(-1001002)
	groupC = int64(-1001003)
	adminU = int64(900000001)
)

type harness struct {
	t      *testing.T
	bot    *tgbotapi.BotAPI
	mock   *mockTG
	router *registry.Registry
	dir    string
	aiURL  string
	// chat 该 harness 专属群（黑盒无法重置包内状态，用独立 chat 隔离
	// rotStates/history/crossDup/votes 等按 chatID 索引的全局状态）
	chat int64
}

// bbChatSeq 每实例递增，保证跨测试 chat 唯一
var bbChatSeq int64

func (h *harness) chatID() int64 {
	return h.chat
}

// newHarness 装配：真实注册表（与 main.go 一致）+ mock TG + 临时状态目录
func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()

	// 配置：专属源群（每实例唯一，既是隔离群也是托管群）+ A/B/C
	// （源群托管才能验证 SyncBan 传播；唯一 ID 保证 rotStates/history 等按群隔离）
	bbChatSeq++
	srcChat := -2000000 - bbChatSeq
	cfgPath := filepath.Join(dir, "config.json")
	cfg := fmt.Sprintf(`{"managed_groups": [
		{"id": %d, "name": "源群"}, {"id": -1001001, "name": "群A"}, {"id": -1001002, "name": "群B"}, {"id": -1001003, "name": "群C"}
	]}`, srcChat)
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	// 环境：状态文件全部指向临时目录
	t.Setenv("CONFIG_PATH", cfgPath)
	t.Setenv("DATA_PATH", filepath.Join(dir, "data.json"))
	t.Setenv("SPAM_MODEL_PATH", filepath.Join(dir, "spam_model.json"))
	t.Setenv("PROBE_STATE_PATH", filepath.Join(dir, "probe_state.json"))
	t.Setenv("WARN_STATE_PATH", filepath.Join(dir, "warn_state.json"))
	t.Setenv("GROUP_STATE_PATH", filepath.Join(dir, "group_state.json"))
	t.Setenv("WORDLISTS_PATH", filepath.Join(dir, "wordlists.json"))

	cfgObj, err := common.LoadJSONConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	common.SetConfig(cfgObj)
	common.SetConfigPath(cfgPath)
	common.InitForAllGroups(cfgObj.ManagedGroups)
	if err := admin.InitData(filepath.Join(dir, "data.json")); err != nil {
		t.Fatal(err)
	}

	// 预置 probe_state.json：老用户 3001-3009（30 天前首次见到）——
	// BayesInit 懒加载（每进程一次）在首个群消息时读取，任何测试先触发都会加载同一种子；
	// 每个投票/试探测试用不同老用户，避免 probe 累计跨测试污染
	oldTs := time.Now().Add(-30 * 24 * time.Hour).Unix()
	os.WriteFile(filepath.Join(dir, "probe_state.json"),
		[]byte(`{"users":{},"first_seen":{"3001":`+itoa(oldTs)+`,"3002":`+itoa(oldTs)+`,"3003":`+itoa(oldTs)+`,"3004":`+itoa(oldTs)+`,"3005":`+itoa(oldTs)+`,"3006":`+itoa(oldTs)+`,"3007":`+itoa(oldTs)+`,"3008":`+itoa(oldTs)+`,"3009":`+itoa(oldTs)+`}}`), 0o644)

	// mock TG + bot（NewBotAPIWithClient 会调 getMe，mock 返回）
	mock := newMockTG()
	// mock AI URL：先启动再装配（tgapi raw 调用也走 mock）
	t.Setenv("API_BASE", mock.aiServer.URL)
	t.Setenv("API_KEY", "test-key")
	t.Setenv("AI_MODEL", "mock-model")
	t.Setenv("TGAPI_ENDPOINT", mock.server.URL)
	cfgObj2, _ := common.LoadJSONConfig(cfgPath) // 重读以拾取 API_BASE 等 env
	common.SetConfig(cfgObj2)

	bot, err := tgbotapi.NewBotAPIWithClient("123456:bbtoken", mock.server.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatalf("创建 bot 失败: %v", err)
	}
	// 生产启动会预热管理员缓存；黑盒测试同步执行一次，确保测试与线上身份策略一致。
	moderation.RefreshAdminCacheOnce(bot)
	// 清理进程级共享累计器（转发全局状态；黑盒无法直接重置包内状态）
	moderation.ResetForwardStateForTest()
	// R50：清空投票裁决回灌规则（跨测试隔离——V1/V2/V3/A2 的投票结果会写入规则）
	moderation.ResetVoteRulesForTest()

	// 真实注册表装配（与 main.go 一致）
	router := registry.New()
	admin.Register(router)
	appeal.Register(router)
	moderation.Register(router)
	platform.Register(router)

	return &harness{t: t, bot: bot, mock: mock, router: router, dir: dir, aiURL: mock.aiServer.URL, chat: srcChat}
}

// ── 驱动辅助（黑盒：只造 Update，走 Dispatch） ──────────

func (h *harness) dispatch(u tgbotapi.Update) {
	h.router.Dispatch(h.bot, u)
}

// sendGroup 群内发一条普通消息（非命令）
func (h *harness) sendGroup(chatID int64, userID int64, name, text string) {
	h.dispatch(tgbotapi.Update{
		UpdateID: int(time.Now().UnixNano()),
		Message: &tgbotapi.Message{
			MessageID: int(time.Now().UnixNano() % 1000000),
			Chat:      &tgbotapi.Chat{ID: chatID, Type: "supergroup", Title: "群"},
			From:      &tgbotapi.User{ID: userID, FirstName: name},
			Text:      text,
		},
	})
}

// sendGroupCmd 群内发命令
func (h *harness) sendGroupCmd(chatID int64, userID int64, name, cmd string) {
	h.dispatch(tgbotapi.Update{
		UpdateID: int(time.Now().UnixNano()),
		Message: &tgbotapi.Message{
			MessageID: int(time.Now().UnixNano() % 1000000),
			Chat:      &tgbotapi.Chat{ID: chatID, Type: "supergroup", Title: "群"},
			From:      &tgbotapi.User{ID: userID, FirstName: name},
			Text:      cmd,
		},
	})
}

// sendPM 私聊发消息
func (h *harness) sendPM(userID int64, name, text string) {
	h.dispatch(tgbotapi.Update{
		UpdateID: int(time.Now().UnixNano()),
		Message: &tgbotapi.Message{
			MessageID: int(time.Now().UnixNano() % 1000000),
			Chat:      &tgbotapi.Chat{ID: userID, Type: "private"},
			From:      &tgbotapi.User{ID: userID, FirstName: name},
			Text:      text,
		},
	})
}

// clickCallback 点击回调（vote_/act_/g_/captcha_ 等）
func (h *harness) clickCallback(userID int64, data string, voteMsgID int, chatID int64) {
	h.dispatch(tgbotapi.Update{
		UpdateID: int(time.Now().UnixNano()),
		CallbackQuery: &tgbotapi.CallbackQuery{
			ID:   fmt.Sprintf("cb-%d", time.Now().UnixNano()),
			From: &tgbotapi.User{ID: userID, FirstName: "voter"},
			Data: data,
			Message: &tgbotapi.Message{
				MessageID: voteMsgID,
				Chat:      &tgbotapi.Chat{ID: chatID, Type: "supergroup"},
			},
		},
	})
}

// lastSend 最近一条 sendMessage 的文本（黑盒断言用户看到的反馈）
func (h *harness) lastSendText() string {
	calls := h.mock.callsOf("sendMessage")
	if len(calls) == 0 {
		return ""
	}
	return calls[len(calls)-1].Params["text"]
}

// voteMsgID 找到投票消息的 ID（含「内容审核投票」的 sendMessage）
func (h *harness) voteMsgID() int {
	for _, c := range h.mock.callsOf("sendMessage") {
		if contains(c.Params["text"], "内容审核投票") {
			return c.RespMsgID
		}
	}
	return 0
}

// anySendContains 是否存在含指定文本的发送消息（sendMessage + editMessageText）
func (h *harness) anySendContains(sub string) bool {
	for _, c := range append(h.mock.callsOf("sendMessage"), h.mock.callsOf("editMessageText")...) {
		if contains(c.Params["text"], sub) {
			return true
		}
	}
	return false
}

// anySendButton 是否存在含指定文本的按钮（sendMessage + editMessageText 的内联键盘）
func (h *harness) anySendButton(label string) bool {
	for _, c := range append(h.mock.callsOf("sendMessage"), h.mock.callsOf("editMessageText")...) {
		for _, b := range c.Buttons {
			if contains(b, label) {
				return true
			}
		}
	}
	return false
}

// lastSendID 最近一条 sendMessage 返回的消息 ID（供回调引用）
func (h *harness) lastSendMsgID() int {
	calls := h.mock.callsOf("sendMessage")
	if len(calls) == 0 {
		return 0
	}
	return 1000 + len(calls) // mock 自增起点 1000
}

// waitFor 轮询直到条件成立（AI worker 异步处理用）
func (h *harness) waitFor(desc string, timeout time.Duration, cond func() bool) bool {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	log.Printf("[blackbox] 等待超时: %s", desc)
	return false
}

// commonFlushGroupState 触发公共 API 的群状态落盘（生产由 main 定时器调用）
func commonFlushGroupState(h *harness) {
	common.FlushGroupState()
}

// assertFileContains 断言文件包含子串（黑盒持久化验证）
func assertFileContains(t *testing.T, path, sub string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s: %v", path, err)
	}
	if !contains(string(b), sub) {
		t.Fatalf("%s 应包含 %q, got: %s", path, sub, string(b))
	}
}

// resetCalls 清空 mock 调用记录（场景隔离）
func (h *harness) resetCalls() {
	h.mock.mu.Lock()
	h.mock.calls = nil
	h.mock.mu.Unlock()
}

var _ = tgapi.MutePermissions // 保持 import
