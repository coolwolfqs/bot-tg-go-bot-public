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
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/admin"
	"tg-go-bot/internal/admission"
	"tg-go-bot/internal/appeal"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/moderation"
	"tg-go-bot/internal/platform"
	"tg-go-bot/internal/punish"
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
	aiCalls        int // R118：AI 请求计数（条件等待用，替代"睡一会儿等 AI 落库"）
	answerFailures int // answerCallbackQuery 模拟的临时失败次数
	// R119：投票卡片发送闸门（仅测试显式开启）。开启后，投票卡片的 sendMessage 响应会
	// 被阻塞，用于确定性地制造"卡片已在途、业务侧尚未回填 MessageID"的窗口。
	voteGateStarted chan struct{}
	voteGateRelease chan struct{}
	voteGateOnce    sync.Once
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
		m.aiCalls++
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

// mockJPEGBytes 最小合法 JPEG 头（10+ 字节），足以让 DetectContentType 识别为 image/jpeg。
func mockJPEGBytes() []byte {
	return []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0xFF, 0xD9}
}

// serve 处理 /bot<token>/<method>：记录调用并返回罐头响应
func (m *mockTG) serve(w http.ResponseWriter, r *http.Request) {
	// R94：/file/bot<token>/<path> 是图片下载地址（bot.GetFileURL 派生），
	// 返回最小 JPEG 字节供多模态链路测试（DetectContentType → image/jpeg）。
	if strings.HasPrefix(r.URL.Path, "/file/") {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(mockJPEGBytes())
		return
	}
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
	memberKey := params["chat_id"] + ":" + params["user_id"]
	if method == "unbanChatMember" {
		m.memberStatus[memberKey] = "left"
	}
	if method == "restrictChatMember" {
		permissions := map[string]bool{}
		if json.Unmarshal([]byte(params["permissions"]), &permissions) == nil && permissions["can_send_messages"] {
			m.memberStatus[memberKey] = "member"
		} else {
			m.memberStatus[memberKey] = "restricted"
		}
	}
	status := m.memberStatus[memberKey]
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
	voteStarted, voteRelease := m.voteGateStarted, m.voteGateRelease
	m.mu.Unlock()
	if failAnswer {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": false, "description": "temporary upstream failure"})
		return
	}
	// R119：投票卡片闸门——调用已被记录（RespMsgID 已分配），但响应被阻塞，
	// 因此此时 VoteReadyForTest 必为 false（尚未回填）。
	if voteRelease != nil && method == "sendMessage" && strings.Contains(params["text"], "内容审核投票") {
		m.voteGateOnce.Do(func() { close(voteStarted) })
		<-voteRelease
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
	case "getFile":
		result = map[string]interface{}{
			"file_id":        params["file_id"],
			"file_unique_id": "fu-" + params["file_id"],
			"file_path":      "photos/mock.jpg",
			"file_size":      len(mockJPEGBytes()),
		}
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

// gateVoteSend 开启投票卡片闸门：返回 (卡片发送已开始, 放行函数)。
// 卡片调用已被 mock 记录（可读 voteMsgID），但响应被阻塞 → 业务侧尚未回填投票状态。
func (m *mockTG) gateVoteSend() (<-chan struct{}, func()) {
	started := make(chan struct{})
	release := make(chan struct{})
	m.mu.Lock()
	m.voteGateStarted, m.voteGateRelease = started, release
	m.mu.Unlock()
	var once sync.Once
	return started, func() { once.Do(func() { close(release) }) }
}

// aiRequestCount 已到达 mock AI 服务器的请求数（R118：条件等待 AI 落库/缓存）。
func (m *mockTG) aiRequestCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.aiCalls
}

// callCount 已记录的 Bot API 调用总数（R118：settle 的静默窗口判据）。
func (m *mockTG) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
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
	// R118 第二轮：**建夹具之前**先过 quiesce 屏障，确保上一轮迭代的迟到动作
	// 不会在本轮安装新 bot 之后落到本轮 mock 上（仅靠用例内 settle 不够）。
	quiesceGlobalState(t)
	// 不用 t.TempDir()：全局后台 worker（警告/试探计数定时落盘、删除队列 compactor）
	// 可能在测试结束瞬间仍向本目录写入，导致 t.TempDir 内置清理偶发
	// "RemoveAll: directory not empty"（R95/R96 实测 flaky，与业务断言无关）。
	// 改为自管临时目录 + 容忍竞态的重试清理。
	dir, err := os.MkdirTemp("", "tgbb-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 20; i++ {
			if err := os.RemoveAll(dir); err == nil {
				return
			}
			// R118 保留：目录重试清理的**退避间隔**（等后台 worker 释放文件句柄），
			// 不是"等链路跑完"的猜测时长。
			time.Sleep(50 * time.Millisecond)
		}
	})

	// R113 跨用例隔离：本用例结束前先等"跨群封禁扇出"goroutine 完成入队，再等
	// 全局动作/删除队列排空，之后才允许下一个用例切换 mock 与进程级 actionBot。
	// 否则上一用例迟到的持久化任务会被本用例的 worker 用新 bot 句柄发出，污染
	// mock 调用计数（R111 基线 TestBBKeywordBan 约 1/2 概率假失败的根因）。
	t.Cleanup(func() {
		fanoutOK := punish.WaitSyncBanFanout(scaledBudget(5 * time.Second))
		if !fanoutOK {
			log.Printf("[blackbox] 跨群封禁扇出未在预算内结束，队列隔离可能不完整")
		}
		drained := drainGlobalQueues(scaledBudget(time.Second))
		globalDrainClean.Store(fanoutOK && drained)
		if !drained {
			log.Printf("[blackbox] 全局队列未在预算内进入可交接状态: action=%+v delete=%+v",
				tgapi.ActionQueueMetricsSnapshot(), tgapi.DeleteQueueMetricsSnapshot())
		}
	})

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
	t.Setenv("CAPTCHA_STATE_PATH", filepath.Join(dir, "captcha_state.json"))
	t.Setenv("AUTOMATIC_BAN_STATE_PATH", filepath.Join(dir, "automatic_bans.json"))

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
	if err := admission.Configure(filepath.Join(dir, "captcha_state.json")); err != nil {
		t.Fatal(err)
	}
	if err := admission.Load(); err != nil {
		t.Fatal(err)
	}
	tgapi.SetBanGuard(admission.AllowAutomaticBan)
	punish.SetAdmissionPolicy(punish.AdmissionPolicy{
		IsPending:        admission.IsPending,
		QueuePendingMute: admission.QueuePendingMute,
	})
	appeal.SetSuccessHook(func(userID, chatID int64, action string) {
		moderation.ReleaseUserAfterUnban(userID)
		if action == "unmute" {
			admission.ReleaseByAppeal(userID, chatID)
		}
	})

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
	// R68：清空前科记忆（跨测试隔离——handleSpam 会写入前科，影响后续 localClearlyNormal）
	moderation.ResetAdJudgedForTest()
	// R117 跨用例隔离（投票族在 -count≥2 下曾稳定失败）：以下包级状态此前未重置，
	// 而黑盒用例在用例间复用固定用户 ID 与固定群 A/B/C，导致"第 2 轮用户已带警告/
	// 冷却/首见记录"→ 首次试探、投票资格、冷却判定全部漂移。
	punish.ResetWarnForTest()
	punish.ResetBanCooldownsForTest()
	punish.ResetAutomaticBansForTest()
	moderation.ResetMessageVersionsForTest()
	moderation.ResetProbeStateForTest()
	// 轮换/跨群聚合是 userID 级全局表：不复位会让"第 2 轮同一用户在不同群发短词"
	// 命中跨群轮换与跨群同文案信号，直接把投票升级为封禁。
	moderation.ResetRotationStateForTest()
	moderation.ResetCrossGroupCampaignForTest()
	// 申诉：进行中会话 / 单用户 24h 尝试计数（5 次/日）/ 全局 60s 速率窗口（20 次/分）
	// 都是进程级状态；不清会在第 2 轮起让"确认"步骤排队 sleep 到超时。
	appeal.ResetForTest()
	// 重置后必须**显式重新播种**老用户（3001-3009，30 天前首见）：probe_state.json
	// 的懒加载是"每进程一次"（probeLoadOnce），-count≥2 时只有第一个用例会读到文件，
	// 后续用例若只清内存就会把这些老用户当成新人（投票/试探链路随之失效）。
	for oldUID := int64(3001); oldUID <= 3009; oldUID++ {
		moderation.SeedFirstSeenForTest(oldUID, time.Now().Add(-30*24*time.Hour))
	}
	// 前置诊断：若上一用例仍有未交接的全局队列任务，立即暴露（而非让本用例断言偶发失败）。
	if !drainGlobalQueues(2 * time.Second) {
		log.Printf("[blackbox] 用例开始前全局队列未排空: action=%+v delete=%+v",
			tgapi.ActionQueueMetricsSnapshot(), tgapi.DeleteQueueMetricsSnapshot())
	}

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

