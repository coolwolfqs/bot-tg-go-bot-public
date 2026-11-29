package moderation

import (
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/registry"
)

// Register 注册审核模块的全部 handler。
func Register(r *registry.Registry) {
	// 私聊普通文本 → 特殊词处理（08-08：导航/签到 私聊也要响应；
	// priority 0 先于 appeal:private-message(1)，未命中特殊词返回 false 继续分发）
	r.Register(&registry.Handler{
		Name:  "moderation:pm-special-word",
		Stage: registry.StageExemption, EventKinds: []registry.EventKind{registry.EventMessage},
		Match: func(u tgbotapi.Update) bool {
			msg := u.Message
			return msg != nil && msg.Chat.IsPrivate() &&
				!strings.HasPrefix(strings.TrimSpace(msg.Text), "/")
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			return HandlePrivateSpecialWord(bot, u.Message)
		},
	})

	// 群普通消息 → AI 审核（审核链最后一环，消费消息）
	r.Register(&registry.Handler{
		Name:  "moderation:group-message",
		Stage: registry.StageContent, EventKinds: []registry.EventKind{registry.EventMessage, registry.EventEditedMessage},
		Match: func(u tgbotapi.Update) bool {
			return isGroupReviewUpdate(u)
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			if u.EditedMessage != nil {
				return HandleEditedGroupMessage(bot, u.EditedMessage, u.UpdateID)
			}
			return HandleGroupMessageWithUpdateID(bot, u.Message, u.UpdateID)
		},
	})

	// 投票回调
	r.Register(&registry.Handler{
		Name:  "moderation:vote-callback",
		Stage: registry.StageCallback, EventKinds: []registry.EventKind{registry.EventCallback}, Priority: 10,
		Match: func(u tgbotapi.Update) bool {
			cq := u.CallbackQuery
			return cq != nil && strings.HasPrefix(cq.Data, "vote_")
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			HandleVote(bot, u.CallbackQuery)
			return true
		},
	})

	// 群成员状态更新（晋升/降职/退群/入群）→ 即时更新管理员缓存（08-05 性能优化）
	r.Register(&registry.Handler{
		Name:  "moderation:chat-member",
		Stage: registry.StageMembership, EventKinds: []registry.EventKind{registry.EventChatMember},
		Match: func(u tgbotapi.Update) bool {
			return u.ChatMember != nil
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			handleChatMemberUpdate(u.ChatMember)
			return true
		},
	})
}

func groupReviewMessage(u tgbotapi.Update) *tgbotapi.Message {
	if u.EditedMessage != nil {
		return u.EditedMessage
	}
	return u.Message
}

func isGroupReviewUpdate(u tgbotapi.Update) bool {
	msg := groupReviewMessage(u)
	return msg != nil && msg.Chat != nil && (msg.Chat.IsGroup() || msg.Chat.IsSuperGroup()) &&
		(u.EditedMessage != nil || !strings.HasPrefix(strings.TrimSpace(msg.Text), "/"))
}
