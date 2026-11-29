package whitelist

import (
	"os"
	"path/filepath"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestManualAndAdminSourcesPersistIndependently(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	path := filepath.Join(t.TempDir(), "whitelist.json")
	if err := Configure(path); err != nil {
		t.Fatal(err)
	}
	if err := AddManual(Entry{UserID: 101, Name: "手工", Username: "manual"}); err != nil {
		t.Fatal(err)
	}
	if !Is(101) {
		t.Fatal("manual entry should bypass")
	}
	if err := SyncAdminGroup(-1001, []AdminIdentity{{UserID: 101, Name: "管理员", Username: "owner"}, {UserID: 202, Name: "群主"}}); err != nil {
		t.Fatal(err)
	}
	if !Is(202) || !Is(101) {
		t.Fatal("admin entries should bypass")
	}
	if err := RemoveManual(101); err != nil {
		t.Fatal(err)
	}
	if !Is(101) {
		t.Fatal("manual removal must retain live admin source")
	}
	if err := SyncAdminGroup(-1001, []AdminIdentity{{UserID: 202, Name: "群主"}}); err != nil {
		t.Fatal(err)
	}
	if Is(101) || !Is(202) {
		t.Fatal("demoted auto-only admin should be removed, current admin retained")
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if !Is(202) {
		t.Fatal("load should preserve the latest snapshot")
	}
}

func TestPruneAdminGroupsKeepsManualSource(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	if err := Configure(filepath.Join(t.TempDir(), "whitelist.json")); err != nil {
		t.Fatal(err)
	}
	if err := AddManual(Entry{UserID: 101, Name: "手工"}); err != nil {
		t.Fatal(err)
	}
	if err := SyncAdminGroup(-1001, []AdminIdentity{{UserID: 101}, {UserID: 202}}); err != nil {
		t.Fatal(err)
	}
	if err := SyncAdminGroup(-1002, []AdminIdentity{{UserID: 202}, {UserID: 303}}); err != nil {
		t.Fatal(err)
	}

	if err := PruneAdminGroups(map[int64]struct{}{-1001: {}}); err != nil {
		t.Fatal(err)
	}
	entries := Snapshot()
	if len(entries) != 2 {
		t.Fatalf("stale automatic-only entries should be removed, got %+v", entries)
	}
	for _, entry := range entries {
		switch entry.UserID {
		case 101:
			if !entry.Manual || len(entry.AdminGroups) != 1 || entry.AdminGroups[0] != -1001 {
				t.Fatalf("manual source or valid admin group changed: %+v", entry)
			}
		case 202:
			if len(entry.AdminGroups) != 1 || entry.AdminGroups[0] != -1001 {
				t.Fatalf("valid automatic source changed: %+v", entry)
			}
		default:
			t.Fatalf("stale automatic-only user retained: %+v", entry)
		}
	}
}

func TestPruneAdminGroupsRetriesPersistenceAfterWriteFailure(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	dir := t.TempDir()
	blockedPath := filepath.Join(dir, "blocked-whitelist")
	if err := os.Mkdir(blockedPath, 0700); err != nil {
		t.Fatal(err)
	}
	if err := Configure(blockedPath); err != nil {
		t.Fatal(err)
	}

	global.mu.Lock()
	global.entries = map[int64]Entry{
		101: {UserID: 101, Name: "手工", Manual: true, AdminGroups: []int64{100, 200}},
		202: {UserID: 202, Name: "自动", AdminGroups: []int64{200}},
	}
	global.resourceVersion = 1
	global.dirty = false
	global.mu.Unlock()

	if err := PruneAdminGroups(map[int64]struct{}{100: {}}); err == nil {
		t.Fatal("persisting to a directory must fail")
	}
	entries := Snapshot()
	if len(entries) != 1 || entries[0].UserID != 101 || !entries[0].Manual || len(entries[0].AdminGroups) != 1 || entries[0].AdminGroups[0] != 100 {
		t.Fatalf("memory pruning should still preserve only the manual valid source: %+v", entries)
	}

	validPath := filepath.Join(dir, "whitelist.json")
	if err := Configure(validPath); err != nil {
		t.Fatal(err)
	}
	if err := PruneAdminGroups(map[int64]struct{}{100: {}}); err != nil {
		t.Fatalf("dirty whitelist should retry persistence after path recovery: %v", err)
	}
	if _, err := os.Stat(validPath); err != nil {
		t.Fatalf("retry did not write whitelist snapshot: %v", err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	entries = Snapshot()
	if len(entries) != 1 || entries[0].UserID != 101 || !entries[0].Manual || len(entries[0].AdminGroups) != 1 || entries[0].AdminGroups[0] != 100 {
		t.Fatalf("retry persisted wrong whitelist snapshot: %+v", entries)
	}
}

func TestShouldBypassExtractsActorsAcrossOperations(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	if err := Configure(filepath.Join(t.TempDir(), "whitelist.json")); err != nil {
		t.Fatal(err)
	}
	if err := AddManual(Entry{UserID: 303, Name: "操作人"}); err != nil {
		t.Fatal(err)
	}
	updates := []tgbotapi.Update{
		{Message: &tgbotapi.Message{From: &tgbotapi.User{ID: 303}, Text: "广告"}},
		{ChatMember: &tgbotapi.ChatMemberUpdated{From: tgbotapi.User{ID: 303}}},
		{PollAnswer: &tgbotapi.PollAnswer{User: tgbotapi.User{ID: 303}}},
	}
	for _, update := range updates {
		if !ShouldBypass(update) {
			t.Fatalf("update should be bypassed: %#v", update)
		}
	}
	if got := BypassCount(); got != int64(len(updates)) {
		t.Fatalf("bypass count=%d, want=%d", got, len(updates))
	}
}

func TestControlCallbacksReachWhitelistedUsers(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	if err := Configure(filepath.Join(t.TempDir(), "whitelist.json")); err != nil {
		t.Fatal(err)
	}
	if err := AddManual(Entry{UserID: 303, Name: "操作人"}); err != nil {
		t.Fatal(err)
	}

	updates := []tgbotapi.Update{
		{CallbackQuery: &tgbotapi.CallbackQuery{From: &tgbotapi.User{ID: 303}, Data: "act_unban", Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: 303, Type: "private"}}}},
		{CallbackQuery: &tgbotapi.CallbackQuery{From: &tgbotapi.User{ID: 303}, Data: "vote_clean", Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: -1001, Type: "supergroup"}}}},
		{CallbackQuery: &tgbotapi.CallbackQuery{From: &tgbotapi.User{ID: 303}, Data: "captcha_7", Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: -1001, Type: "supergroup"}}}},
	}
	for _, update := range updates {
		if ShouldBypass(update) {
			t.Fatalf("control callback must reach its owning handler: %#v", update)
		}
	}
	if got := BypassCount(); got != 0 {
		t.Fatalf("control callbacks must not increment bypass count: %d", got)
	}
}

