package appeal

import (
	"fmt"
	"strconv"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

// ActionKeyboard 操作选择键盘
func ActionKeyboard() tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("🔓 解封", "act_unban"),
			tgbotapi.NewInlineKeyboardButtonData("🔊 解除禁言", "act_unmute"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("❌ 取消", "cancel"),
		),
	)
}

// GroupKeyboard 群组选择键盘
func GroupKeyboard() tgbotapi.InlineKeyboardMarkup {
	cfg := common.GetConfig()
	var rows [][]tgbotapi.InlineKeyboardButton

	for _, g := range cfg.ManagedGroups {
		cbData := "g_" + formatCID(g.ID)
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("📍 "+g.Name, cbData),
		))
	}

	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("❌ 取消", "cancel"),
	))

	return tgbotapi.NewInlineKeyboardMarkup(rows...)
}

// RestrictedGroupKeyboard 只列出**确实被限制**的群（R124：不再列出全部托管群）。
// 回调数据沿用既有的 `g_<cid>` 格式，保证旧消息上的按钮仍然可用。
func RestrictedGroupKeyboard(groups []appealRestrictedGroup) tgbotapi.InlineKeyboardMarkup {
	var rows [][]tgbotapi.InlineKeyboardButton
	for _, g := range groups {
		label := "📍 " + g.Name
		if g.Action == "unban" {
			label += "（封禁）"
		} else {
			label += "（禁言）"
		}
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(label, "g_"+formatCID(g.ChatID)),
		))
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData("❌ 取消", "cancel"),
	))
	return tgbotapi.NewInlineKeyboardMarkup(rows...)
}

// ConfirmKeyboard 确认键盘
func ConfirmKeyboard() tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("✅ 确认是我", "yes"),
			tgbotapi.NewInlineKeyboardButtonData("❌ 取消", "cancel"),
		),
	)
}

// formatCID 把群 ID 格式化为字符串（保留负号）
func formatCID(cid int64) string {
	return strconv.FormatInt(cid, 10)
}

// ParseCID 从字符串解析群 ID
func ParseCID(s string) (int64, error) {
	return strconv.ParseInt(s, 10, 64)
}

// FormatCID 导出版
func FormatCID(cid int64) string {
	return formatCID(cid)
}

func init() {
	_ = fmt.Sprintf // keep fmt import available
}
