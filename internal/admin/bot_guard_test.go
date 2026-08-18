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
			result = map[string]interface{}{"status": "member", "user": map[string]interface{}{"id": 990002, "is_bot": true}}
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": result})
	}))
	defer server.Close()
	t.Setenv("ACTION_OUTBOX_PATH", t.TempDir()+"/actions.jsonl")

	bot, err := tgbotapi.NewBotAPIWithClient("990000:test", server.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatalf("create test bot: %v", err)
	}
	user := &tgbotapi.User{ID: 990002, IsBot: true, FirstName: "待审 bot"}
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
	user := &tgbotapi.User{ID: 990004, IsBot: true, FirstName: "管理员 bot"}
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
