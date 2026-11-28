package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/tgapi"
)

func resetSystemCleanupForTest() {
	systemCleanup.Lock()
	systemCleanup.items = map[int64]*systemCleanupState{}
	systemCleanup.Unlock()
}

func TestSystemMessageCleanupPermissionHealth(t *testing.T) {
	resetSystemCleanupForTest()
	t.Cleanup(resetSystemCleanupForTest)
	memberStatus := "member"
	canDelete := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		var result interface{} = map[string]interface{}{}
		switch method {
		case "getMe":
			result = map[string]interface{}{"id": 990001, "is_bot": true, "username": "healthbot"}
		case "getChatMember":
			result = map[string]interface{}{"status": memberStatus, "can_delete_messages": canDelete, "user": map[string]interface{}{"id": 990001}}
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": result})
	}))
	defer server.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("990001:test", server.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}

	status := probeSystemMessageCleanup(bot, -1001001)
	if status.Ready || status.BotStatus != "member" || !strings.Contains(status.Message, "不是管理员") {
		t.Fatalf("member must be reported as not ready: %+v", status)
	}

	memberStatus, canDelete = "administrator", true
	status = probeSystemMessageCleanup(bot, -1001001)
	if !status.Ready || !status.CanDeleteMessages || status.BotStatus != "administrator" {
		t.Fatalf("administrator with delete permission must be ready: %+v", status)
	}

	RecordDeleteFailure(-1001001, tgapi.DeleteReasonSystem, &testCleanupError{message: "telegram delete rejected: Bad Request: message can't be deleted"})
	status = GetSystemMessageCleanupStatus(-1001001)
	if status.Ready || !strings.Contains(status.Message, "管理员") || status.LastFailureAt == "" {
		t.Fatalf("delete failure must become actionable health state: %+v", status)
	}
}

type testCleanupError struct{ message string }

func (e *testCleanupError) Error() string { return e.message }
