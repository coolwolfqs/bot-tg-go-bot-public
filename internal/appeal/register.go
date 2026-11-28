package appeal

import (
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/registry"
)

// Register 注册解封申诉模块的全部 handler。
func Register(r *registry.Registry) {
	// 私聊消息 → 申诉流程
	r.Register(&registry.Handler{
		Name:  "appeal:private-message",
		Stage: registry.StageCommand, EventKinds: []registry.EventKind{registry.EventMessage}, Priority: 1,
		Match: func(u tgbotapi.Update) bool {
			msg := u.Message
			return msg != nil && msg.Chat.IsPrivate()
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			return HandlePrivateMessage(bot, u.Message)
		},
	})

	// 申诉回调（选操作/选群/确认/取消）
	r.Register(&registry.Handler{
		Name:  "appeal:callback",
		Stage: registry.StageCallback, EventKinds: []registry.EventKind{registry.EventCallback},
		Match: func(u tgbotapi.Update) bool {
			cq := u.CallbackQuery
			if cq == nil {
				return false
			}
			d := cq.Data
			return strings.HasPrefix(d, "act_") ||
				strings.HasPrefix(d, "g_") ||
				d == "yes" || d == "no" || d == "cancel"
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			HandleCallback(bot, u.CallbackQuery)
			return true
		},
	})
}
