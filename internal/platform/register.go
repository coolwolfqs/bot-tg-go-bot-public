// Package platform 提供路由平台自身的功能模块：机器人被拉入/踢出群的自动托管。
package platform

import (
	"fmt"
	"log"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/registry"
)

// Register 注册平台 handler（机器人自己被拉入/踢出群 → 自动托管/移除；平台命令）
func Register(r *registry.Registry) {
	r.Register(&registry.Handler{
		Name:  "platform:my-chat-member",
		Stage: registry.StageMembership, EventKinds: []registry.EventKind{registry.EventMyChatMember},
		Match: func(u tgbotapi.Update) bool {
			return u.MyChatMember != nil
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			handleMyChatMember(bot, u.MyChatMember)
			return true
		},
	})
	r.Register(&registry.Handler{
		Name:  "platform:owner-membership",
		Stage: registry.StageMembership, Priority: -1, EventKinds: []registry.EventKind{registry.EventChatMember},
		Match: func(u tgbotapi.Update) bool {
			return ownerMembershipUpdate(u.ChatMember)
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			handleOwnerChatMember(bot, u.ChatMember)
			return false
		},
	})

	// 平台命令（admin 模块未命中的群命令，如审核开关/托管配置）
	r.Register(&registry.Handler{
		Name:  "platform:group-command",
		Stage: registry.StageCommand, EventKinds: []registry.EventKind{registry.EventMessage}, Priority: 3,
		Match: func(u tgbotapi.Update) bool {
			msg := u.Message
			return msg != nil && (msg.Chat.IsGroup() || msg.Chat.IsSuperGroup()) &&
				strings.HasPrefix(strings.TrimSpace(msg.Text), "/")
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			HandlePlatformCommand(bot, u.Message)
			return true
		},
	})
}

func handleMyChatMember(bot *tgbotapi.BotAPI, mcm *tgbotapi.ChatMemberUpdated) {
	chatID := mcm.Chat.ID
	chatName := mcm.Chat.Title
	if chatName == "" {
		chatName = mcm.Chat.UserName
	}

	newStatus := mcm.NewChatMember.Status

	// 被踢出 → 自动移除托管
	if newStatus == "left" || newStatus == "kicked" {
		if err := markManagedGroupRemovalConfigPending(chatID, chatName, "my_chat_member:bot_left"); err != nil {
			// The bot is already known to be absent. Keep the prior direct removal
			// attempt for availability. If the record is retained in memory, the
			// next monitor flushes it before replaying; a durable config write can
			// still complete the lifecycle immediately.
			log.Printf("[自动移除] 未能持久化配置补偿记录，继续尝试配置收敛: %s(%d): %v", chatName, chatID, err)
		}
		finalizeManagedGroupRemoval(chatID, chatName, "my_chat_member:bot_left")
		return
	}

	// 被加入（非踢出后重加）
	if newStatus == "member" || newStatus == "administrator" {
		// A fresh membership event is newer than any persisted leave retry. If
		// this group remains managed, a stale intent must not remove a valid
		// re-join configuration later.
		if common.IsManagedGroup(chatID) {
			if err := cancelManagedGroupRemoval(chatID); err != nil {
				log.Printf("[自动托管] 清理历史退群补偿记录失败: %s(%d): %v", chatName, chatID, err)
			}
		}
		// ── 08-06 白名单强制：只允许在 ManagedGroups（13 个托管群）中运行 ──
		// 拉进非白名单群 → 立即退出（防别人借用机器人/把机器人拉进陌生群）
		if !common.IsManagedGroup(chatID) {
			log.Printf("[自动托管] 拒绝非白名单群: %s(%d)，即将退出", chatName, chatID)
			msg := tgbotapi.NewMessage(chatID, "❌ 本机器人只服务于白名单群组，即将退出。")
			bot.Send(msg)
			bot.Request(tgbotapi.LeaveChatConfig{ChatID: chatID})
			return
		}

		// ── 主人管理员校验：只有主人仍在群内且为 creator/administrator 才允许保留 ──
		if ownerID := common.GetOwnerID(); ownerID != 0 {
			ownerStatus, err := queryOwnerStatus(bot, chatID, ownerID)
			if err != nil {
				// 未能核验不等于主人不在；保守地不自动托管，等待监控重试，
				// 避免 Telegram 短暂网络故障造成误退群。
				log.Printf("[自动托管] 主人状态暂时无法核验: %s(%d)，不加入托管，稍后重试: %s", chatName, chatID, sanitizeTelegramError(err))
				return
			}
			if !ownerHasAdminRole(ownerStatus) {
				leaveForOwnerViolation(bot, chatID, chatName, ownerStatus)
				return
			}
		}

		// 检查是否已在托管列表
		for _, g := range common.GetConfig().ManagedGroups {
			if g.ID == chatID {
				log.Printf("[自动托管] %s(%d) 已在托管列表中，跳过", chatName, chatID)
				return
			}
		}

		// 自动加入托管；统一走版本化配置发布，避免入群事件绕过审计。
		if _, added, err := common.AddManagedGroup(chatID, chatName, common.GetOwnerID(), "my_chat_member:bot_joined"); err != nil {
			log.Printf("[自动托管] 保存配置失败: %v", err)
			return
		} else if !added {
			return
		}

		log.Printf("[自动托管] 已添加: %s(%d)", chatName, chatID)

		// 发欢迎消息
		msg := tgbotapi.NewMessage(chatID,
			fmt.Sprintf("✅ **机器人已加入管理！**\n\n群组: %s\nID: `%d`\n\n已自动添加到托管列表，无需手动 /target 命令。\n\n发 /help 查看全部命令", chatName, chatID))
		msg.ParseMode = "Markdown"
		bot.Send(msg)
	}
}
