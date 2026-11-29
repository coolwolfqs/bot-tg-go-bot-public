package moderation

// R119：把 R118 定位到的"投票点击竞态"做成**确定性单测**（不依赖负载、不依赖 sleep）。
//
// 事实（R118 §1b）：`startVoteWithTrace` 同步创建 `votes[key]`，但 `state.MessageID` 与
// `voteMsgIndex` 由发送 lane 在 Telegram 返回消息 ID 之后回填；回填前
// `findVoteKeyByMsg` 查不到 → 回调被判「该投票已过期」→ 票数永远凑不满。
//
// 本文件用**闸门式 mock**（卡片响应被 channel 阻塞）确定性地制造"已发出、未回填"的窗口，
// 用**回填 hook**（SetVoteBackfillHookForTest）确定性地等待回填完成——全程无 sleep 轮询。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/admission"
	"tg-go-bot/internal/common"
)

const (
	voteRegChat   = int64(-100770001)
	voteRegTarget = int64(900001)
	voteRegVoter  = int64(900002)
	fallbackVoter = int64(900005)
	voteRegCardID = 4242
)

// gatedTGMock 是可控 Telegram mock：投票卡片的 sendMessage 响应被闸门阻塞，
// 从而让"卡片已记录（mock 已分配 message_id）但业务侧尚未回填"这一窗口可被确定性地检查。
type gatedTGMock struct {
	srv      *httptest.Server
	started  chan struct{} // 卡片发送已开始（尚未响应）
	release  chan struct{} // 关闭 → 放行卡片响应
	acks     chan string   // answerCallbackQuery 的 text
	marks    chan struct{} // editMessageReplyMarkup（票数显示更新）
	startOne sync.Once
}

func newGatedTGMock(t *testing.T) *gatedTGMock {
	t.Helper()
	m := &gatedTGMock{
		started: make(chan struct{}),
		release: make(chan struct{}),
		acks:    make(chan string, 16),
		marks:   make(chan struct{}, 16),
	}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		segs := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		method := segs[len(segs)-1]
		body, _ := readAllBody(r)
		// tgbotapi 大部分方法用 form-urlencoded 发送（JSON 仅个别路径），两种都解析——
		// 否则卡片文本取不到，"闸门"永远不会触发（黑盒 mock 同样两种都处理）。
		params := map[string]string{}
		if len(body) > 0 {
			if strings.Contains(r.Header.Get("Content-Type"), "json") {
				var jm map[string]interface{}
				if json.Unmarshal(body, &jm) == nil {
					for k, v := range jm {
						if sv, ok := v.(string); ok {
							params[k] = sv
						} else {
							params[k] = fmt.Sprint(v)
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
		text := params["text"]

		w.Header().Set("Content-Type", "application/json")
		switch {
		case method == "sendMessage" && strings.Contains(text, "内容审核投票"):
			// 卡片发送：记录已发生（真实 mock 会在响应前分配 message_id），然后阻塞。
			m.startOne.Do(func() { close(m.started) })
			<-m.release
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": map[string]interface{}{
				"message_id": voteRegCardID, "chat": map[string]interface{}{"id": voteRegChat}, "text": text,
			}})
		case method == "getMe":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": map[string]interface{}{
				"id": 777000, "is_bot": true, "first_name": "votebot", "username": "votebot",
			}})
		case method == "answerCallbackQuery":
			cbText := params["text"]
			select {
			case m.acks <- cbText:
			default:
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": true})
		case method == "editMessageReplyMarkup":
			select {
			case m.marks <- struct{}{}:
			default:
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": map[string]interface{}{"message_id": voteRegCardID}})
		case method == "sendMessage":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": map[string]interface{}{
				"message_id": 5000, "chat": map[string]interface{}{"id": voteRegChat},
			}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": map[string]interface{}{}})
		}
	}))
	t.Cleanup(func() {
		// 幂等放行闸门，避免发送 lane 永久阻塞影响后续用例。
		select {
		case <-m.release:
		default:
			close(m.release)
		}
		m.srv.Close()
	})
	return m
}

func readAllBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	defer r.Body.Close()
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for {
		n, err := r.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			return buf, nil
		}
	}
}

// setupVoteRegistrationTest 准备一个确定性的投票环境（隔离全局状态 + 让点击者满足投票资格），
// 返回闸门 mock 与指向它的 bot。
func setupVoteRegistrationTest(t *testing.T) (*gatedTGMock, *tgbotapi.BotAPI) {
	t.Helper()
	ResetVotesForTest()
	ResetVoteStartStateForTest() // R121 P2：发起点限流状态也是进程级
	resetVoteRateForTest()
	admission.ResetForTest()
	t.Cleanup(func() {
		SetVoteBackfillHookForTest(nil)
		ResetVotesForTest()
		ResetVoteStartStateForTest()
		resetVoteRateForTest()
		admission.ResetForTest()
	})
	previous := common.GetConfig()
	common.SetConfig(&common.Config{ManagedGroups: []common.GroupEntry{{ID: voteRegChat, Name: "投票测试群"}}})
	t.Cleanup(func() { common.SetConfig(previous) })
	t.Setenv("ACTION_OUTBOX_PATH", t.TempDir()+"/action_outbox.jsonl")
	t.Setenv("DELETE_OUTBOX_PATH", t.TempDir()+"/delete_outbox.jsonl")

	SeedFirstSeenForTest(voteRegVoter, time.Now().Add(-30*24*time.Hour))
	admission.MarkVerifiedForTest(voteRegVoter)

	mock := newGatedTGMock(t)
	bot, err := tgbotapi.NewBotAPIWithClient("123456:votetest", mock.srv.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatalf("创建测试 bot 失败: %v", err)
	}
	return mock, bot
}

func clickVoteForTest(t *testing.T, bot *tgbotapi.BotAPI, chatID, voterID int64, data string, cardID int) {
	t.Helper()
	handled := HandleVote(bot, &tgbotapi.CallbackQuery{
		ID:   "cb-test",
		Data: data,
		From: &tgbotapi.User{ID: voterID, FirstName: "群友"},
		Message: &tgbotapi.Message{
			MessageID: cardID,
			Chat:      &tgbotapi.Chat{ID: chatID, Type: "supergroup"},
		},
	})
	if !handled {
		t.Fatal("投票回调应被处理（拒绝也是处理）")
	}
}

