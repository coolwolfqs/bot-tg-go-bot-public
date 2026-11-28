package agent

import (
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestGroupTriggerText(t *testing.T) {
	bot := &tgbotapi.BotAPI{Self: tgbotapi.User{UserName: "helperbot"}}
	msg := &tgbotapi.Message{Text: "@helperbot 这个群的规则是什么？"}
	if got, ok := groupTriggerText(msg, bot, true); !ok || got != "这个群的规则是什么？" {
		t.Fatalf("mention trigger = (%q, %v)", got, ok)
	}

	msg.Text = "普通群聊问题"
	if got, ok := groupTriggerText(msg, bot, true); ok || got != "" {
		t.Fatalf("non-mention trigger should be rejected, got (%q, %v)", got, ok)
	}
	if got, ok := groupTriggerText(msg, bot, false); !ok || got != msg.Text {
		t.Fatalf("open group trigger = (%q, %v)", got, ok)
	}

	msg.Text = "/chat hello"
	if got, ok := groupTriggerText(msg, bot, false); ok || got != "" {
		t.Fatalf("command should be handled by command route, got (%q, %v)", got, ok)
	}
}

func TestGroupTriggerIgnoresOtherMention(t *testing.T) {
	bot := &tgbotapi.BotAPI{Self: tgbotapi.User{UserName: "helperbot"}}
	msg := &tgbotapi.Message{Text: "@anotherbot 请回答"}
	if got, ok := groupTriggerText(msg, bot, true); ok || got != "" {
		t.Fatalf("other mention should not trigger Agent, got (%q, %v)", got, ok)
	}
}
