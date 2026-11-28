package blackbox

import (
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/admin"
)

func TestBBNonAdminBotMessageIsDeletedBeforeModeration(t *testing.T) {
	h := newHarness(t)
	defer admin.ResetBotGateForTest()
	botID := int64(880001)

	h.dispatch(tgbotapi.Update{ChatMember: &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: h.chat, Type: "supergroup"},
		OldChatMember: tgbotapi.ChatMember{Status: "left", User: &tgbotapi.User{ID: botID, IsBot: true}},
		NewChatMember: tgbotapi.ChatMember{Status: "member", User: &tgbotapi.User{ID: botID, IsBot: true, FirstName: "垃圾 bot"}},
	}})
	h.resetCalls()
	h.dispatch(tgbotapi.Update{Message: &tgbotapi.Message{
		MessageID: 88001,
		Chat:      &tgbotapi.Chat{ID: h.chat, Type: "supergroup", Title: "群"},
		From:      &tgbotapi.User{ID: botID, IsBot: true, FirstName: "垃圾 bot"},
		Text:      "广告内容不应进入审核链",
	}})

	if !h.waitFor("非管理员 bot 消息删除", 2*time.Second, func() bool {
		return h.mock.called("deleteMessage")
	}) {
		t.Fatal("非管理员 bot 消息没有被立即删除")
	}
	for _, call := range h.mock.callsOf("sendMessage") {
		if call.Params["text"] == "广告内容不应进入审核链" {
			t.Fatal("非管理员 bot 消息不应进入下游审核发送路径")
		}
	}
}

func TestBBAdministratorBotMessageIsAllowed(t *testing.T) {
	h := newHarness(t)
	defer admin.ResetBotGateForTest()
	botID := int64(880002)

	h.dispatch(tgbotapi.Update{ChatMember: &tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: h.chat, Type: "supergroup"},
		OldChatMember: tgbotapi.ChatMember{Status: "left", User: &tgbotapi.User{ID: botID, IsBot: true}},
		NewChatMember: tgbotapi.ChatMember{Status: "administrator", User: &tgbotapi.User{ID: botID, IsBot: true, FirstName: "管理员 bot"}},
	}})
	h.resetCalls()
	h.dispatch(tgbotapi.Update{Message: &tgbotapi.Message{
		MessageID: 88002,
		Chat:      &tgbotapi.Chat{ID: h.chat, Type: "supergroup", Title: "群"},
		From:      &tgbotapi.User{ID: botID, IsBot: true, FirstName: "管理员 bot"},
		Text:      "管理员 bot 正常消息",
	}})
	// R118：负向断言改为"等队列静默 + 短静默窗口"，不再用固定 sleep 猜时长。
	h.settle(t)
	if h.calledInChat("deleteMessage", h.chat) {
		t.Fatal("已提升为管理员的 bot 消息不应被删除")
	}
}

func TestBBServiceJoinFallbackSchedulesBotGate(t *testing.T) {
	h := newHarness(t)
	defer admin.ResetBotGateForTest()
	botID := int64(880003)
	h.dispatch(tgbotapi.Update{Message: &tgbotapi.Message{
		MessageID: 88003,
		Chat:      &tgbotapi.Chat{ID: h.chat, Type: "supergroup", Title: "群"},
		From:      &tgbotapi.User{ID: 60001, FirstName: "邀请人"},
		NewChatMembers: []tgbotapi.User{{
			ID: botID, IsBot: true, FirstName: "服务 bot",
		}},
	}})
	h.resetCalls()
	h.dispatch(tgbotapi.Update{Message: &tgbotapi.Message{
		MessageID: 88004,
		Chat:      &tgbotapi.Chat{ID: h.chat, Type: "supergroup", Title: "群"},
		From:      &tgbotapi.User{ID: botID, IsBot: true, FirstName: "服务 bot"},
		Text:      "入群后发送的垃圾消息",
	}})
	if !h.waitFor("服务消息兜底删除", 2*time.Second, func() bool {
		return h.mock.called("deleteMessage")
	}) {
		t.Fatal("通过 NewChatMembers 进入的非管理员 bot 消息没有被删除")
	}
}