// 契约守护核心：未回填 → 不可就绪、lookup 失败、点击被拒且票数不变；
// 回填后 → 就绪、lookup 成功、点击计入 +1。全程用 channel/hook 同步，无 sleep 轮询。
func TestVoteRegistrationGateIsDeterministic(t *testing.T) {
	mock, bot := setupVoteRegistrationTest(t)

	backfilled := make(chan struct{})
	var backfillOnce sync.Once
	SetVoteBackfillHookForTest(func() { backfillOnce.Do(func() { close(backfilled) }) })

	StartVote(bot, voteRegChat, voteRegTarget, "老号", 555, "洗咪", "")

	// ① 卡片发送已开始（mock 已记录）但被闸门阻塞 → 回填尚未发生。
	<-mock.started
	if VoteReadyForTest(voteRegChat, voteRegCardID) {
		t.Fatal("未回填时 VoteReadyForTest 必须为 false")
	}
	if findVoteKeyByMsg(voteRegChat, voteRegCardID) != "" {
		t.Fatal("未回填时 findVoteKeyByMsg 必须为空")
	}

	// ② 未回填时点击 → 被拒（提示"该投票已过期"）且票数不变。
	clickVoteForTest(t, bot, voteRegChat, voteRegVoter, "vote_spam", voteRegCardID)
	select {
	case text := <-mock.acks:
		if text != "该投票已过期" {
			t.Fatalf("未回填时的点击提示应为「该投票已过期」, got %q", text)
		}
	case <-time.After(3 * time.Second): // 安全网（非同步机制：同步靠 channel）
		t.Fatal("未收到未回填点击的拒绝提示")
	}
	if spam, clean, open := VoteCountsForTest(voteRegChat, voteRegTarget); spam != 0 || clean != 0 || !open {
		t.Fatalf("被拒点击不得改变票数: spam=%d clean=%d open=%v", spam, clean, open)
	}

	// ③ 放行卡片响应 → 确定性等待回填 hook → 就绪。
	close(mock.release)
	select {
	case <-backfilled:
	case <-time.After(3 * time.Second):
		t.Fatal("回填未在安全网内完成")
	}
	if !VoteReadyForTest(voteRegChat, voteRegCardID) {
		t.Fatal("回填后 VoteReadyForTest 必须为 true")
	}
	if findVoteKeyByMsg(voteRegChat, voteRegCardID) == "" {
		t.Fatal("回填后 findVoteKeyByMsg 必须成功")
	}

	// ④ 回填后点击 → 计入 +1（票数显示更新为同步点）。
	clickVoteForTest(t, bot, voteRegChat, voteRegVoter, "vote_spam", voteRegCardID)
	select {
	case <-mock.marks:
	case <-time.After(3 * time.Second):
		t.Fatal("回填后的点击未产生票数更新（可能被误判为过期）")
	}
	if spam, clean, open := VoteCountsForTest(voteRegChat, voteRegTarget); spam != 1 || clean != 0 || !open {
		t.Fatalf("回填后点击应计入 spam=1, got spam=%d clean=%d open=%v", spam, clean, open)
	}
}