// makeEligibleVoter 让普通成员满足 R114 §1 投票资格：已验证 + 入群满 3 天。
// 黑盒投票用例用它构造"老成员"，从而继续验证投票机制本身；护栏本身由
// internal/moderation/vote_guard_test.go 与 TestBBVoteEligibilityBlocksNewMember 覆盖。
func (h *harness) makeEligibleVoter(userID int64) {
	moderation.SeedFirstSeenForTest(userID, time.Now().Add(-30*24*time.Hour))
	admission.MarkVerifiedForTest(userID)
}

// voteReadyWaitObserver 是 R119 的注入式观察点：记录 clickVote 是否真的**先等就绪**
// （"enter" = 进入等待；"ready" = 就绪后放行点击）。测试用它证明等待存在，
// 而不是靠墙钟间接推断。为 nil 时零开销。
var voteReadyWaitObserver atomic.Value // func(phase string)

// SetVoteReadyWaitObserverForTest 注入 clickVote 的等待观察点（测试专用）。
func SetVoteReadyWaitObserverForTest(fn func(phase string)) {
	if fn == nil {
		voteReadyWaitObserver = atomic.Value{}
		return
	}
	voteReadyWaitObserver.Store(fn)
}

func notifyVoteReadyWait(phase string) {
	if fn, ok := voteReadyWaitObserver.Load().(func(string)); ok && fn != nil {
		fn(phase)
	}
}

