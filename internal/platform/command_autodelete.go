package platform

// R130：群内命令消息自动清理。
//
// 用户需求：**任何人在群里输入的命令（以 "/" 开头的消息）在 5 秒后自动删除**，
// 让群聊保持整洁（命令只是给机器人看的，不需要长期留在聊天记录里）。
//
// 设计要点：
//   1. 走**持久化删除队列**（tgapi.TrackMessage → delete_outbox），重启不丢、失败自动重试；
//   2. 只针对**托管群**里的**用户**消息：私聊、机器人自身消息、非 "/" 开头的普通聊天都不处理；
//   3. 本函数**不消费更新**（返回布尔仅表示是否登记），命令仍会被后续 handler 正常处理；
//   4. 调用点在 `cmd/bot/main.go` 的路由分发之前，所以对**所有人**生效（包括白名单管理员）——
//      这是"保持群聊整洁"的卫生动作，不是审核处罚，因此不参与白名单旁路。

import (
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

// CommandAutoDeleteDelay 群内命令消息从发出到被删除的延迟。
const CommandAutoDeleteDelay = 5 * time.Second

// trackCommandMessage 是删除队列的延迟登记入口，单独抽出以便单测注入替身。
var trackCommandMessage = tgapi.TrackMessage

// ShouldAutoDeleteGroupCommand 判定一条更新是否属于"需要定时清理的群命令消息"。
// 返回 (群 ID, 消息 ID, 是否命中)。
func ShouldAutoDeleteGroupCommand(u tgbotapi.Update) (int64, int, bool) {
	msg := u.Message
	if msg == nil || msg.Chat == nil {
		return 0, 0, false
	}
	if !msg.Chat.IsGroup() && !msg.Chat.IsSuperGroup() {
		return 0, 0, false // 私聊不删：命令是用户与机器人的正常交互
	}
	if msg.MessageID <= 0 || msg.From == nil || msg.From.IsBot {
		return 0, 0, false // 无消息 ID / 匿名频道身份 / 机器人自身消息
	}
	if !common.IsManagedGroup(msg.Chat.ID) {
		return 0, 0, false // 只在托管群生效（bot 在那里有删除权限）
	}
	if !looksLikeCommand(msg) {
		return 0, 0, false
	}
	return msg.Chat.ID, msg.MessageID, true
}

// looksLikeCommand 使用 Telegram 的 bot_command 实体判定，并兜底文本前缀判断
// （少数客户端/转发场景下实体可能缺失，但文本仍以 "/" 开头）。
func looksLikeCommand(msg *tgbotapi.Message) bool {
	if msg.IsCommand() {
		return true
	}
	return strings.HasPrefix(strings.TrimSpace(msg.Text), "/")
}

// ScheduleCommandAutoDelete 为群内命令消息登记 5 秒后的延迟删除。
// 命中并登记返回 true；调用方必须继续分发该更新（本函数不消费更新）。
func ScheduleCommandAutoDelete(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
	chatID, messageID, ok := ShouldAutoDeleteGroupCommand(u)
	if !ok {
		return false
	}
	trackCommandMessage(bot, chatID, messageID, CommandAutoDeleteDelay, tgapi.DeleteReasonCommand)
	return true
}