// 契约守护：就绪判定与回调可处理判定**同源**（都经由 findVoteKeyByMsg）。
// 若将来有人把回填写成异步却不加就绪判定，或让两者用不同判据，本用例会红。
func TestVoteReadyAndCallbackLookupAreSameSource(t *testing.T) {
	mock, bot := setupVoteRegistrationTest(t)

	// 无任何投票时：对任意消息 ID，就绪判定与 lookup 必须一致（都为 false）。
	for _, id := range []int{0, 1, voteRegCardID, 999999} {
		ready := VoteReadyForTest(voteRegChat, id)
		found := findVoteKeyByMsg(voteRegChat, id) != ""
		if ready != found {
			t.Fatalf("就绪判定与 lookup 判据不同源: id=%d ready=%v found=%v", id, ready, found)
		}
		if ready {
			t.Fatalf("无投票时不应就绪: id=%d", id)
		}
	}

	// 注册并回填一个投票：就绪判定必须随之变 true，且回调被接受（提示非"过期"）。
	backfilled := make(chan struct{})
	var once sync.Once
	SetVoteBackfillHookForTest(func() { once.Do(func() { close(backfilled) }) })
	StartVote(bot, voteRegChat, voteRegTarget, "老号", 556, "洗咪", "")
	close(mock.release)
	select {
	case <-backfilled:
	case <-time.After(3 * time.Second):
		t.Fatal("回填未在安全网内完成")
	}
	if !VoteReadyForTest(voteRegChat, voteRegCardID) || findVoteKeyByMsg(voteRegChat, voteRegCardID) == "" {
		t.Fatal("回填后就绪判定与 lookup 应同时为真")
	}
	clickVoteForTest(t, bot, voteRegChat, voteRegVoter, "vote_spam", voteRegCardID)
	select {
	case text := <-mock.acks:
		if text == "该投票已过期" {
			t.Fatal("就绪后点击不应被判为过期")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("未收到点击确认提示")
	}
	if spam, _, open := VoteCountsForTest(voteRegChat, voteRegTarget); spam != 1 || !open {
		t.Fatalf("就绪后点击应计入, got spam=%d open=%v", spam, open)
	}

	// 关闭投票后：**回调必须被拒**，且票数不再变化。
	//
	// R120（用户批准的唯一行为变更）：`findVoteKeyByMsg` 的 O(n) 兜底分支也检查
	// `!v.IsClosed`，与快路径同判据 → 已关闭投票一律**返回未找到**，回调统一提示
	// 「该投票已过期」；「该投票已结束」只在竞态窗口（lookup 后、再次读取前被关闭）出现。
	votesMu.Lock()
	if v := votes[voteKey(voteRegChat, voteRegTarget)]; v != nil {
		v.IsClosed = true
	}
	votesMu.Unlock()
	if findVoteKeyByMsg(voteRegChat, voteRegCardID) != "" {
		t.Fatal("R120：已关闭投票（即便索引命中快路径）必须返回未找到")
	}
	if VoteReadyForTest(voteRegChat, voteRegCardID) {
		t.Fatal("R120：已关闭投票不得就绪")
	}
	clickVoteForTest(t, bot, voteRegChat, voteRegVoter, "vote_spam", voteRegCardID)
	select {
	case text := <-mock.acks:
		if text != "该投票已过期" {
			t.Fatalf("R120：关闭后点击应统一提示「该投票已过期」, got %q", text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("未收到关闭后点击的提示")
	}
	if _, _, open := VoteCountsForTest(voteRegChat, voteRegTarget); open {
		t.Fatal("关闭后的点击不得让投票重新变为进行中")
	}

	// R120 兜底路径用例：构造"**没有索引条目** + 已关闭"的投票（模拟重启后未建索引的
	// 历史状态），断言 lookup 未找到、未就绪、回调被拒为「该投票已过期」、票数不变。
	fallbackChat, fallbackUser, fallbackCard := int64(-100770002), int64(900003), 4243
	votesMu.Lock()
	votes[voteKey(fallbackChat, fallbackUser)] = &common.VoteState{
		ChatID: fallbackChat, UserID: fallbackUser, MessageID: fallbackCard,
		SpamVotes: map[int64]bool{}, CleanVotes: map[int64]bool{}, AdminVoters: map[int64]bool{},
		IsClosed: true, TickerStopCh: make(chan struct{}),
	}
	votesMu.Unlock()
	if findVoteKeyByMsg(fallbackChat, fallbackCard) != "" {
		t.Fatal("R120：已关闭投票经 O(n) 兜底也必须返回未找到")
	}
	if VoteReadyForTest(fallbackChat, fallbackCard) {
		t.Fatal("R120：已关闭投票经兜底不得就绪")
	}
	clickVoteForTest(t, bot, fallbackChat, fallbackVoter, "vote_spam", fallbackCard)
	select {
	case text := <-mock.acks:
		if text != "该投票已过期" {
			t.Fatalf("R120：兜底命中的已关闭投票应提示「该投票已过期」, got %q", text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("未收到兜底路径点击的提示")
	}
	votesMu.RLock()
	fallbackState := votes[voteKey(fallbackChat, fallbackUser)]
	votesMu.RUnlock()
	if fallbackState == nil || len(fallbackState.SpamVotes) != 0 || len(fallbackState.CleanVotes) != 0 {
		t.Fatalf("兜底路径的关闭投票不得计票: %+v", fallbackState)
	}

	// 阳性对照：**未关闭** + 无索引条目的投票，兜底分支仍应命中（证明该分支仍工作）。
	openChat, openUser, openCard := int64(-100770003), int64(900004), 4244
	votesMu.Lock()
	votes[voteKey(openChat, openUser)] = &common.VoteState{
		ChatID: openChat, UserID: openUser, MessageID: openCard,
		SpamVotes: map[int64]bool{}, CleanVotes: map[int64]bool{}, AdminVoters: map[int64]bool{},
		TickerStopCh: make(chan struct{}),
	}
	votesMu.Unlock()
	if findVoteKeyByMsg(openChat, openCard) == "" || !VoteReadyForTest(openChat, openCard) {
		t.Fatal("未关闭且无索引的投票应仍可经兜底命中（兜底分支未被破坏）")
	}
}
