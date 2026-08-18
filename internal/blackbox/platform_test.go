package blackbox

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

func TestBBPlatformRejectsUnmanagedChat(t *testing.T) {
	h := newHarness(t)
	chatID := int64(-1099999001)
	h.dispatch(tgbotapi.Update{MyChatMember: &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: chatID, Type: "supergroup", Title: "陌生群"},
		NewChatMember: tgbotapi.ChatMember{Status: "member", User: &tgbotapi.User{ID: 777000, IsBot: true, FirstName: "机器人"}},
	}})

	if !h.waitFor("非托管群退出", 2*time.Second, func() bool { return h.mock.called("leaveChat") }) {
		t.Fatal("机器人进入非白名单群应立即退出")
	}
	if common.IsManagedGroup(chatID) {
		t.Fatal("非托管群不得被加入 ManagedGroups")
	}
}

func TestBBPlatformRemovalPersistsAtomically(t *testing.T) {
	h := newHarness(t)
	chatID := h.chat
	h.dispatch(tgbotapi.Update{MyChatMember: &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: chatID, Type: "supergroup", Title: "源群"},
		OldChatMember: tgbotapi.ChatMember{Status: "administrator", User: &tgbotapi.User{ID: 777000, IsBot: true}},
		NewChatMember: tgbotapi.ChatMember{Status: "left", User: &tgbotapi.User{ID: 777000, IsBot: true}},
	}})

	if common.IsManagedGroup(chatID) {
		t.Fatal("机器人离开后应从托管群快照移除")
	}
	path := common.GetConfigPath()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取托管配置失败: %v", err)
	}
	var saved struct {
		Groups []common.GroupEntry `json:"managed_groups"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("托管配置不是完整 JSON: %v", err)
	}
	for _, group := range saved.Groups {
		if group.ID == chatID {
			t.Fatalf("离开群仍存在于持久化配置: %s", strconv.FormatInt(chatID, 10))
		}
	}
}
