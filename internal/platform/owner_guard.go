package platform

import (
	"context"
	"log"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

// ownerGuardProbeInterval limits Telegram membership probes while still
// repairing a stale/changed owner role without waiting for a process restart.
const ownerGuardProbeInterval = 5 * time.Minute

// StartOwnerGuardMonitor starts the owner membership/administrator guard with
// a process-lifetime context. It is kept as a compatibility wrapper for
// callers that do not yet own a lifecycle context.
func StartOwnerGuardMonitor(bot *tgbotapi.BotAPI) {
	StartOwnerGuardMonitorContext(context.Background(), bot)
}

// StartOwnerGuardMonitorContext checks all managed groups immediately and then
// periodically. Telegram chat_member events provide the fast path for owner
// demotions/leaves; this monitor is the restart and missed-update safety net.
func StartOwnerGuardMonitorContext(ctx context.Context, bot *tgbotapi.BotAPI) {
	if bot == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		defer common.RecoverGoroutine("ownerGuardMonitor")
		refreshOwnerGuardOnce(bot)
		ticker := time.NewTicker(ownerGuardProbeInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				refreshOwnerGuardOnce(bot)
			}
		}
	}()
}

// RefreshOwnerGuardOnce performs one synchronous pass. It is exported for
// operational checks and tests; production startup uses the background
// monitor above so Telegram latency cannot block update polling.
func RefreshOwnerGuardOnce(bot *tgbotapi.BotAPI) {
	refreshOwnerGuardOnce(bot)
}

func refreshOwnerGuardOnce(bot *tgbotapi.BotAPI) {
	if bot == nil {
		return
	}
	reconcilePendingManagedGroupRemovals(bot)
	ownerID := common.GetOwnerID()
	if ownerID == 0 {
		return
	}
	for _, chatID := range common.GetManagedGroupIDs() {
		if !common.IsManagedGroup(chatID) {
			continue
		}
		status, err := queryOwnerStatus(bot, chatID, ownerID)
		if err != nil {
			// Unknown external state is retried; only an authoritative Telegram
			// status that is not admin/creator triggers an irreversible side effect.
			log.Printf("[主人守卫] 状态核验失败，保留群组并等待重试: %s(%d): %s", common.GetGroupName(chatID), chatID, sanitizeTelegramError(err))
			continue
		}
		if ownerHasAdminRole(status) {
			continue
		}
		leaveForOwnerViolation(bot, chatID, common.GetGroupName(chatID), status)
	}
}

func ownerMembershipUpdate(m *tgbotapi.ChatMemberUpdated) bool {
	if m == nil || m.NewChatMember.User == nil {
		return false
	}
	ownerID := common.GetOwnerID()
	return ownerID != 0 && m.NewChatMember.User.ID == ownerID && common.IsManagedGroup(m.Chat.ID)
}

func handleOwnerChatMember(bot *tgbotapi.BotAPI, m *tgbotapi.ChatMemberUpdated) {
	if !ownerMembershipUpdate(m) || ownerHasAdminRole(m.NewChatMember.Status) {
		return
	}
	leaveForOwnerViolation(bot, m.Chat.ID, chatDisplayName(m.Chat), m.NewChatMember.Status)
}

func queryOwnerStatus(bot *tgbotapi.BotAPI, chatID, ownerID int64) (string, error) {
	member, err := bot.GetChatMember(tgbotapi.GetChatMemberConfig{
		ChatConfigWithUser: tgbotapi.ChatConfigWithUser{ChatID: chatID, UserID: ownerID},
	})
	if err != nil {
		return "", err
	}
	return member.Status, nil
}

func ownerHasAdminRole(status string) bool {
	return status == "creator" || status == "administrator"
}

func leaveForOwnerViolation(bot *tgbotapi.BotAPI, chatID int64, chatName, status string) {
	if bot == nil || chatID == 0 || !common.IsManagedGroup(chatID) {
		return
	}
	if strings.TrimSpace(chatName) == "" {
		chatName = common.GetGroupName(chatID)
	}
	if err := queueManagedGroupRemoval(chatID, chatName, "owner_guard:owner_not_admin", managedGroupRemovalLeavePending); err != nil {
		// LeaveChat is externally irreversible. Do not perform it until a local
		// compensation intent is durable; the next authoritative guard pass can
		// retry scheduling without creating a config/Telegram split brain.
		log.Printf("[主人守卫] 未能持久化退群补偿记录，保留托管并等待重试: %s(%d): %v", chatName, chatID, err)
		return
	}
	log.Printf("[主人守卫] 主人不满足管理员条件: %s(%d) status=%q，即将退出", chatName, chatID, status)
	requestManagedGroupLeave(bot, chatID, chatName, "owner_guard:owner_not_admin")
}

