package platform

import (
	"fmt"
	"log"
	"os"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/appeal"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

// HandlePlatformCommand 处理平台级命令（审核开关、托管配置、通用命令）。
// 返回 true 表示已处理。由路由平台在 HandleAdminCommand 未命中时调用。
func HandlePlatformCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) bool {
	chatID := msg.Chat.ID
	userID := msg.From.ID
	text := strings.TrimSpace(msg.Text)

	// 提取命令（去除 @botusername）
	parts := strings.Fields(text)
	if len(parts) == 0 {
		return false
	}
	cmd := strings.ToLower(parts[0])
	cmd = strings.Split(cmd, "@")[0] // 移除 @botusername

	// 检查是否是管理员
	isAdmin := false
	if msg.Chat.IsPrivate() {
		isAdmin = true // 私聊命令需要额外验证，暂时允许
	} else {
		member, err := tgapi.GetChatMember(bot,
			tgbotapi.GetChatMemberConfig{
				ChatConfigWithUser: tgbotapi.ChatConfigWithUser{
					ChatID: chatID,
					UserID: userID,
				},
			},
		)
		if err == nil {
			isAdmin = member.Status == "creator" || member.Status == "administrator"
		}
	}

	switch cmd {
	case "/id":
		reply := fmt.Sprintf("🆔 当前群 ID: `%d`\n你的用户 ID: `%d`", chatID, userID)
		msg := tgbotapi.NewMessage(chatID, reply)
		msg.ParseMode = "Markdown"
		tgapi.SendWithAutoDelete(bot, msg, common.DeleteDelay)

	case "/start":
		// 群内 /start 忽略
		if !msg.Chat.IsPrivate() {
			return true
		}
		appeal.HandlePrivateMessage(bot, msg)

	case "/modon":
		if !isAdmin {
			tgapi.Send(bot, tgbotapi.NewMessage(chatID, "❌ 仅管理员可使用此命令"))
			return true
		}
		if err := common.PublishGroupState(common.GroupStateVersion(), chatID, true, fmt.Sprintf("/modon by %d", userID)); err != nil {
			tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, fmt.Sprintf("❌ 审核状态保存失败: %v", err)), common.DeleteDelay)
			return true
		}
		reply := fmt.Sprintf("✅ 内容审核已开启 for %s", common.GetGroupName(chatID))
		replyMsg := tgbotapi.NewMessage(chatID, reply)
		tgapi.SendWithAutoDelete(bot, replyMsg, common.DeleteDelay)
		log.Printf("[审核] 开启: %s(%d) by %s", common.GetGroupName(chatID), chatID, msg.From.FirstName)

	case "/modoff":
		if !isAdmin {
			tgapi.Send(bot, tgbotapi.NewMessage(chatID, "❌ 仅管理员可使用此命令"))
			return true
		}
		if err := common.PublishGroupState(common.GroupStateVersion(), chatID, false, fmt.Sprintf("/modoff by %d", userID)); err != nil {
			tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, fmt.Sprintf("❌ 审核状态保存失败: %v", err)), common.DeleteDelay)
			return true
		}
		reply := fmt.Sprintf("🛑 内容审核已关闭 for %s", common.GetGroupName(chatID))
		replyMsg := tgbotapi.NewMessage(chatID, reply)
		tgapi.SendWithAutoDelete(bot, replyMsg, common.DeleteDelay)
		log.Printf("[审核] 关闭: %s(%d) by %s", common.GetGroupName(chatID), chatID, msg.From.FirstName)

	case "/modstatus":
		enabled := common.IsModerationEnabled(chatID)
		status := "🟢 已开启"
		if !enabled {
			status = "🔴 已关闭"
		}
		reply := fmt.Sprintf("📊 内容审核状态: %s\n群组: %s", status, common.GetGroupName(chatID))
		tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, reply), common.DeleteDelay)

	case "/help":
		helpText := `🤖 ** Telegram 解封助手 + 群管机器人 **

		**私聊命令：**
		/start — 开始解封/解禁申诉
		/cancel — 取消当前操作

		**群管理员命令：**
		/id — 查看群组和用户 ID
		/modon — 开启 AI 内容审核
		/modoff — 关闭 AI 内容审核
		/modstatus — 查看审核状态
		/list — 列出所有托管群
		/target <群ID> <群名> — 添加托管群
		/untarget <群ID> — 移除托管群
		/reload — 重载配置
		/help — 显示此帮助`

		msg := tgbotapi.NewMessage(chatID, helpText)
		msg.ParseMode = "Markdown"
		tgapi.SendWithAutoDelete(bot, msg, common.DeleteDelay)

	case "/target", "/untarget", "/list", "/reload":
		if !isAdmin || msg.Chat.IsPrivate() {
			tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, "❌ 请在群内以管理员身份使用此命令"), common.DeleteDelay)
			return true
		}

		switch cmd {
		case "/list":
			cfg := common.GetConfig()
			var sb strings.Builder
			sb.WriteString("📋 **托管群列表：\n\n")
			if cfg != nil {
				for _, g := range cfg.ManagedGroups {
					sb.WriteString(fmt.Sprintf("• %s (`%d`)\n", g.Name, g.ID))
				}
			}
			reply := tgbotapi.NewMessage(chatID, sb.String())
			reply.ParseMode = "Markdown"
			tgapi.SendWithAutoDelete(bot, reply, common.DeleteDelay)
		case "/target":
			if len(parts) < 3 {
				tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, "用法：/target <群ID> <群名>\n例如：/target -1001234567890 新群"), common.DeleteDelay)
				return true
			}

			// 解析群 ID
			cidStr := parts[1]
			var cid int64
			if _, err := fmt.Sscanf(cidStr, "%d", &cid); err != nil {
				tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, "❌ 群ID格式错误，请输入数字。\n用法：/target <群ID> <群名>"), common.DeleteDelay)
				return true
			}

			if _, err := tgapi.GetChat(bot, tgbotapi.ChatInfoConfig{ChatConfig: tgbotapi.ChatConfig{ChatID: cid}}); err != nil {
				tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, "❌ 机器人不在该群中，或群ID无效。请先将机器人拉入目标群。"), common.DeleteDelay)
				return true
			}

			// 群名（取第一个参数之后的所有内容作为群名）
			groupName := strings.Join(parts[2:], " ")

			ownerID := common.GetOwnerID()
			_, added, err := common.AddManagedGroup(cid, groupName, ownerID, fmt.Sprintf("/target by %d", userID))
			if err != nil {
				tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, fmt.Sprintf("❌ 保存配置失败: %v", err)), common.DeleteDelay)
				return true
			}
			if !added {
				tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, fmt.Sprintf("⚠️ 群 %s (%d) 已在托管列表中。", groupName, cid)), common.DeleteDelay)
				return true
			}

			tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, fmt.Sprintf("✅ 已添加托管群：%s (%d)", groupName, cid)), common.DeleteDelay)
			log.Printf("[配置] 添加群: %s(%d) by %s", groupName, cid, msg.From.FirstName)

		case "/untarget":
			if len(parts) < 2 {
				tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, "用法：/untarget <群ID>\n例如：/untarget -1001234567890"), common.DeleteDelay)
				return true
			}

			cidStr := parts[1]
			var cid int64
			if _, err := fmt.Sscanf(cidStr, "%d", &cid); err != nil {
				tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, "❌ 群ID格式错误，请输入数字。"), common.DeleteDelay)
				return true
			}

			ownerID := common.GetOwnerID()
			_, name, removed, err := common.RemoveManagedGroup(cid, ownerID, fmt.Sprintf("/untarget by %d", userID))
			if err != nil {
				tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, fmt.Sprintf("❌ 保存配置失败: %v", err)), common.DeleteDelay)
				return true
			}
			if !removed {
				tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, fmt.Sprintf("❌ 群 %d 不在托管列表中。", cid)), common.DeleteDelay)
				return true
			}

			tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, fmt.Sprintf("✅ 已移除托管群：%s (%d)", name, cid)), common.DeleteDelay)
			log.Printf("[配置] 移除群: %s(%d) by %s", name, cid, msg.From.FirstName)

		case "/reload":
			cfgPath := common.GetConfigPath()
			if cfgPath == "" {
				cfgPath = os.Getenv("CONFIG_PATH")
			}
			newCfg, err := common.ReloadConfig(cfgPath)
			if err != nil {
				tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, fmt.Sprintf("❌ 重载配置失败: %v", err)), common.DeleteDelay)
				return true
			}
			tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, fmt.Sprintf("✅ 配置已重载（%d 个托管群）", len(newCfg.ManagedGroups))), common.DeleteDelay)
			log.Printf("[配置] 重载完成: %d 个群", len(newCfg.ManagedGroups))
		}

	case "/cancel":
		// 清除申诉状态（appeal 模块自有状态，无需平台操作）
		tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, "✅ 已取消"), common.DeleteDelay)
	}

	return false
}
