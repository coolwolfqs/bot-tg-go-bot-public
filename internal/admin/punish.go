package admin

import (
	"fmt"
	"log"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
	"tg-go-bot/internal/punish"
)

// ── /ban ──────────────────────────────────────────────────

func cmdBan(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID, modID int64) bool {
	target := getTargetUser(bot, msg, parts)
	if target == nil || target.ID == 0 {
		sendThenDel(bot, chatID, "用法：/ban @用户 [原因]\n或回复一条消息并发送 /ban [原因]")
		return true
	}

	if target.ID == modID {
		sendThenDel(bot, chatID, "❌ 你不能封禁自己")
		return true
	}

	reason := "未提供原因"
	if msg.ReplyToMessage != nil && len(parts) >= 2 {
		reason = strings.Join(parts[1:], " ")
	} else if len(parts) >= 3 {
		reason = strings.Join(parts[2:], " ")
	}

	if err := tgapi.BanUser(bot, chatID, target.ID); err != nil {
		errStr := strings.ToLower(err.Error())
		if strings.Contains(errStr, "user is an administrator") {
			sendThenDel(bot, chatID, "❌ 不能封禁管理员")
		} else {
			sendThenDel(bot, chatID, fmt.Sprintf("❌ 封禁失败: %v", err))
		}
		return true
	}

	targetName := target.FirstName
	if target.UserName != "" {
		targetName = "@" + target.UserName
	}
	sendThenDel(bot, chatID, fmt.Sprintf("✅ %s 已被封禁\n原因: %s", targetName, reason))
	log.Printf("[封禁] %s(%d) in %s(%d) by %d, 原因: %s", targetName, target.ID, common.GetGroupName(chatID), chatID, modID, reason)

	// 跨域调用：跨群同步封禁（审核域处罚能力复用）
	go punish.SyncBan(bot, target.ID, chatID, reason)
	return true
}

// ── /kick ─────────────────────────────────────────────────

func cmdKick(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID, modID int64) bool {
	target := getTargetUser(bot, msg, parts)
	if target == nil || target.ID == 0 {
		sendThenDel(bot, chatID, "用法：/kick @用户 [原因]\n或回复一条消息并发送 /kick [原因]")
		return true
	}

	if target.ID == modID {
		sendThenDel(bot, chatID, "❌ 你不能踢出自己")
		return true
	}

	reason := "未提供原因"
	if msg.ReplyToMessage != nil && len(parts) >= 2 {
		reason = strings.Join(parts[1:], " ")
	} else if len(parts) >= 3 {
		reason = strings.Join(parts[2:], " ")
	}

	// Kick = ban + unban
	if err := tgapi.BanUser(bot, chatID, target.ID); err != nil {
		errStr := strings.ToLower(err.Error())
		if strings.Contains(errStr, "user is an administrator") {
			sendThenDel(bot, chatID, "❌ 不能踢出管理员")
		} else {
			sendThenDel(bot, chatID, fmt.Sprintf("❌ 踢出失败: %v", err))
		}
		return true
	}

	// 立即解封让用户可以重新加入
	tgapi.UnbanUser(bot, chatID, target.ID)

	targetName := target.FirstName
	if target.UserName != "" {
		targetName = "@" + target.UserName
	}
	sendThenDel(bot, chatID, fmt.Sprintf("✅ %s 已被踢出\n原因: %s", targetName, reason))
	log.Printf("[踢出] %s(%d) in %s(%d) by %d, 原因: %s", targetName, target.ID, common.GetGroupName(chatID), chatID, modID, reason)
	return true
}

// ── /mute ─────────────────────────────────────────────────

func cmdMute(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID, modID int64) bool {
	target := getTargetUser(bot, msg, parts)
	if target == nil || target.ID == 0 {
		sendThenDel(bot, chatID, "用法：/mute @用户 [时长] [原因]\n或回复一条消息并发送 /mute [时长] [原因]")
		return true
	}

	if target.ID == modID {
		sendThenDel(bot, chatID, "❌ 你不能禁言自己")
		return true
	}

	// 检查是否是管理员
	member, err := bot.GetChatMember(
		tgbotapi.GetChatMemberConfig{
			ChatConfigWithUser: tgbotapi.ChatConfigWithUser{
				ChatID: chatID,
				UserID: target.ID,
			},
		},
	)
	if err == nil && (member.Status == "creator" || member.Status == "administrator") {
		sendThenDel(bot, chatID, "❌ 不能禁言管理员")
		return true
	}

	if err := tgapi.RestrictUser(bot, chatID, target.ID, tgapi.MutePermissions()); err != nil {
		sendThenDel(bot, chatID, fmt.Sprintf("❌ 禁言失败: %v", err))
		return true
	}

	targetName := target.FirstName
	if target.UserName != "" {
		targetName = "@" + target.UserName
	}
	sendThenDel(bot, chatID, fmt.Sprintf("🔇 %s 已被禁言", targetName))
	log.Printf("[禁言] %s(%d) in %s(%d) by %d", targetName, target.ID, common.GetGroupName(chatID), chatID, modID)
	return true
}

// ── /unmute ───────────────────────────────────────────────

