package moderation

// R121 测试辅助：录制型 Telegram mock + 门面队列启动器。
// 用于驱动 voteTimeout / CleanExpiredVotes / executeScoredReview 等会经
// delete/action/send 队列产生真实副作用（删除、禁言 until_date、群消息）的路径。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/admission"
	"tg-go-bot/internal/punish"
	"tg-go-bot/internal/tgapi"
)

type recCall struct {
	method string
	params map[string]string
}

type recMock struct {
	srv      *httptest.Server
	mu       sync.Mutex
	cond     *sync.Cond
	calls    []recCall
	consumed map[int]bool
}

func newRecMock(t *testing.T) *recMock {
	t.Helper()
	m := newRecMockNoCleanup()
	t.Cleanup(m.srv.Close)
	return m
}

// serve 是录制 mock 的 HTTP handler（共享实例与临时实例共用）。
func (m *recMock) serve(w http.ResponseWriter, r *http.Request) {
	segs := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	method := segs[len(segs)-1]
	params := map[string]string{}
	body := make([]byte, 0, 4096)
	buf := make([]byte, 4096)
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
	for k, vs := range r.URL.Query() {
		if len(vs) > 0 {
			params[k] = vs[0]
		}
	}
	if len(body) > 0 {
		if strings.Contains(r.Header.Get("Content-Type"), "json") {
			var jm map[string]interface{}
			if json.Unmarshal(body, &jm) == nil {
				for k, v := range jm {
					if sv, ok := v.(string); ok {
						params[k] = sv
					} else {
						params[k] = canonicalJSON(v)
					}
				}
			}
		} else if vals, err := url.ParseQuery(string(body)); err == nil {
			for k, vs := range vals {
				if len(vs) > 0 {
					params[k] = vs[0]
				}
			}
		}
	}
	call := recCall{method: method, params: params}
	m.mu.Lock()
	m.calls = append(m.calls, call)
	m.cond.Broadcast()
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	var result interface{} = map[string]interface{}{}
	switch method {
	case "getMe":
		result = map[string]interface{}{"id": 777001, "is_bot": true, "first_name": "rmock", "username": "rmock"}
	case "sendMessage", "editMessageText":
		result = map[string]interface{}{"message_id": 9001, "chat": map[string]interface{}{"id": -1}}
	case "getChat":
		result = map[string]interface{}{"id": -1, "type": "supergroup"}
	case "getChatMember":
		result = map[string]interface{}{"status": "member", "user": map[string]interface{}{"id": 1}}
	case "getChatAdministrators":
		result = []interface{}{}
	case "restrictChatMember", "unbanChatMember", "banChatMember", "deleteMessage", "answerCallbackQuery":
		// R126：这些方法返回 bool。此前落到默认的 `{}` 对象 → tgbotapi 反序列化失败 →
		// action/delete 队列任务无限重试（Pending 永不为 0）→ beginR121Test 的队列排空每次
		// 都要等满 2s，导致单包 `-count=10` 逼近/超过 Go 默认 600s 超时。
		result = true
	}
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": result})
}

// resetCalls 清空已录制调用与消费标记（用例间隔离）。
func (m *recMock) resetCalls() {
	m.mu.Lock()
	m.calls = nil
	m.consumed = map[int]bool{}
	m.mu.Unlock()
}

func canonicalJSON(v interface{}) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// waitForMethod 等待指定方法的一次**未消费**调用（条件变量驱动；超时仅安全网）。
// 关键：不消费/不丢弃其它方法的调用，避免"先到的 sendMessage 被后续等待吃掉"。
func (m *recMock) waitForMethod(t *testing.T, method string, timeout time.Duration) recCall {
	t.Helper()
	deadline := time.Now().Add(timeout)
	timer := time.AfterFunc(timeout, func() {
		m.mu.Lock()
		m.cond.Broadcast()
		m.mu.Unlock()
	})
	defer timer.Stop()
	m.mu.Lock()
	defer m.mu.Unlock()
	for {
		for i, c := range m.calls {
			if c.method == method && !m.consumed[i] {
				m.consumed[i] = true
				return c
			}
		}
		if time.Now().After(deadline) {
			var seen []string
			for _, c := range m.calls {
				seen = append(seen, c.method)
			}
			t.Fatalf("未在 %s 内观察到 %s 调用；已见: %v", timeout, method, seen)
		}
		m.cond.Wait()
	}
}

