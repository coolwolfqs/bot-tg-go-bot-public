package tgapi

// R113 A2：后台 lane 的 panic 隔离测试。
//
// 背景：Go 语义下任一 goroutine 的未恢复 panic 会终止整个进程
// （tg-bot-go.service 被 systemd 重启，13 个群在重启窗口内失去审核）。
// 动作/删除 lane 还没有 defer Unlock，只加 recover 会让 in-flight 认领
// 永久卡死——因此恢复后必须释放认领并重排重试。
//
// 注入方式：向 HTTP 传输层注入确定性 panic（panicToggleTransport），
// 断言"panic 后 lane 仍能继续消费下一条任务"。

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// panicToggleTransport 在 panicking=true 时对任何请求 panic，否则走真实传输。
type panicToggleTransport struct{ panicking atomic.Bool }

func (t *panicToggleTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.panicking.Load() {
		panic("injected transport panic (lane recovery test)")
	}
	return http.DefaultTransport.RoundTrip(req)
}

func waitLaneCondition(t *testing.T, desc string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", desc)
}

func okTelegramServer(t *testing.T, hits *int32) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			atomic.AddInt32(hits, 1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":7,"chat":{"id":-100}}}`))
	}))
	t.Cleanup(server.Close)
	return server
}

// TestSendQueueLaneSurvivesTaskPanic：发送 lane 单条任务 panic 后继续消费。
func TestSendQueueLaneSurvivesTaskPanic(t *testing.T) {
	var hits int32
	server := okTelegramServer(t, &hits)

	tr := &panicToggleTransport{}
	tr.panicking.Store(true)
	bot := &tgbotapi.BotAPI{Token: "123:tok", Client: &http.Client{Transport: tr}}
	bot.SetAPIEndpoint(server.URL + "/bot%s/%s")

	ch := make(chan textTask, 8)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		textWorkerLoop(0, ch, stop)
	}()
	defer func() {
		close(stop)
		<-done
	}()

	// 第 1 条：传输层 panic → lane 必须恢复而不是终止进程。
	ch <- textTask{bot: bot, chatID: -100, text: "injected-panic"}
	// 第 2 条：恢复后仍必须被消费。
	tr.panicking.Store(false)
	ch <- textTask{bot: bot, chatID: -100, text: "after-panic"}

	waitLaneCondition(t, "发送 lane 在 panic 后停止消费", 3*time.Second, func() bool {
		return atomic.LoadInt32(&hits) > 0
	})
}

// TestActionWorkerLaneSurvivesTaskPanic：动作 lane panic 后释放认领并可继续消费。
func TestActionWorkerLaneSurvivesTaskPanic(t *testing.T) {
	server := okTelegramServer(t, nil)
	t.Setenv("TGAPI_ENDPOINT", server.URL)

	path := filepath.Join(t.TempDir(), "action_outbox.jsonl")
	t.Setenv("ACTION_OUTBOX_PATH", path)
	t.Setenv("ACTION_DLQ_PATH", filepath.Join(filepath.Dir(path), "action-dlq.jsonl"))
	resetActionQueueForTest(path)

	tr := &panicToggleTransport{}
	tr.panicking.Store(true)
	origClient := apiClient
	apiClient = &http.Client{Timeout: 2 * time.Second, Transport: tr}

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		actionWorkerLoop(0, stop)
	}()
	defer func() {
		close(stop)
		<-done
		apiClient = origClient
	}()

	now := time.Now().Unix()
	panickedKey := actionKey(ActionRestrict, -100, 91001)
	enqueueAction(&tgbotapi.BotAPI{Token: "123:tok"}, &actionTask{
		ChatID: -100, UserID: 91001, Type: ActionRestrict, Source: "panic-test", CreatedAt: now, NextAt: now,
	})

	// R114 §2：panic 后释放 in-flight 认领，并把任务移出活跃队列（写 DLQ，
	// 不再重试）——panic 可能发生在副作用已发生之后，重试会重复执行。
	waitLaneCondition(t, "panic 后释放认领并死信化", 3*time.Second, func() bool {
		actionMu.Lock()
		defer actionMu.Unlock()
		return !actionInflight[panickedKey] && actionTasks[panickedKey] == nil
	})
	if got := ActionQueueMetricsSnapshot().InFlight; got != 0 {
		t.Fatalf("panic 后不应残留 in-flight 认领, got %d", got)
	}

	// lane 仍能继续消费：放行传输层后入队第二个任务并等它成功出队。
	tr.panicking.Store(false)
	okKey := actionKey(ActionBan, -100, 91002)
	enqueueAction(nil, &actionTask{ChatID: -100, UserID: 91002, Type: ActionBan, Source: "after-panic", CreatedAt: now, NextAt: now})
	waitLaneCondition(t, "动作 lane 在 panic 后停止消费", 3*time.Second, func() bool {
		actionMu.Lock()
		defer actionMu.Unlock()
		return actionTasks[okKey] == nil && !actionInflight[okKey]
	})
}

// TestDeleteWorkerLaneSurvivesTaskPanic：删除 lane panic 后释放认领并可继续消费。
func TestDeleteWorkerLaneSurvivesTaskPanic(t *testing.T) {
	server := okTelegramServer(t, nil)
	t.Setenv("TGAPI_ENDPOINT", server.URL)

	path := filepath.Join(t.TempDir(), "delete_outbox.jsonl")
	t.Setenv("DELETE_OUTBOX_PATH", path)
	resetDeleteQueueForTest(path)

	tr := &panicToggleTransport{}
	tr.panicking.Store(true)
	origClient := deleteClient
	deleteClient = &http.Client{Timeout: 2 * time.Second, Transport: tr}

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		deleteWorkerLoop(0, stop)
	}()
	defer func() {
		close(stop)
		<-done
		deleteClient = origClient
	}()

	bot := &tgbotapi.BotAPI{Token: "123:tok"}
	panickedKey := deleteKey(-100, 4242)
	enqueueDeleteAt(bot, -100, 4242, DeleteReasonModeration, time.Now())

	waitLaneCondition(t, "panic 后释放 in-flight 认领并重排", 3*time.Second, func() bool {
		deleteMu.Lock()
		defer deleteMu.Unlock()
		task := deleteTasks[panickedKey]
		return !deleteInflight[panickedKey] && task != nil && task.Attempts >= 1
	})

	tr.panicking.Store(false)
	okKey := deleteKey(-100, 4243)
	enqueueDeleteAt(bot, -100, 4243, DeleteReasonModeration, time.Now())
	waitLaneCondition(t, "删除 lane 在 panic 后停止消费", 3*time.Second, func() bool {
		deleteMu.Lock()
		defer deleteMu.Unlock()
		return deleteTasks[okKey] == nil && !deleteInflight[okKey]
	})
}
