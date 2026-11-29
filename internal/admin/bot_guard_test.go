package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

func TestBotGateRechecksAfterDelayAndQueuesPermanentBan(t *testing.T) {
	oldDelay := botAdminRecheckDelay
	botAdminRecheckDelay = 15 * time.Millisecond
	defer func() { botAdminRecheckDelay = oldDelay }()
	ResetBotGateForTest()
	defer ResetBotGateForTest()

	chatID := int64(-10099001)
	oldConfig := common.GetConfig()
	common.SetConfig(&common.Config{ManagedGroups: []common.GroupEntry{{ID: chatID, Name: "测试群"}}})
	defer common.SetConfig(oldConfig)

	var mu sync.Mutex
	var methods []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := path.Base(r.URL.Path)
		mu.Lock()
		methods = append(methods, method)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		var result interface{} = map[string]interface{}{}
		switch method {
		case "getMe":
			result = map[string]interface{}{"id": 990001, "is_bot": true, "first_name": "gatebot"}
		case "getChatMember":
			result = map[string]interface{}{"status": "member", "user": map[string]interface{}{"id": 991002, "is_bot": true}}
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": result})
	}))
	defer server.Close()
	t.Setenv("ACTION_OUTBOX_PATH", tolerantTempDir(t)+"/actions.jsonl")

	bot, err := tgbotapi.NewBotAPIWithClient("990000:test", server.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatalf("create test bot: %v", err)
	}
	user := &tgbotapi.User{ID: 991002, IsBot: true, FirstName: "待审 bot"}
	HandleChatMember(bot, &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: chatID, Type: "supergroup"},
		OldChatMember: tgbotapi.ChatMember{Status: "left", User: user},
		NewChatMember: tgbotapi.ChatMember{Status: "member", User: user},
	})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		banned := false
		queried := false
		for _, method := range methods {
			queried = queried || method == "getChatMember"
			banned = banned || method == "banChatMember"
		}
		mu.Unlock()
		if queried && banned {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("non-admin bot was not rechecked and permanently banned; methods=%v", methods)
}

func TestBotGateCancelsRecheckWhenPromoted(t *testing.T) {
	oldDelay := botAdminRecheckDelay
	botAdminRecheckDelay = 15 * time.Millisecond
	defer func() { botAdminRecheckDelay = oldDelay }()
	ResetBotGateForTest()
	defer ResetBotGateForTest()

	chatID := int64(-10099002)
	oldConfig := common.GetConfig()
	common.SetConfig(&common.Config{ManagedGroups: []common.GroupEntry{{ID: chatID, Name: "测试群"}}})
	defer common.SetConfig(oldConfig)

	var mu sync.Mutex
	var methods []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		methods = append(methods, path.Base(r.URL.Path))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		result := map[string]interface{}{"id": 990003, "is_bot": true, "first_name": "gatebot"}
		if path.Base(r.URL.Path) != "getMe" {
			result = map[string]interface{}{}
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": result})
	}))
	defer server.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("990000:test", server.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatalf("create test bot: %v", err)
	}
	user := &tgbotapi.User{ID: 991004, IsBot: true, FirstName: "管理员 bot"}
	HandleChatMember(bot, &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: chatID, Type: "supergroup"},
		OldChatMember: tgbotapi.ChatMember{Status: "left", User: user},
		NewChatMember: tgbotapi.ChatMember{Status: "member", User: user},
	})
	HandleChatMember(bot, &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: chatID, Type: "supergroup"},
		OldChatMember: tgbotapi.ChatMember{Status: "member", User: user},
		NewChatMember: tgbotapi.ChatMember{Status: "administrator", User: user},
	})
	time.Sleep(80 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	for _, method := range methods {
		if method == "getChatMember" || method == "banChatMember" {
			t.Fatalf("promotion should cancel delayed recheck, got %s in %v", method, methods)
		}
	}
}

// R117：ResetBotGateForTest 必须 join 住"已触发但仍在飞行"的复查。
//
// 旧实现只 Stop() 定时器：对已触发的定时器 Stop() 返回 false，复查 goroutine 会
// 继续用旧 bot 句柄/旧配置/旧 outbox 路径跑完，跨到下一个用例
// （TEST_FLAKINESS_2026-10-18.md §2.3）。本测试用阻塞的 getChatMember 制造在飞复查，
// 断言 Reset 不会提前返回，并在放行后正常返回且状态已清空。
func TestBotGateResetJoinsInFlightRecheck(t *testing.T) {
	oldDelay := botAdminRecheckDelay
	botAdminRecheckDelay = 10 * time.Millisecond
	defer func() { botAdminRecheckDelay = oldDelay }()
	ResetBotGateForTest()
	defer ResetBotGateForTest()

	chatID := int64(-10099003)
	userID := int64(991005)
	oldConfig := common.GetConfig()
	common.SetConfig(&common.Config{ManagedGroups: []common.GroupEntry{{ID: chatID, Name: "测试群"}}})
	defer common.SetConfig(oldConfig)
	t.Setenv("ACTION_OUTBOX_PATH", tolerantTempDir(t)+"/actions.jsonl")

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var enteredOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := path.Base(r.URL.Path)
		if method == "getChatMember" {
			enteredOnce.Do(func() { close(entered) })
			<-release // 卡住复查，制造"已触发且仍在飞"
		}
		w.Header().Set("Content-Type", "application/json")
		result := interface{}(map[string]interface{}{})
		switch method {
		case "getMe":
			result = map[string]interface{}{"id": 990006, "is_bot": true, "first_name": "gatebot"}
		case "getChatMember":
			result = map[string]interface{}{"status": "member", "user": map[string]interface{}{"id": userID, "is_bot": true}}
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": result})
	}))
	defer server.Close()

	bot, err := tgbotapi.NewBotAPIWithClient("990000:test", server.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatalf("create test bot: %v", err)
	}
	user := &tgbotapi.User{ID: userID, IsBot: true, FirstName: "待审 bot"}
	HandleChatMember(bot, &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: chatID, Type: "supergroup"},
		OldChatMember: tgbotapi.ChatMember{Status: "left", User: user},
		NewChatMember: tgbotapi.ChatMember{Status: "member", User: user},
	})

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("复查未在 2s 内开始（测试夹具失效）")
	}

	done := make(chan struct{})
	go func() {
		ResetBotGateForTest()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("ResetBotGateForTest 未等待在飞复查，提前返回（跨用例泄漏风险）")
	case <-time.After(150 * time.Millisecond):
	}

	close(release) // 放行复查
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("ResetBotGateForTest 未能在复查结束后返回")
	}
	if botGateTracked(chatID, userID) {
		t.Fatal("reset 后 bot gate 状态应已清空")
	}
	if !botGateRechecksIdleForTest() {
		t.Fatal("reset 后不应仍有在飞复查")
	}
}
