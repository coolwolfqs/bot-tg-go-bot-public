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
	if bot == nil || common.GetOwnerID() == 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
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
	log.Printf("[主人守卫] 主人不满足管理员条件: %s(%d) status=%q，即将退出", chatName, chatID, status)
	if _, err := bot.Request(tgbotapi.LeaveChatConfig{ChatID: chatID}); err != nil {
		log.Printf("[主人守卫] 退出失败，等待下一次事件/巡检重试: %s(%d): %s", chatName, chatID, sanitizeTelegramError(err))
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
