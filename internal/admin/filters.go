package admin

import (
	"fmt"
	"log"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

// HandleCustomFilters 检查自定义过滤规则，返回匹配结果
// text 已经过小写处理
func HandleCustomFilters(chatID int64, text string) *string {
	for _, f := range GetFilters(chatID) {
		if strings.Contains(text, strings.ToLower(f.Pattern)) {
			return &f.Category
		}
	}
	return nil
}

// ── /addfilter ────────────────────────────────────────────

func cmdAddFilter(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID int64) bool {
	if len(parts) < 3 {
		sendThenDel(bot, chatID, "用法：/addfilter <关键词> <ad|porn>\n例如：/addfilter 彩票广告 ad")
		return true
	}

	pattern := parts[1]
	category := "ad"
	if len(parts) >= 3 {
		cat := strings.ToLower(parts[2])
		if cat == "ad" || cat == "porn" {
			category = cat
		}
	}

	// 检查是否已存在
	for _, f := range GetFilters(chatID) {
		if f.Pattern == pattern {
			sendThenDel(bot, chatID, fmt.Sprintf("⚠️ 过滤词「%s」已存在", pattern))
			return true
		}
	}

	AddFilter(chatID, pattern, category)
	sendThenDel(bot, chatID, fmt.Sprintf("✅ 已添加过滤词: %s (%s)", pattern, category))
	return true
}

// ── /delfilter ────────────────────────────────────────────

func cmdDelFilter(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID int64) bool {
	if len(parts) < 2 {
		sendThenDel(bot, chatID, "用法：/delfilter <序号>\n查看序号请使用 /listfilters")
		return true
	}

	idx := 0
	fmt.Sscanf(parts[1], "%d", &idx)
	if idx < 1 {
		sendThenDel(bot, chatID, "❌ 请输入有效的序号（从 1 开始）")
		return true
	}

	if RemoveFilter(chatID, idx-1) {
		sendThenDel(bot, chatID, fmt.Sprintf("✅ 已删除第 %d 条过滤规则", idx))
	} else {
		sendThenDel(bot, chatID, "❌ 未找到该过滤规则")
	}
	return true
}

// ── /listfilters ──────────────────────────────────────────

func cmdListFilters(bot *tgbotapi.BotAPI, chatID int64) bool {
	filters := GetFilters(chatID)
	if len(filters) == 0 {
		sendThenDel(bot, chatID, "📋 当前群没有自定义过滤规则")
		return true
	}

	var sb strings.Builder
	sb.WriteString("📋 **自定义过滤规则：**\n\n")
	for i, f := range filters {
		sb.WriteString(fmt.Sprintf("%d. `%s` (%s)\n", i+1, f.Pattern, f.Category))
	}

	reply := tgbotapi.NewMessage(chatID, sb.String())
	reply.ParseMode = "Markdown"
	tgapi.SendWithAutoDelete(bot, reply, common.DeleteDelay)
	return true
}

// ── /rules ────────────────────────────────────────────────

func cmdRules(bot *tgbotapi.BotAPI, chatID int64) bool {
	text := GetRules(chatID)
	if text == "" {
		sendThenDel(bot, chatID, "📋 该群尚未设置规则。\n管理员可使用 /setrules 设置。")
		return true
	}
	msg := tgbotapi.NewMessage(chatID, "📋 **群规则：**\n\n"+text)
	msg.ParseMode = "Markdown"
	tgapi.SendWithAutoDelete(bot, msg, common.DeleteDelay)
	return true
}

// ── /setrules ─────────────────────────────────────────────

func cmdSetRules(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID int64) bool {
	if len(parts) < 2 {
		sendThenDel(bot, chatID, "用法：/setrules <规则内容>\n例如：/setrules 1. 禁止广告\\n2. 友善交流")
		return true
	}

	text := strings.Join(parts[1:], " ")
	text = strings.ReplaceAll(text, "\\n", "\n")
	SetRules(chatID, text)

	sendThenDel(bot, chatID, "✅ 群规则已更新！")
	log.Printf("[规则] %s(%d) 规则已更新", common.GetGroupName(chatID), chatID)
	return true
}

// ── 欢迎命令 ──────────────────────────────────────────────

func cmdWelcomeStatus(bot *tgbotapi.BotAPI, chatID int64) bool {
	cfg := GetWelcome(chatID)
	status := "🟢 已开启"
	if !cfg.Enabled {
		status = "🔴 已关闭"
	}
	tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, fmt.Sprintf("📊 **欢迎设置**\n\n状态: %s\n消息: %s\n\n/welcomeon - 开启\n/welcomeoff - 关闭\n/setwelcome <消息> - 自定义消息 (用 {name} 代表用户名, {id} 代表ID)", status, cfg.Text)), common.DeleteDelay)
	return true
}