func reconcilePendingManagedGroupRemovals(bot *tgbotapi.BotAPI) {
	items, err := pendingManagedGroupRemovals()
	if err != nil {
		log.Printf("[主人守卫] 读取退群补偿记录失败，等待重试: %v", err)
		return
	}
	for _, item := range items {
		if !common.IsManagedGroup(item.ChatID) {
			if err := completeManagedGroupRemoval(item.ChatID); err != nil {
				log.Printf("[主人守卫] 清理已完成退群补偿记录失败: %s(%d): %v", item.ChatName, item.ChatID, err)
			}
			continue
		}
		switch item.Phase {
		case managedGroupRemovalConfigPending:
			finalizeManagedGroupRemoval(item.ChatID, item.ChatName, item.Reason)
		case managedGroupRemovalLeavePending:
			ownerID := common.GetOwnerID()
			if ownerID == 0 {
				// Removing owner enforcement is a newer operator decision. Do not
				// replay an old leave after that policy has been disabled.
				if err := cancelManagedGroupRemoval(item.ChatID); err != nil {
					log.Printf("[主人守卫] 取消过期退群补偿记录失败: %s(%d): %v", item.ChatName, item.ChatID, err)
				}
				continue
			}
			status, err := queryOwnerStatus(bot, item.ChatID, ownerID)
			if err != nil {
				// The original non-admin result was authoritative, but a later
				// query failure is not evidence to issue another leave. Preserve
				// the durable intent and retry on the next monitor pass.
				log.Printf("[主人守卫] 退群补偿状态暂不可核验，保留重试: %s(%d): %s", item.ChatName, item.ChatID, sanitizeTelegramError(err))
				continue
			}
			if ownerHasAdminRole(status) {
				if err := cancelManagedGroupRemoval(item.ChatID); err != nil {
					log.Printf("[主人守卫] 主人已恢复管理员，取消退群补偿记录失败: %s(%d): %v", item.ChatName, item.ChatID, err)
				}
				continue
			}
			requestManagedGroupLeave(bot, item.ChatID, item.ChatName, item.Reason)
		}
	}
}

func requestManagedGroupLeave(bot *tgbotapi.BotAPI, chatID int64, chatName, reason string) {
	if _, err := bot.Request(tgbotapi.LeaveChatConfig{ChatID: chatID}); err != nil {
		log.Printf("[主人守卫] 退出失败，保留持久补偿并等待重试: %s(%d): %s", chatName, chatID, sanitizeTelegramError(err))
		return
	}
	if err := markManagedGroupRemovalConfigPending(chatID, chatName, reason); err != nil {
		// If the record was retained in memory, a later monitor retries its
		// persistence. Continue the immediate config write as a best effort:
		// success is still safer than leaving a known departed bot configured.
		log.Printf("[主人守卫] 已退群但更新补偿阶段失败，继续尝试配置收敛: %s(%d): %v", chatName, chatID, err)
	}
	finalizeManagedGroupRemoval(chatID, chatName, reason)
}

func finalizeManagedGroupRemoval(chatID int64, chatName, reason string) {
	_, previousName, removed, err := common.RemoveManagedGroup(chatID, common.GetOwnerID(), reason)
	if err != nil {
		log.Printf("[主人守卫] 已确认退群但配置移除失败，保留持久补偿重试: %s(%d): %v", chatName, chatID, err)
		return
	}
	if removed {
		log.Printf("[主人守卫] 已退出并从托管移除: %s(%d)", previousName, chatID)
	}
	if err := completeManagedGroupRemoval(chatID); err != nil {
		log.Printf("[主人守卫] 配置已收敛但清理补偿记录失败: %s(%d): %v", chatName, chatID, err)
	}
}

func chatDisplayName(chat tgbotapi.Chat) string {
	if strings.TrimSpace(chat.Title) != "" {
		return chat.Title
	}
	return chat.UserName
}

func sanitizeTelegramError(err error) string {
	if err == nil {
		return ""
	}
	return tgapi.SanitizeError(err)
}
