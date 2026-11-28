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

// TestBBAdminInvitationAddsUnmanagedChat 已随 09-29 合并移除：管理员邀请准入（6c0f1d7）被平台侧 owner-admission
// （主人在场校验，09-28 生产在跑）取代，两种准入语义互斥。

func TestBBNonAdminInvitationLeavesUnmanagedChat(t *testing.T) {
	h := newHarness(t)
	chatID := h.chat - 9002
	inviter := int64(900000099)
	h.mock.setMember(chatID, inviter, "member")
	h.dispatch(tgbotapi.Update{MyChatMember: &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: chatID, Type: "supergroup", Title: "陌生邀请群"},
		From:          tgbotapi.User{ID: inviter, FirstName: "普通成员"},
		NewChatMember: tgbotapi.ChatMember{Status: "member", User: &tgbotapi.User{ID: 777000, IsBot: true}},
	}})

	if !h.mock.called("leaveChat") {
		t.Fatal("普通成员邀请机器人应触发退出")
	}
	if common.IsManagedGroup(chatID) {
		t.Fatal("普通成员邀请不得把群加入托管列表")
	}
}

func TestBBNonAdminReinviteDoesNotRemoveManagedChat(t *testing.T) {
	h := newHarness(t)
	inviter := int64(900000098)
	h.mock.setMember(h.chat, inviter, "member")
	h.dispatch(tgbotapi.Update{MyChatMember: &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: h.chat, Type: "supergroup", Title: "源群"},
		From:          tgbotapi.User{ID: inviter, FirstName: "普通成员"},
		NewChatMember: tgbotapi.ChatMember{Status: "member", User: &tgbotapi.User{ID: 777000, IsBot: true}},
	}})

	if !h.mock.called("leaveChat") {
		t.Fatal("托管群被普通成员重新邀请时应退出")
	}
	if !common.IsManagedGroup(h.chat) {
		t.Fatal("策略主动退出不得把原托管群从配置中删除")
	}
}

// TestBBAdminReinviteKeepsManagedChat 已随 09-29 合并移除：管理员邀请准入（6c0f1d7）被平台侧 owner-admission
// （主人在场校验，09-28 生产在跑）取代，两种准入语义互斥。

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