func TestPrivateControlPlaneReachesWhitelistedUsers(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	if err := Configure(filepath.Join(t.TempDir(), "whitelist.json")); err != nil {
		t.Fatal(err)
	}
	if err := AddManual(Entry{UserID: 404, Name: "申诉管理员"}); err != nil {
		t.Fatal(err)
	}

	for _, command := range []string{"/start", "/start payload", "/start@Telechinanbot", "/help", "/cancel"} {
		update := tgbotapi.Update{Message: &tgbotapi.Message{
			Chat: &tgbotapi.Chat{ID: 404, Type: "private"},
			From: &tgbotapi.User{ID: 404},
			Text: command,
		}}
		if ShouldBypass(update) {
			t.Fatalf("private appeal command must reach the router: %q", command)
		}
	}

	ordinary := tgbotapi.Update{Message: &tgbotapi.Message{
		Chat: &tgbotapi.Chat{ID: 404, Type: "private"},
		From: &tgbotapi.User{ID: 404},
		Text: "普通私聊内容",
	}}
	if ShouldBypass(ordinary) {
		t.Fatal("ordinary private Agent text must reach the control plane")
	}
}

func TestJoinLeaveServiceMessagesReachGlobalCleanup(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	if err := Configure(filepath.Join(t.TempDir(), "whitelist.json")); err != nil {
		t.Fatal(err)
	}
	if err := AddManual(Entry{UserID: 505, Name: "群管理员"}); err != nil {
		t.Fatal(err)
	}

	updates := []tgbotapi.Update{
		{Message: &tgbotapi.Message{
			Chat:           &tgbotapi.Chat{ID: -100505, Type: "supergroup"},
			From:           &tgbotapi.User{ID: 505},
			NewChatMembers: []tgbotapi.User{{ID: 606}},
		}},
		{Message: &tgbotapi.Message{
			Chat:           &tgbotapi.Chat{ID: -100505, Type: "supergroup"},
			From:           &tgbotapi.User{ID: 505},
			LeftChatMember: &tgbotapi.User{ID: 707},
		}},
	}
	for _, update := range updates {
		if ShouldBypass(update) {
			t.Fatalf("join/leave service message must reach global cleanup: %#v", update)
		}
	}
}

func TestValidatePatchRejectsConflictingEntries(t *testing.T) {
	if err := ValidatePatch(Patch{Add: []Entry{{UserID: 1}}, Remove: []int64{1}}); err == nil {
		t.Fatal("same user must not be added and removed in one changeset")
	}
	if err := ValidatePatch(Patch{}); err == nil {
		t.Fatal("empty patch must be rejected")
	}
}
