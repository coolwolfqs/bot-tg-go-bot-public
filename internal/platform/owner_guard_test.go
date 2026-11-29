package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"sync"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

func configureOwnerGuardTestLifecycle(t *testing.T) {
	t.Helper()
	previousConfigPath := common.GetConfigPath()
	common.SetConfigPath("")
	t.Cleanup(func() { common.SetConfigPath(previousConfigPath) })
	t.Setenv("MANAGED_GROUP_REMOVALS_PATH", filepath.Join(t.TempDir(), "managed_group_removals.json"))
	resetManagedGroupRemovalStoreForTest()
	t.Cleanup(resetManagedGroupRemovalStoreForTest)
}

func TestOwnerIsPresentAcceptsAnyGroupMemberRole(t *testing.T) {
	for _, status := range []string{"creator", "administrator", "member"} {
		if !ownerIsPresent(tgbotapi.ChatMember{Status: status}) {
			t.Fatalf("present status %q should be accepted", status)
		}
	}
	if !ownerIsPresent(tgbotapi.ChatMember{Status: "restricted", IsMember: true}) {
		t.Fatal("restricted owner with is_member=true should be accepted")
	}
	for _, member := range []tgbotapi.ChatMember{{Status: "restricted"}, {Status: "left"}, {Status: "kicked"}, {}} {
		if ownerIsPresent(member) {
			t.Fatalf("absent member state %+v should be rejected", member)
		}
	}
}

func TestOwnerGuardLeavesOnlyWhenOwnerIsAbsentAndAllowsUnlistedGroupAdmission(t *testing.T) {
	configureOwnerGuardTestLifecycle(t)
	const (
		chatID  = int64(-10099011)
		ownerID = int64(100000001)
	)
	oldConfig := common.GetConfig()
	previousConfigPath := common.GetConfigPath()
	common.SetConfigPath(filepath.Join(t.TempDir(), "config.json"))
	common.SetConfig(&common.Config{
		ManagedGroups: []common.GroupEntry{{ID: chatID, Name: "测试群"}},
		OwnerID:       ownerID,
	})
	t.Cleanup(func() { common.SetConfig(oldConfig); common.SetConfigPath(previousConfigPath) })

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
	if gotLeave != 0 {
		t.Fatalf("owner status member must be allowed to remain, got %d leaveChat calls", gotLeave)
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
	ownerStatus = "left"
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
		t.Fatalf("bot join while owner is absent must trigger one leaveChat, got %d", gotLeave)
	}

	// The group is intentionally not pre-listed: owner presence authorizes the
	// first admission and AddManagedGroup publishes it into managed config.
	common.SetConfig(&common.Config{OwnerID: ownerID})
	mu.Lock()
	ownerStatus = "member"
	leaveCalls = 0
	mu.Unlock()
	handleMyChatMember(bot, &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: chatID, Type: "supergroup", Title: "新群"},
		NewChatMember: tgbotapi.ChatMember{Status: "administrator", User: &tgbotapi.User{ID: 777000, IsBot: true}},
	})
	if !common.IsManagedGroup(chatID) {
		t.Fatal("owner presence in an unlisted group must authorize initial managed-group registration")
	}
}

func TestOwnerGuardDoesNotLeaveOnUnknownTelegramError(t *testing.T) {
	configureOwnerGuardTestLifecycle(t)
	const (
		chatID  = int64(-10099012)
		ownerID = int64(100000001)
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

func TestOwnerGuardDoesNotLeaveWithoutDurableCompensationIntent(t *testing.T) {
	const (
		chatID  = int64(-10099016)
		ownerID = int64(100000001)
	)
	previousConfig := common.GetConfig()
	previousConfigPath := common.GetConfigPath()
	t.Cleanup(func() {
		common.SetConfig(previousConfig)
		common.SetConfigPath(previousConfigPath)
	})
	common.SetConfigPath("")
	common.SetConfig(&common.Config{
		ManagedGroups: []common.GroupEntry{{ID: chatID, Name: "补偿记录失败测试群"}},
		OwnerID:       ownerID,
	})
	blockedPath := filepath.Join(t.TempDir(), "blocked-removals")
	if err := os.Mkdir(blockedPath, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MANAGED_GROUP_REMOVALS_PATH", blockedPath)
	resetManagedGroupRemovalStoreForTest()
	t.Cleanup(resetManagedGroupRemovalStoreForTest)

	var leaveCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch path.Base(r.URL.Path) {
		case "getMe":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": map[string]interface{}{"id": 777000, "is_bot": true, "username": "guardbot"}})
		case "getChatMember":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": map[string]interface{}{"status": "left", "user": map[string]interface{}{"id": ownerID}}})
		case "leaveChat":
			leaveCalls++
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": true})
		default:
			t.Fatalf("unexpected Telegram method: %s", path.Base(r.URL.Path))
		}
	}))
	defer server.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("990000:test", server.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}

	RefreshOwnerGuardOnce(bot)
	if leaveCalls != 0 {
		t.Fatalf("LeaveChat must not run without a durable compensation intent, got %d calls", leaveCalls)
	}
	if !common.IsManagedGroup(chatID) {
		t.Fatal("failed intent persistence must retain the current managed configuration")
	}
}