// voteTriggerText 是 R123 起的**非弱证据**投票触发词：keyword.ac 置信度 0.80 → 80 分，
// 落在复核档（50 ≤ score < 85）且 ≥ voteMinEvidenceScore(60) → 仍发起投票。
// R123 方案 A 后弱证据（score=50 单信号，如短词试探首次命中）不再开票，投票机制类
// 黑盒用例因此改用本触发词，聚焦点击/阈值/裁决语义本身。
const voteTriggerText = "微信"

// startVoteFixture 用非弱证据触发一次投票卡片（调用方随后用 h.voteMsgID() 等断言）。
func (h *harness) startVoteFixture(userID int64, userName string) {
	h.sendGroup(h.chat, userID, userName, voteTriggerText)
}

// clickVote 让点击者先满足投票资格再点击（管理员同样可投）。
//
// R118 第二轮：点击前必须等投票**登记完成**（消息 ID 回填进状态/索引）——发送 lane 与
// 状态回填之间有窗口，满载时被放大；此时点击会被判"该投票已过期"，导致票数永远凑不满
// （verifier 观察到的 vote 族满载假红根因）。
// R119：等待过程通过 voteReadyWaitObserver 暴露（确定性地证明"等待被调用"）。
func (h *harness) clickVote(userID int64, data string, voteMsgID int, chatID int64) {
	h.makeEligibleVoter(userID)
	if voteMsgID > 0 {
		notifyVoteReadyWait("enter")
		if !h.waitFor("投票可点击", 3*time.Second, func() bool {
			return moderation.VoteReadyForTest(chatID, voteMsgID)
		}) {
			h.t.Logf("[blackbox] 投票 %d 未在预算内登记完成，点击可能被拒", voteMsgID)
		}
		notifyVoteReadyWait("ready")
	}
	h.clickCallback(userID, data, voteMsgID, chatID)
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

// callsInChat 只返回**归属本轮用例**（chat_id == h.chat）的指定方法调用。
// 负向断言必须用它：跨群同步/迟到任务可能对固定群 A/B/C 或其它 chat 发调用，
// 那些不属于本轮的语义（R118 第二轮：verifier 指出负向断言需按归属判定）。
func (h *harness) callsInChat(method string, chatID int64) []tgCall {
	want := strconv.FormatInt(chatID, 10)
	var out []tgCall
	for _, c := range h.mock.callsOf(method) {
		if c.Params["chat_id"] == want {
			out = append(out, c)
		}
	}
	return out
}

// callsForUser 只返回针对**指定 user_id** 的方法调用（跨群同步等按用户归属判定，
// 群 A/B/C 是固定共享群、无法按 chat 区分归属）。
func (h *harness) callsForUser(method string, userID int64) []tgCall {
	want := strconv.FormatInt(userID, 10)
	var out []tgCall
	for _, c := range h.mock.callsOf(method) {
		if c.Params["user_id"] == want {
			out = append(out, c)
		}
	}
	return out
}

// calledForUser 针对指定 user_id 是否发生过该方法调用。
func (h *harness) calledForUser(method string, userID int64) bool {
	return len(h.callsForUser(method, userID)) > 0
}

// calledInChat 本轮用例的 chat 上是否发生过该方法调用。
func (h *harness) calledInChat(method string, chatID int64) bool {
	return len(h.callsInChat(method, chatID)) > 0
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

// drainGlobalQueues 等待全局队列进入可交接状态。返回是否在超时内达成
// （调用方只记录日志：这是隔离的第二道防线，不是断言）。
//
// 动作队列要求彻底排空：迟到的封禁/禁言任务会被下一个用例的 worker 用新 bot
// 句柄发出，污染新 mock 的调用计数。删除队列只要求"无在飞任务"——bot 消息的
// 自动删除本来就排期在 20 秒之后，要求 Pending==0 会让每个用例都白等超时。
func drainGlobalQueues(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		action := tgapi.ActionQueueMetricsSnapshot()
		deleted := tgapi.DeleteQueueMetricsSnapshot()
		if action.Pending == 0 && action.InFlight == 0 && deleted.InFlight == 0 {
			return true
		}
		// R118 保留：队列空闲探针的**轮询间隔**（条件驱动循环，非固定等待）。
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// waitFor 轮询直到条件成立（AI worker 异步处理用）
// globalDrainClean 记录"上一个用例的清理是否确认排空"。为 true 时用例前的 quiesce
// 屏障只需一次轻量确认（无负载下把屏障成本从 ~300ms/用例 降到 ~25ms/用例）；
// 清理报告未排空（满载下常见）时，下一个用例走完整的连续探测屏障。
var globalDrainClean atomic.Bool

// ── 负载自适应预算（R118 第二轮） ──────────────────────────
//
// verifier 在同一压满手法下证明：仅把固定 sleep 换成"有界条件等待"**不能**消除满载假红
// （R117 4/6、R118 4/6），因为边界值（3s waitFor、5s/2s settle）本身仍是墙上时钟，CPU 饥饿
// 时同样被击穿。因此所有条件等待与静默窗口都按当前负载**伸缩**：

// hardBudgetCap 是所有条件等待/静默的硬上限：远大于生产容忍度，只用于防止实现错误导致挂死。
const hardBudgetCap = 25 * time.Second

// loadScale 返回当前 CPU 负载系数（1.0 = 空闲）：
//
//	scale = clamp(1 + 1.5 × loadavg1 / NumCPU, 1, 6)
//
// 读 /proc/loadavg 的 1 分钟均值（Linux）；读不到（非 Linux/容器限制）时退化为 1.0。
// 例：4 核负载 ≈4 → scale≈2.5（3s 预算→7.5s）；8 核跑满 → ≈2.5；空闲 → 1.0。
func loadScale() float64 {
	cpus := float64(runtime.NumCPU())
	if cpus < 1 {
		cpus = 1
	}
	load := 0.0
	if raw, err := os.ReadFile("/proc/loadavg"); err == nil {
		if fields := strings.Fields(string(raw)); len(fields) > 0 {
			if v, err := strconv.ParseFloat(fields[0], 64); err == nil && v > 0 {
				load = v
			}
		}
	}
	scale := 1 + 1.5*load/cpus
	if scale < 1 {
		scale = 1
	}
	if scale > 6 {
		scale = 6
	}
	return scale
}

// scaledBudget 把用例给出的基准预算按当前负载放大，并夹到 hardBudgetCap。
func scaledBudget(base time.Duration) time.Duration {
	d := time.Duration(float64(base) * loadScale())
	if d > hardBudgetCap {
		d = hardBudgetCap
	}
	return d
}

// scaledQuiet 按负载放大的静默窗口（基准 150ms，上限 1.5s）。
func scaledQuiet() time.Duration {
	q := time.Duration(float64(150*time.Millisecond) * loadScale())
	if q > 1500*time.Millisecond {
		q = 1500 * time.Millisecond
	}
	return q
}

// waitFor 是包级条件等待（20–25ms 轮询，直到条件成立或超时）。
// R118：所有"等链路跑完再断言"都必须走这里；预算按负载自适应放大（scaledBudget），
// 因此不再需要、也不允许用固定 time.Sleep 猜时长。
func waitFor(t *testing.T, desc string, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	budget := scaledBudget(timeout)
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(25 * time.Millisecond) // 轮询间隔（条件驱动，非固定等待）
	}
	log.Printf("[blackbox] 等待超时: %s（基准 %s，按负载放大后 %s，loadScale=%.2f）", desc, timeout, budget, loadScale())
	return false
}

func (h *harness) waitFor(desc string, timeout time.Duration, cond func() bool) bool {
	h.t.Helper()
	return waitFor(h.t, desc, timeout, cond)
}

// settle 等到"链路真正稳定"之后再做断言（R118：替代固定 time.Sleep）：
//  1. 跨群封禁扇出 goroutine 完成入队（punish.WaitSyncBanFanout）；
//  2. 全局 action/delete 队列 in-flight 归零（drainGlobalQueues）；
//  3. 一个**短静默窗口**（quietWindow）内 mock 无新调用、且队列仍为空。
//
// 语义是"条件驱动 + 静默确认"，不是"睡固定时长"：条件已满足时按窗口大小提前返回，
// 主要用途是**负向断言**（"本应零动作"）——先确认没有任何在飞工作，再断言"确实没有动作"。
func (h *harness) settle(t *testing.T) {
	t.Helper()
	if !punish.WaitSyncBanFanout(scaledBudget(5 * time.Second)) {
		log.Printf("[blackbox] settle: 跨群扇出未在预算内完成入队")
	}
	if !drainGlobalQueues(scaledBudget(2 * time.Second)) {
		log.Printf("[blackbox] settle: 全局队列未在预算内排空: action=%+v delete=%+v",
			tgapi.ActionQueueMetricsSnapshot(), tgapi.DeleteQueueMetricsSnapshot())
	}
	quiet := scaledQuiet()
	deadline := time.Now().Add(scaledBudget(4 * time.Second))
	last := h.mock.callCount()
	for time.Now().Before(deadline) {
		// 静默窗口本身必须计时：窗口内没有任何新活动才算"稳定"。
		time.Sleep(quiet)
		if current := h.mock.callCount(); current != last {
			last = current
			continue
		}
		if globalQueuesIdle() {
			return
		}
	}
	log.Printf("[blackbox] settle: 预算内未观察到静默窗口: action=%+v delete=%+v send=%d",
		tgapi.ActionQueueMetricsSnapshot(), tgapi.DeleteQueueMetricsSnapshot(), sendQueuePending())
}

// globalQueuesIdle 报告全局副作用队列是否全部空闲（action/delete/send）。
func sendQueuePending() int {
	pending, _ := tgapi.SendQueueMetricsSnapshot()
	return pending
}

// globalQueuesIdle 沿用 drainGlobalQueues 的既有判据（R113 起验证有效）：
// action 队列无 pending/in-flight、delete 队列无 in-flight、发送队列无积压。
// 刻意**不要求** `delete.Pending == 0`：删除队列会为"已完成但保留簿记/带退避重试"
// 的条目保留 pending 计数（实测恒为 ≥1），把它当"未空闲"会让所有等待烧光预算。
func globalQueuesIdle() bool {
	action := tgapi.ActionQueueMetricsSnapshot()
	deleted := tgapi.DeleteQueueMetricsSnapshot()
	return action.Pending == 0 && action.InFlight == 0 &&
		deleted.InFlight == 0 && sendQueuePending() == 0
}

// quiesceOnce 反复探测直到"连续 stable 次空闲"，或预算耗尽。
// 这是 quiesce 屏障与 settle 的共同内核：判据是**探针无变化**，不是固定时长。
func quiesceOnce(budget time.Duration, stable int, idle func() bool, onProbe func()) {
	deadline := time.Now().Add(budget)
	quiet := scaledQuiet()
	streak := 0
	for time.Now().Before(deadline) {
		if idle() {
			streak++
			if streak >= stable {
				return
			}
		} else {
			streak = 0
		}
		if onProbe != nil {
			onProbe()
		}
		time.Sleep(quiet)
	}
}

// quiesceGlobalState 是**用例开始前的屏障**：在建夹具/安装新 bot 之前，等跨群扇出、
// action/delete/send 队列与"迟到入队"的残余活动全部静默（连续 2 次探针空闲 + 静默窗口）。
//
// 关键：必须在 newHarness 里**尽早**调用——一旦本轮把进程级 actionBot 换成新 bot，
// 上一轮残留任务就会用新句柄发到本轮 mock，污染本轮的负向断言（verifier 观测到的
// "0.15s 就失败"就是这一类）。屏障把这类迟到动作挡在本轮断言窗口之外。
func quiesceGlobalState(t *testing.T) {
	t.Helper()
	start := time.Now()
	punish.WaitSyncBanFanout(scaledBudget(5 * time.Second))
	if globalDrainClean.Load() && globalQueuesIdle() {
		// 上一次清理已确认排空且此刻队列空闲 → 轻量确认即可（省掉静默窗口）。
		return
	}
	quiesceOnce(scaledBudget(6*time.Second), 2, globalQueuesIdle, nil)
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		log.Printf("[blackbox] quiesce 屏障耗时 %s（loadScale=%.2f）action=%+v delete=%+v send=%d",
			elapsed.Truncate(time.Millisecond), loadScale(),
			tgapi.ActionQueueMetricsSnapshot(), tgapi.DeleteQueueMetricsSnapshot(), sendQueuePending())
	}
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
// resetCalls 清空 mock 调用计数。R118 第二轮：清空前先 settle——否则在飞/迟到的动作
// 会在清零之后落地，被后续的负向断言误判为"本轮发生了动作"。
func (h *harness) resetCalls() {
	h.settle(h.t)
	h.mock.mu.Lock()
	h.mock.calls = nil
	h.mock.mu.Unlock()
}

var _ = tgapi.MutePermissions // 保持 import
