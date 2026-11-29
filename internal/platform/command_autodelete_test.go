package platform

// R130：群内命令消息 5 秒自动删除的单测。

import (
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

const testAutoDeleteGroup = int64(-100778899)

type trackedCommand struct {
	chatID    int64
	messageID int
	delay     time.Duration
	reason    tgapi.DeleteReason
}

// withManagedGroupsForAutoDelete 让 common.IsManagedGroup 只认测试群。
func withManagedGroupsForAutoDelete(t *testing.T) {
	t.Helper()
	prev := common.GetConfig()
	common.SetConfig(&common.Config{
		Version:       1,
		ManagedGroups: []common.GroupEntry{{ID: testAutoDeleteGroup, Name: "测试群"}},
	})
	t.Cleanup(func() { common.SetConfig(prev) })
}

// captureCommandTracking 替换删除队列入口，返回捕获切片。
func captureCommandTracking(t *testing.T) *[]trackedCommand {
	t.Helper()
	calls := make([]trackedCommand, 0, 4)
	prev := trackCommandMessage
	trackCommandMessage = func(_ *tgbotapi.BotAPI, chatID int64, messageID int, delay time.Duration, reason tgapi.DeleteReason) {
		calls = append(calls, trackedCommand{chatID: chatID, messageID: messageID, delay: delay, reason: reason})
	}
	t.Cleanup(func() { trackCommandMessage = prev })
	return &calls
}

func groupCommandUpdate(chatID int64, messageID int, text string, fromBot bool) tgbotapi.Update {
	return tgbotapi.Update{Message: &tgbotapi.Message{
		MessageID: messageID,
		Chat:      &tgbotapi.Chat{ID: chatID, Type: "supergroup"},
		From:      &tgbotapi.User{ID: 4242, IsBot: fromBot},
		Text:      text,
	}}
}

func TestGroupCommandIsTrackedForDelayedDelete(t *testing.T) {
	withManagedGroupsForAutoDelete(t)
	calls := captureCommandTracking(t)

	if ok := ScheduleCommandAutoDelete(nil, groupCommandUpdate(testAutoDeleteGroup, 77, "/id", false)); !ok {
		t.Fatal("托管群内的命令消息应登记延迟删除")
	}
	if len(*calls) != 1 {
		t.Fatalf("应登记 1 次，实际 %d", len(*calls))
	}
	got := (*calls)[0]
	if got.chatID != testAutoDeleteGroup || got.messageID != 77 {
		t.Fatalf("登记目标错误: %+v", got)
	}
	if got.delay != 5*time.Second {
		t.Fatalf("删除延迟应为 5s，实际 %s", got.delay)
	}
	if got.reason != tgapi.DeleteReasonCommand {
		t.Fatalf("删除原因应为 command，实际 %q", got.reason)
	}
}

func TestGroupCommandWithBotSuffixIsTracked(t *testing.T) {
	withManagedGroupsForAutoDelete(t)
	calls := captureCommandTracking(t)

	if ok := ScheduleCommandAutoDelete(nil, groupCommandUpdate(testAutoDeleteGroup, 88, "/rules@telebot_61", false)); !ok {
		t.Fatal("带 @bot 后缀的命令也应登记")
	}
	if len(*calls) != 1 {
		t.Fatalf("应登记 1 次，实际 %d", len(*calls))
	}
}

func TestPlainGroupTextIsNotTracked(t *testing.T) {
	withManagedGroupsForAutoDelete(t)
	calls := captureCommandTracking(t)

	if ok := ScheduleCommandAutoDelete(nil, groupCommandUpdate(testAutoDeleteGroup, 90, "今天天气不错", false)); ok {
		t.Fatal("普通聊天消息不应登记删除")
	}
	if len(*calls) != 0 {
		t.Fatalf("不应有登记，实际 %d", len(*calls))
	}
}

func TestPrivateChatCommandIsNotTracked(t *testing.T) {
	withManagedGroupsForAutoDelete(t)
	calls := captureCommandTracking(t)

	u := tgbotapi.Update{Message: &tgbotapi.Message{
		MessageID: 91,
		Chat:      &tgbotapi.Chat{ID: 4242, Type: "private"},
		From:      &tgbotapi.User{ID: 4242},
		Text:      "/start",
	}}
	if ok := ScheduleCommandAutoDelete(nil, u); ok {
		t.Fatal("私聊命令不应删除（申诉等交互必须保留）")
	}
	if len(*calls) != 0 {
		t.Fatalf("不应有登记，实际 %d", len(*calls))
	}
}

func TestUnmanagedGroupCommandIsNotTracked(t *testing.T) {
	withManagedGroupsForAutoDelete(t)
	calls := captureCommandTracking(t)

	if ok := ScheduleCommandAutoDelete(nil, groupCommandUpdate(-100999999, 92, "/id", false)); ok {
		t.Fatal("非托管群不应登记（机器人可能没有删除权限）")
	}
	if len(*calls) != 0 {
		t.Fatalf("不应有登记，实际 %d", len(*calls))
	}
}

func TestBotSenderCommandIsNotTracked(t *testing.T) {
	withManagedGroupsForAutoDelete(t)
	calls := captureCommandTracking(t)

	if ok := ScheduleCommandAutoDelete(nil, groupCommandUpdate(testAutoDeleteGroup, 93, "/id", true)); ok {
		t.Fatal("机器人自己发送的消息不应登记")
	}
	if len(*calls) != 0 {
		t.Fatalf("不应有登记，实际 %d", len(*calls))
	}
}

func TestNilAndEmptyUpdatesAreSafe(t *testing.T) {
	withManagedGroupsForAutoDelete(t)
	captureCommandTracking(t)

	if ok := ScheduleCommandAutoDelete(nil, tgbotapi.Update{}); ok {
		t.Fatal("空更新不应登记")
	}
	if ok := ScheduleCommandAutoDelete(nil, tgbotapi.Update{Message: &tgbotapi.Message{Text: "/id"}}); ok {
		t.Fatal("缺少 chat 的消息不应登记")
	}
}