// hasMethodSince 报告在给定索引之后是否出现过该方法（用于"不应发生"断言）。
func (m *recMock) hasMethodSince(method string, since int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := since; i < len(m.calls); i++ {
		if m.calls[i].method == method {
			return true
		}
	}
	return false
}

// callCount 已录制的调用总数（配合 hasMethodSince 做无等待的负向断言）。
func (m *recMock) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
}

// sendTexts 返回已录制的 sendMessage 文本（按调用顺序）。
func (m *recMock) sendTexts() []string {
	var out []string
	for _, c := range m.callsOfMethod("sendMessage") {
		out = append(out, c.params["text"])
	}
	return out
}

// callsOfMethod 返回已录制的方法调用（测试结束时用于"不应发生"断言）。
func (m *recMock) callsOfMethod(method string) []recCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []recCall
	for _, c := range m.calls {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

// 队列（action/delete/send）是**进程级单例**：worker 只会用首次启动时的 bot 句柄/路径。
// 因此所有 R121 测试共用一个录制 mock + bot，并用"调用游标"（resetCalls + 等待）断言，
// 避免"每用例新建 mock → worker 仍发往旧 mock"造成的假超时。
var (
	r121SharedOnce sync.Once
	r121SharedMock *recMock
	r121SharedBot  *tgbotapi.BotAPI
)

// sharedR121Bot 返回共享的录制 mock 与 bot（首次调用时启动三条门面队列）。
func sharedR121Bot(t *testing.T) (*recMock, *tgbotapi.BotAPI) {
	t.Helper()
	r121SharedOnce.Do(func() {
		mock := newRecMockNoCleanup()
		dir, err := os.MkdirTemp("", "tgmod-r121-*")
		if err != nil {
			panic(err)
		}
		_ = os.Setenv("ACTION_OUTBOX_PATH", dir+"/action_outbox.jsonl")
		_ = os.Setenv("DELETE_OUTBOX_PATH", dir+"/delete_outbox.jsonl")
		bot, err := tgbotapi.NewBotAPIWithClient("121:testtoken", mock.srv.URL+"/bot%s/%s", http.DefaultClient)
		if err != nil {
			panic(err)
		}
		tgapi.StartActionQueue(bot)
		tgapi.StartDeleteQueue(bot)
		tgapi.StartSendQueue()
		r121SharedMock, r121SharedBot = mock, bot
	})
	return r121SharedMock, r121SharedBot
}

// beginR121Test 在用例开始时重置进程级状态并**排空**上一条队列任务，保证断言只看到本用例的调用。
func beginR121Test(t *testing.T) {
	t.Helper()
	admission.ResetForTest()
	ResetVotesForTest()
	ResetVoteStartStateForTest()
	resetVoteRateForTest()
	resetWarnEscalationForTest()
	punish.ResetWarnForTest()
	// R126：排空预算 2s → 600ms。队列在整包 `-count` 运行时几乎总有在途任务（异步发送 lane、
	// 动作 worker），2s 预算会让每个用例每次迭代都白等 4s（单包 `-count=10` 因此超 600s）。
	// 用例间隔离已由"每用例独占 chat/user ID + 断言按归属过滤（R118）"保证，短预算仅剔除残留。
	drainR121Queues(600 * time.Millisecond)
	if mock, _ := sharedR121Bot(t); mock != nil {
		mock.resetCalls()
	}
	t.Cleanup(func() {
		drainR121Queues(600 * time.Millisecond)
		admission.ResetForTest()
		ResetVotesForTest()
		ResetVoteStartStateForTest()
		resetVoteRateForTest()
		resetWarnEscalationForTest()
		punish.ResetWarnForTest()
	})
}

// drainR121Queues 等 action/delete 队列空闲（轮询；用于用例间隔离）。
func drainR121Queues(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		action := tgapi.ActionQueueMetricsSnapshot()
		deleted := tgapi.DeleteQueueMetricsSnapshot()
		if action.Pending == 0 && action.InFlight == 0 && deleted.InFlight == 0 {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// newRecMockNoCleanup 创建录制 mock（共享实例由进程生命周期持有，不随单个 t 关闭）。
func newRecMockNoCleanup() *recMock {
	m := &recMock{consumed: map[int]bool{}}
	m.cond = sync.NewCond(&m.mu)
	m.srv = httptest.NewServer(http.HandlerFunc(m.serve))
	return m
}

// admissionResetForExpiryTest 清空验证码审核期状态（R121 P1 的 pending 分支会读它）。
func admissionResetForExpiryTest(t *testing.T) {
	t.Helper()
	admission.ResetForTest()
	t.Cleanup(admission.ResetForTest)
}

// testActionTrace 返回空动作溯源（测试用）。
func testActionTrace() tgapi.ActionTrace { return tgapi.ActionTrace{} }

// ── R127：真实 outbox 观测（纯测试） ──────────────────────────
//
// 断言"复核档先 hold（restrict）再开票"这类**队列副作用**时，直接等 mock 收到 HTTP 调用不够稳：
// action worker 在罕见的丢唤醒竞态下会等到 30s 定时器（生产也同样存在该延迟，属既有实现）。
// 入队是**同步落盘**到 outbox 的，因此读 outbox 是本仓库最确定的观测方式（verifier 同款）。

// outboxTasks 读取指定 JSONL outbox 中的 upsert 任务对象（缺失文件 = 空）。
func outboxTasks(t *testing.T, path string) []map[string]any {
	t.Helper()
	if strings.TrimSpace(path) == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("读取 outbox 失败 %s: %v", path, err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var ev struct {
			Op   string         `json:"op"`
			Task map[string]any `json:"task"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil || ev.Task == nil {
			continue
		}
		if ev.Op == "upsert" {
			out = append(out, ev.Task)
		}
	}
	return out
}

// countOutboxHolds 统计 action outbox 中针对 (chatID,userID) 的 restrict/restrict_until 任务数。
//
// 按**任务键去重**：一次入队 + N 次重试会写多条 upsert（同一 key），"恰好 1 条 hold"指的是
// 恰好 1 个 hold 任务，而不是 1 行 JSON。
func countOutboxHolds(t *testing.T, chatID, userID int64) int {
	t.Helper()
	keys := map[string]bool{}
	for _, task := range outboxTasks(t, os.Getenv("ACTION_OUTBOX_PATH")) {
		typ, _ := task["type"].(string)
		if typ != "restrict" && typ != "restrict_until" {
			continue
		}
		if int64(numField(task["chat_id"])) == chatID && int64(numField(task["user_id"])) == userID {
			key, _ := task["key"].(string)
			if key == "" {
				key = typ + ":" + fmt.Sprint(int64(numField(task["chat_id"]))) + ":" + fmt.Sprint(int64(numField(task["user_id"])))
			}
			keys[key] = true
		}
	}
	return len(keys)
}

// countOutboxDeletes 统计 delete outbox 中针对某消息的删除任务数。
func countOutboxDeletes(t *testing.T, chatID int64, msgID int) int {
	t.Helper()
	n := 0
	seen := map[string]bool{}
	for _, task := range outboxTasks(t, os.Getenv("DELETE_OUTBOX_PATH")) {
		if int64(numField(task["chat_id"])) == chatID && int(numField(task["message_id"])) == msgID {
			key, _ := task["key"].(string)
			if key == "" {
				key = fmt.Sprint(int64(numField(task["chat_id"]))) + ":" + fmt.Sprint(int(numField(task["message_id"])))
			}
			if !seen[key] {
				seen[key] = true
				n++
			}
		}
	}
	return n
}

// numField 把 outbox JSON 中的数值字段（float64/int/字符串）统一成 float64。
func numField(v any) float64 {
	switch tv := v.(type) {
	case float64:
		return tv
	case int64:
		return float64(tv)
	case int:
		return float64(tv)
	case string:
		var f float64
		for _, c := range tv {
			if c < '0' || c > '9' {
				return f
			}
			f = f*10 + float64(c-'0')
		}
		return f
	}
	return 0
}

// waitOutboxHold 等待 outbox 中出现针对 (chatID,userID) 的 hold，返回是否观察到（条件驱动）。
func waitOutboxHold(t *testing.T, chatID, userID int64, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if countOutboxHolds(t, chatID, userID) > 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}
