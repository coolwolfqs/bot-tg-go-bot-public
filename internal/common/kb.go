package common

import (
	"fmt"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// VoteKeyboard 投票键盘（审核模块使用）
func VoteKeyboard() tgbotapi.InlineKeyboardMarkup {
	return VoteKeyboardWithCounts(0, 0)
}

// VoteKeyboardWithCounts renders the shared vote card with the current counts.
// Telegram inline keyboards cannot disable a button for only one voter, so the
// per-user acknowledgement is sent through answerCallbackQuery while the
// shared card exposes the aggregate state to everyone in the group.
func VoteKeyboardWithCounts(spamVotes, cleanVotes int) tgbotapi.InlineKeyboardMarkup {
	spamLabel := "🚫 垃圾信息"
	cleanLabel := "✅ 正常内容"
	if spamVotes > 0 {
		spamLabel = fmt.Sprintf("🚫 垃圾信息 · %d", spamVotes)
	}
	if cleanVotes > 0 {
		cleanLabel = fmt.Sprintf("✅ 正常内容 · %d", cleanVotes)
	}
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(spamLabel, "vote_spam"),
			tgbotapi.NewInlineKeyboardButtonData(cleanLabel, "vote_clean"),
		),
	)
}