func cmdUnmute(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID int64) bool {
	target := getTargetUser(bot, msg, nil)
	if target == nil || target.ID == 0 {
		sendThenDel(bot, chatID, "用法：回复一条消息并发送 /unmute")
		return true
	}

	if err := tgapi.RestrictUser(bot, chatID, target.ID, tgapi.UnmutePermissions()); err != nil {
		sendThenDel(bot, chatID, fmt.Sprintf("❌ 解除禁言失败: %v", err))
		return true
	}

	targetName := target.FirstName
	if target.UserName != "" {
		targetName = "@" + target.UserName
	}
	sendThenDel(bot, chatID, fmt.Sprintf("🔊 %s 已解除禁言", targetName))
	log.Printf("[解除禁言] %s(%d) in %s(%d)", targetName, target.ID, common.GetGroupName(chatID), chatID)
	return true
}

// ── /warn ─────────────────────────────────────────────────

func cmdWarn(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID, modID int64) bool {
	target := getTargetUser(bot, msg, parts)
	if target == nil || target.ID == 0 {
		sendThenDel(bot, chatID, "用法：/warn @用户 [原因]\n或回复一条消息并发送 /warn [原因]")
		return true
	}

	reason := "未提供原因"
	if msg.ReplyToMessage != nil && len(parts) >= 2 {
		reason = strings.Join(parts[1:], " ")
	} else if len(parts) >= 3 {
		reason = strings.Join(parts[2:], " ")
	}

	AddWarning(chatID, target.ID, modID, reason)
	count := GetWarningCount(chatID, target.ID)

	targetName := target.FirstName
	if target.UserName != "" {
		targetName = "@" + target.UserName
	}

	sendThenDel(bot, chatID, fmt.Sprintf("⚠️ %s 已被警告 (%d/3)\n原因: %s", targetName, count, reason))

	// 满 3 次自动封禁
	if count >= 3 {
		if err := tgapi.BanUser(bot, chatID, target.ID); err == nil {
			sendThenDel(bot, chatID, fmt.Sprintf("🚨 %s 累计 3 次警告，已自动封禁。", targetName))
			ClearWarnings(chatID, target.ID)
			go punish.SyncBan(bot, target.ID, chatID, "累计3次警告自动封禁")
		}
	}

	log.Printf("[警告] %s(%d) in %s(%d) by %d, 原因: %s (共%d次)", targetName, target.ID, common.GetGroupName(chatID), chatID, modID, reason, count)
	return true
}

// ── /warns ────────────────────────────────────────────────

func cmdWarns(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID int64) bool {
	target := getTargetUser(bot, msg, nil)
	if target == nil || target.ID == 0 {
		sendThenDel(bot, chatID, "用法：/warns @用户\n或回复一条消息发送 /warns")
		return true
	}

	warns := GetWarnings(chatID, target.ID)
	if len(warns) == 0 {
		sendThenDel(bot, chatID, fmt.Sprintf("✅ %s 没有警告记录", target.FirstName))
		return true
	}

	var sb strings.Builder
	targetName := target.FirstName
	if target.UserName != "" {
		targetName = "@" + target.UserName
	}
	sb.WriteString(fmt.Sprintf("📋 **%s 的警告记录** (共 %d 次/上限 3):\n\n", targetName, len(warns)))
	for i, w := range warns {
		sb.WriteString(fmt.Sprintf("%d. %s (由 %d)\n", i+1, w.Reason, w.Moderator))
	}

	reply := tgbotapi.NewMessage(chatID, sb.String())
	reply.ParseMode = "Markdown"
	tgapi.SendWithAutoDelete(bot, reply, common.DeleteDelay)
	return true
}

// ── /delwarn ──────────────────────────────────────────────

func cmdDelWarn(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID int64) bool {
	target := getTargetUser(bot, msg, parts)
	if target == nil || target.ID == 0 {
		sendThenDel(bot, chatID, "用法：/delwarn @用户 <序号>\n或回复一条消息发送 /delwarn <序号>")
		return true
	}

	idx := 0
	if len(parts) >= 3 {
		fmt.Sscanf(parts[2], "%d", &idx)
	}
	if idx < 1 {
		sendThenDel(bot, chatID, "❌ 请指定要删除的警告序号（从 1 开始）")
		return true
	}

	if RemoveWarning(chatID, target.ID, idx-1) {
		sendThenDel(bot, chatID, fmt.Sprintf("✅ 已删除 %s 的第 %d 条警告", target.FirstName, idx))
	} else {
		sendThenDel(bot, chatID, "❌ 未找到该警告")
	}
	return true
}

// ── /clearwarns ───────────────────────────────────────────

func cmdClearWarns(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID, modID int64) bool {
	target := getTargetUser(bot, msg, parts)
	if target == nil || target.ID == 0 {
		sendThenDel(bot, chatID, "用法：/clearwarns @用户\n或回复一条消息发送 /clearwarns")
		return true
	}

	ClearWarnings(chatID, target.ID)
	targetName := target.FirstName
	if target.UserName != "" {
		targetName = "@" + target.UserName
	}
	sendThenDel(bot, chatID, fmt.Sprintf("✅ %s 的所有警告已清除", targetName))
	log.Printf("[清除警告] %s(%d) in %s(%d) by %d", targetName, target.ID, common.GetGroupName(chatID), chatID, modID)
	return true
}