func cmdWelcomeOnOff(bot *tgbotapi.BotAPI, chatID int64, on bool) bool {
	SetWelcomeEnabled(chatID, on)
	if on {
		sendThenDel(bot, chatID, "✅ 欢迎消息已开启")
	} else {
		sendThenDel(bot, chatID, "🛑 欢迎消息已关闭")
	}
	return true
}

func cmdSetWelcome(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID int64) bool {
	if len(parts) < 2 {
		sendThenDel(bot, chatID, "用法：/setwelcome <消息>\n使用 {name} 代表用户名，{id} 代表用户ID\n例如：/setwelcome 欢迎 {name} 加入！🎉")
		return true
	}

	text := strings.Join(parts[1:], " ")
	SetWelcomeText(chatID, text)
	sendThenDel(bot, chatID, fmt.Sprintf("✅ 欢迎消息已更新: %s", text))
	return true
}

// ── /info /whois ──────────────────────────────────────────

func cmdInfo(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID int64) bool {
	target := getTargetUser(bot, msg, nil)
	if target == nil || target.ID == 0 {
		sendThenDel(bot, chatID, "用法：回复一条消息发送 /info 或 /whois")
		return true
	}

	// 获取完整的成员信息
	member, err := tgapi.GetChatMember(bot,
		tgbotapi.GetChatMemberConfig{
			ChatConfigWithUser: tgbotapi.ChatConfigWithUser{
				ChatID: chatID,
				UserID: target.ID,
			},
		},
	)
	if err != nil {
		sendThenDel(bot, chatID, fmt.Sprintf("❌ 获取信息失败: %v", err))
		return true
	}

	targetName := target.FirstName
	if target.UserName != "" {
		targetName = "@" + target.UserName
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("👤 **用户信息**\n\n"))
	sb.WriteString(fmt.Sprintf("姓名: %s %s\n", target.FirstName, target.LastName))
	sb.WriteString(fmt.Sprintf("用户名: %s\n", targetName))
	sb.WriteString(fmt.Sprintf("ID: `%d`\n", target.ID))
	sb.WriteString(fmt.Sprintf("状态: %s\n", member.Status))

	// 警告数
	warnCount := GetWarningCount(chatID, target.ID)
	sb.WriteString(fmt.Sprintf("警告: %d/3\n", warnCount))

	reply := tgbotapi.NewMessage(chatID, sb.String())
	reply.ParseMode = "Markdown"
	tgapi.SendWithAutoDelete(bot, reply, common.DeleteDelay)
	return true
}

// ── /stats ────────────────────────────────────────────────

func cmdStats(bot *tgbotapi.BotAPI, chatID int64) bool {
	stats := GetStats(chatID, 7)
	if len(stats) == 0 {
		sendThenDel(bot, chatID, "📊 暂无统计数据")
		return true
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("📊 **%s 近7日统计**\n\n", common.GetGroupName(chatID)))
	total := 0
	for d, c := range stats {
		sb.WriteString(fmt.Sprintf("• %s: %d 条\n", d, c))
		total += c
	}
	sb.WriteString(fmt.Sprintf("\n**合计: %d 条**", total))

	reply := tgbotapi.NewMessage(chatID, sb.String())
	reply.ParseMode = "Markdown"
	tgapi.SendWithAutoDelete(bot, reply, common.DeleteDelay)
	return true
}
