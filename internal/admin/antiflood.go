package admin

import (
	"fmt"
	"log"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

// ── 内存防刷追踪 ──────────────────────────────────────────

var (
	floodMu   sync.Mutex
	floodMsgs = make(map[string][]time.Time) // key: "chatID:userID"
)

// CheckAntiflood 检查是否触发防刷，触发则自动禁言
// 返回 true 表示已处理（用户被禁言）
func CheckAntiflood(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) bool {
	chatID := msg.Chat.ID
	userID := msg.From.ID

	cfg := GetAntiflood(chatID)
	if !cfg.Enabled {
		return false
	}

	key := fmt.Sprintf("%d:%d", chatID, userID)
	now := time.Now()

	floodMu.Lock()
	floodMsgs[key] = append(floodMsgs[key], now)

	// 只保留最近 Seconds 秒内的消息
	var recent []time.Time
	cutoff := now.Add(-time.Duration(cfg.Seconds) * time.Second)
	for _, t := range floodMsgs[key] {
		if t.After(cutoff) {
			recent = append(recent, t)
		}
	}
	floodMsgs[key] = recent
	count := len(recent)
	floodMu.Unlock()

	if count <= cfg.Messages {
		return false
	}

	// 触发防刷，禁言用户
	targetName := msg.From.FirstName
	if msg.From.UserName != "" {
		targetName = "@" + msg.From.UserName
	}

	// 检查是否为管理员
	if isUserAdmin(bot, chatID, userID) {
		return false
	}

	// 禁言 10 分钟（不是永久禁言，防误伤正常用户手快连发）
	until := time.Now().Add(10 * time.Minute).Unix()
	if err := tgapi.RestrictUserUntil(bot, chatID, userID, tgapi.MutePermissions(), until); err != nil {
		log.Printf("[防刷] 禁言失败 %d in %d: %v", userID, chatID, err)
		return false
	}

	// 通知
	txt := fmt.Sprintf("⚠️ **防刷机制**\n\n用户 %s 因刷屏已被禁言 10 分钟（%d秒内%d条消息）。\n请放缓发言速度。", targetName, cfg.Seconds, count)
	notify := tgbotapi.NewMessage(chatID, txt)
	notify.ParseMode = "Markdown"
	tgapi.SendWithAutoDelete(bot, notify, common.DeleteDelay)

	log.Printf("[防刷] %s(%d) in %s(%d): %d条/%ds -> 禁言", targetName, userID, common.GetGroupName(chatID), chatID, count, cfg.Seconds)

	// 清除计时记录
	floodMu.Lock()
	delete(floodMsgs, key)
	floodMu.Unlock()

	return true
}

// ── /antiflood ────────────────────────────────────────────

func cmdAntiflood(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID int64) bool {
	if len(parts) == 1 {
		cfg := GetAntiflood(chatID)
		status := "🟢 已开启"
		if !cfg.Enabled {
			status = "🔴 已关闭"
		}
		tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID,
			fmt.Sprintf("📊 **防刷设置**\n\n状态: %s\n阈值: %d条/%d秒\n\n命令:\n/antiflood on <条数> <秒数> - 开启\n/antiflood off - 关闭", status, cfg.Messages, cfg.Seconds)), common.DeleteDelay)
		return true
	}

	if parts[1] == "off" {
		SetAntiflood(chatID, false, 5, 5)
		sendThenDel(bot, chatID, "🛑 防刷已关闭")
		return true
	}

	if parts[1] == "on" {
		m, s := 5, 5
		if len(parts) >= 4 {
			fmt.Sscanf(parts[2], "%d", &m)
			fmt.Sscanf(parts[3], "%d", &s)
		}
		if m < 2 {
			m = 2
		}
		if s < 1 {
			s = 1
		}
		SetAntiflood(chatID, true, m, s)
		sendThenDel(bot, chatID, fmt.Sprintf("✅ 防刷已开启: %d条/%d秒", m, s))
		return true
	}

	sendThenDel(bot, chatID, "用法：/antiflood on <条数> <秒数> 或 /antiflood off")
	return true
}
