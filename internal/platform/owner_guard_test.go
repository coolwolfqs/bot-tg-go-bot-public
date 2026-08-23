package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"sync"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

func TestOwnerHasAdminRoleOnlyAcceptsCreatorOrAdministrator(t *testing.T) {
	for _, status := range []string{"creator", "administrator"} {
		if !ownerHasAdminRole(status) {
			t.Fatalf("status %q should be accepted", status)
		}
	}
	for _, status := range []string{"member", "restricted", "left", "kicked", ""} {
		if ownerHasAdminRole(status) {
			t.Fatalf("status %q should be rejected", status)
		}
	}
}

func TestOwnerGuardLeavesWhenOwnerIsNotAdministrator(t *testing.T) {
	const (
		chatID  = int64(-10099011)
		ownerID = int64(100001)
	)
	oldConfig := common.GetConfig()
	common.SetConfig(&common.Config{
		ManagedGroups: []common.GroupEntry{{ID: chatID, Name: "测试群"}},
		OwnerID:       ownerID,
	})
	t.Cleanup(func() { common.SetConfig(oldConfig) })

	var mu sync.Mutex
	ownerStatus := "member"
	leaveCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := path.Base(r.URL.Path)
		mu.Lock()
		status := ownerStatus
		if method == "leaveChat" {
			leaveCalls++
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		result := interface{}(map[string]interface{}{})
		switch method {
		case "getMe":
			result = map[string]interface{}{"id": 777000, "is_bot": true, "username": "guardbot"}
		case "getChatMember":
			result = map[string]interface{}{
				"status": status,
				"user":   map[string]interface{}{"id": ownerID},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": result})
	}))
	defer server.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("990000:test", server.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}

	RefreshOwnerGuardOnce(bot)
	mu.Lock()
	gotLeave := leaveCalls
	mu.Unlock()
	if gotLeave != 1 {
		t.Fatalf("owner status member must trigger one leaveChat, got %d", gotLeave)
	}

	mu.Lock()
	ownerStatus = "administrator"
	leaveCalls = 0
	mu.Unlock()
	RefreshOwnerGuardOnce(bot)
	mu.Lock()
	gotLeave = leaveCalls
	mu.Unlock()
	if gotLeave != 0 {
		t.Fatalf("owner administrator must not trigger leaveChat, got %d", gotLeave)
	}

	mu.Lock()
	ownerStatus = "member"
	leaveCalls = 0
	mu.Unlock()
	handleMyChatMember(bot, &tgbotapi.ChatMemberUpdated{
		Chat: tgbotapi.Chat{ID: chatID, Type: "supergroup", Title: "测试群"},
		NewChatMember: tgbotapi.ChatMember{
			Status: "administrator",
			User:   &tgbotapi.User{ID: 777000, IsBot: true},
		},
	})
	mu.Lock()
	gotLeave = leaveCalls
	mu.Unlock()
	if gotLeave != 1 {
		t.Fatalf("bot join while owner is a normal member must trigger one leaveChat, got %d", gotLeave)
	}
}

func TestOwnerGuardDoesNotLeaveOnUnknownTelegramError(t *testing.T) {
	const (
		chatID  = int64(-10099012)
		ownerID = int64(100001)
	)
	oldConfig := common.GetConfig()
	common.SetConfig(&common.Config{
		ManagedGroups: []common.GroupEntry{{ID: chatID, Name: "网络抖动测试群"}},
		OwnerID:       ownerID,
	})
	t.Cleanup(func() { common.SetConfig(oldConfig) })

	var leaveCalls int
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := path.Base(r.URL.Path)
		if method == "leaveChat" {
			mu.Lock()
			leaveCalls++
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		if method == "getMe" {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"ok":     true,
				"result": map[string]interface{}{"id": 777000, "is_bot": true, "username": "guardbot"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"ok":          false,
			"description": "temporary upstream failure",
		})
	}))
	defer server.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("990000:test", server.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}

	RefreshOwnerGuardOnce(bot)
	mu.Lock()
	gotLeave := leaveCalls
	mu.Unlock()
	if gotLeave != 0 {
		t.Fatalf("unknown Telegram error must not trigger leaveChat, got %d", gotLeave)
	}
}

func TestOwnerMembershipEventLeavesOnDemotion(t *testing.T) {
	const (
		chatID  = int64(-10099013)
		ownerID = int64(100001)
	)
	oldConfig := common.GetConfig()
	common.SetConfig(&common.Config{
		ManagedGroups: []common.GroupEntry{{ID: chatID, Name: "事件测试群"}},
		OwnerID:       ownerID,
	})
	t.Cleanup(func() { common.SetConfig(oldConfig) })

	var leaveCalls int
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path.Base(r.URL.Path) == "leaveChat" {
			mu.Lock()
			leaveCalls++
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"ok":     true,
			"result": map[string]interface{}{"id": 777000, "is_bot": true, "username": "guardbot"},
		})
	}))
	defer server.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("990000:test", server.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}

	handleOwnerChatMember(bot, &tgbotapi.ChatMemberUpdated{
		Chat: tgbotapi.Chat{ID: chatID, Type: "supergroup", Title: "事件测试群"},
		NewChatMember: tgbotapi.ChatMember{
			Status: "member",
			User:   &tgbotapi.User{ID: ownerID, FirstName: "Owner", UserName: "owner"},
		},
	})
	mu.Lock()
	gotLeave := leaveCalls
	mu.Unlock()
	if gotLeave != 1 {
		t.Fatalf("owner demotion event must trigger one leaveChat, got %d", gotLeave)
	}
}