func TestOwnerMembershipEventDoesNotLeaveOnAdminDemotionToMember(t *testing.T) {
	configureOwnerGuardTestLifecycle(t)
	const (
		chatID  = int64(-10099013)
		ownerID = int64(100000001)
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
			User:   &tgbotapi.User{ID: ownerID, FirstName: "Mars", UserName: "vodraco"},
		},
	})
	mu.Lock()
	gotLeave := leaveCalls
	mu.Unlock()
	if gotLeave != 0 {
		t.Fatalf("owner becoming a normal member must not trigger leaveChat, got %d", gotLeave)
	}
}

func TestOwnerGuardSuccessfulLeaveRemovesManagedGroupImmediately(t *testing.T) {
	const (
		chatID  = int64(-10099014)
		ownerID = int64(100000001)
	)
	previousConfig := common.GetConfig()
	previousConfigPath := common.GetConfigPath()
	t.Cleanup(func() {
		common.SetConfig(previousConfig)
		common.SetConfigPath(previousConfigPath)
	})

	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	common.SetConfigPath(configPath)
	common.SetConfig(&common.Config{
		ManagedGroups: []common.GroupEntry{{ID: chatID, Name: "立即收敛测试群"}},
		OwnerID:       ownerID,
	})
	if err := common.SaveConfig(configPath); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MANAGED_GROUP_REMOVALS_PATH", filepath.Join(dir, "managed_group_removals.json"))
	resetManagedGroupRemovalStoreForTest()
	t.Cleanup(resetManagedGroupRemovalStoreForTest)

	var leaveCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch path.Base(r.URL.Path) {
		case "getMe":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": map[string]interface{}{"id": 777000, "is_bot": true, "username": "guardbot"}})
		case "getChatMember":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": map[string]interface{}{"status": "left", "user": map[string]interface{}{"id": ownerID}}})
		case "leaveChat":
			leaveCalls++
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": true})
		default:
			t.Fatalf("unexpected Telegram method: %s", path.Base(r.URL.Path))
		}
	}))
	defer server.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("990000:test", server.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}

	RefreshOwnerGuardOnce(bot)
	if leaveCalls != 1 {
		t.Fatalf("expected one successful leave, got %d", leaveCalls)
	}
	if common.IsManagedGroup(chatID) {
		t.Fatal("successful LeaveChat must remove the managed-group config immediately")
	}
	persisted, err := common.LoadJSONConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(persisted.ManagedGroups) != 0 {
		t.Fatalf("persisted config still contains departed bot group: %+v", persisted.ManagedGroups)
	}
	items, err := pendingManagedGroupRemovals()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("completed removal must clear durable compensation record: %+v", items)
	}
}

func TestOwnerGuardRetriesPendingConfigRemovalAfterRestart(t *testing.T) {
	const (
		chatID  = int64(-10099015)
		ownerID = int64(100000001)
	)
	previousConfig := common.GetConfig()
	previousConfigPath := common.GetConfigPath()
	t.Cleanup(func() {
		common.SetConfig(previousConfig)
		common.SetConfigPath(previousConfigPath)
	})

	dir := t.TempDir()
	blockedConfigPath := filepath.Join(dir, "blocked-config")
	if err := os.Mkdir(blockedConfigPath, 0700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "config.json")
	common.SetConfigPath(blockedConfigPath)
	common.SetConfig(&common.Config{
		ManagedGroups: []common.GroupEntry{{ID: chatID, Name: "补偿重试测试群"}},
		OwnerID:       ownerID,
	})
	t.Setenv("MANAGED_GROUP_REMOVALS_PATH", filepath.Join(dir, "managed_group_removals.json"))
	resetManagedGroupRemovalStoreForTest()
	t.Cleanup(resetManagedGroupRemovalStoreForTest)

	var leaveCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch path.Base(r.URL.Path) {
		case "getMe":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": map[string]interface{}{"id": 777000, "is_bot": true, "username": "guardbot"}})
		case "getChatMember":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": map[string]interface{}{"status": "left", "user": map[string]interface{}{"id": ownerID}}})
		case "leaveChat":
			leaveCalls++
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": true})
		default:
			t.Fatalf("unexpected Telegram method: %s", path.Base(r.URL.Path))
		}
	}))
	defer server.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("990000:test", server.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}

	RefreshOwnerGuardOnce(bot)
	if leaveCalls != 1 || !common.IsManagedGroup(chatID) {
		t.Fatalf("failed config write must retain config and a retryable intent: leave=%d managed=%v", leaveCalls, common.IsManagedGroup(chatID))
	}
	items, err := pendingManagedGroupRemovals()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Phase != managedGroupRemovalConfigPending {
		t.Fatalf("expected config-pending durable record, got %+v", items)
	}

	// Simulate a process restart after the config directory becomes writable.
	common.SetConfigPath(configPath)
	resetManagedGroupRemovalStoreForTest()
	RefreshOwnerGuardOnce(bot)
	if leaveCalls != 1 {
		t.Fatalf("config-only compensation must not issue another LeaveChat, got %d calls", leaveCalls)
	}
	if common.IsManagedGroup(chatID) {
		t.Fatal("restart replay did not remove the departed bot from config")
	}
	items, err = pendingManagedGroupRemovals()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("successful restart replay must clear intent: %+v", items)
	}
}
