package admin

import (
	"log"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/registry"
	"tg-go-bot/internal/tgapi"
)

// Register 注册群内管理模块的全部 handler。
func Register(r *registry.Registry) {
	// 非管理员 bot 消息 → 立即进入持久化删除队列，阻断后续命令、锁定、
	// 防刷和 AI 审核链。管理员 bot 由 HandleBotMessage 返回 false 放行。
	r.Register(&registry.Handler{
		Name:  "admin:bot-message-guard",
		Stage: registry.StageExemption, EventKinds: []registry.EventKind{registry.EventMessage},
		Match: func(u tgbotapi.Update) bool {
			return botMessageFromUpdate(u) != nil
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			return HandleBotMessage(bot, botMessageFromUpdate(u))
		},
	})

	// 成员状态变更 → 欢迎/欢送/验证码
	r.Register(&registry.Handler{
		Name:  "admin:chat-member",
		Stage: registry.StageMembership, EventKinds: []registry.EventKind{registry.EventChatMember},
		Match: func(u tgbotapi.Update) bool {
			return u.ChatMember != nil
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			HandleChatMember(bot, u.ChatMember)
			// 管理员缓存模块需要继续消费同一 ChatMember 更新；否则
			// admin handler 会截断 moderation:chat-member。
			return false
		},
	})

	// 系统消息（出入群通知）→ 全局延迟删除（与 bot 消息同步清理，保持所有群干净）
	r.Register(&registry.Handler{
		Name:  "admin:service-message",
		Stage: registry.StageCommand, EventKinds: []registry.EventKind{registry.EventMessage}, Priority: 2,
		Match: func(u tgbotapi.Update) bool {
			msg := u.Message
			return msg != nil && msg.Chat != nil && (len(msg.NewChatMembers) > 0 || msg.LeftChatMember != nil)
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			msg := u.Message
			HandleNewChatMembers(bot, msg)
			// 权限是 Telegram 的群级外部状态；每次收到系统消息都触发
			// 一次受限探测，确保刚补授管理员权限后控制台能尽快恢复为正常。
			RefreshSystemMessageCleanup(bot, msg.Chat.ID)
			if msg.MessageID > 0 {
				tgapi.TrackBotMessage(bot, msg.Chat.ID, msg.MessageID, common.DeleteDelay, tgapi.DeleteReasonSystem)
				log.Printf("[系统消息] 出入群通知 %d 秒后删除 in %s", int(common.DeleteDelay.Seconds()), common.GetGroupName(msg.Chat.ID))
			}
			return true
		},
	})

	// 群命令 → 管理命令（未命中的命令返回 false，由 platform 模块继续处理）
	r.Register(&registry.Handler{
		Name:  "admin:group-command",
		Stage: registry.StageCommand, EventKinds: []registry.EventKind{registry.EventMessage}, Priority: 2,
		Match: func(u tgbotapi.Update) bool {
			msg := u.Message
			return msg != nil && isGroup(msg.Chat) &&
				strings.HasPrefix(strings.TrimSpace(msg.Text), "/")
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			return HandleAdminCommand(bot, u.Message)
		},
	})

	// 群普通消息 → 锁定类型检查（链接/贴纸/GIF）
	r.Register(&registry.Handler{
		Name:  "admin:check-locks",
		Stage: registry.StageGuard, EventKinds: []registry.EventKind{registry.EventMessage},
		Match: func(u tgbotapi.Update) bool {
			msg := u.Message
			return msg != nil && isGroup(msg.Chat) && !strings.HasPrefix(strings.TrimSpace(msg.Text), "/")
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			return CheckLocks(bot, u.Message)
		},
	})

	// 群普通消息 → 防刷检查
	r.Register(&registry.Handler{
		Name:  "admin:check-antiflood",
		Stage: registry.StageGuard, EventKinds: []registry.EventKind{registry.EventMessage},
		Match: func(u tgbotapi.Update) bool {
			msg := u.Message
			return msg != nil && isGroup(msg.Chat) && !strings.HasPrefix(strings.TrimSpace(msg.Text), "/")
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			return CheckAntiflood(bot, u.Message)
		},
	})

	// 群普通消息 → 统计（不消费，继续审核链）
	r.Register(&registry.Handler{
		Name:  "admin:stats",
		Stage: registry.StageObserve, EventKinds: []registry.EventKind{registry.EventMessage},
		Match: func(u tgbotapi.Update) bool {
			msg := u.Message
			return msg != nil && isGroup(msg.Chat) && !strings.HasPrefix(strings.TrimSpace(msg.Text), "/")
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			AddStatMsg(u.Message.Chat.ID)
			return false
		},
	})

	// 验证码回调
	r.Register(&registry.Handler{
		Name:  "admin:captcha-callback",
		Stage: registry.StageCallback, EventKinds: []registry.EventKind{registry.EventCallback},
		Match: func(u tgbotapi.Update) bool {
			cq := u.CallbackQuery
			return cq != nil && strings.HasPrefix(cq.Data, "captcha_")
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			HandleCaptchaCallback(bot, u.CallbackQuery)
			return true
		},
	})
}

func botMessageFromUpdate(u tgbotapi.Update) *tgbotapi.Message {
	if u.Message != nil {
		return u.Message
	}
	if u.EditedMessage != nil {
		return u.EditedMessage
	}
	return nil
}

func isGroup(chat *tgbotapi.Chat) bool {
	return chat != nil && (chat.IsGroup() || chat.IsSuperGroup())
}
