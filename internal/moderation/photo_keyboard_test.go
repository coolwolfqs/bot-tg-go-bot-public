package moderation

import (
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
)

// 09-29 实锤（北京群）：新号 Joshua 进群 2 分钟后发「图片无 caption + 图片下
// inline keyboard 按钮」——按钮文字 点击.加我.联系 / 点击.同城.安排 / 点击.同城.速约
// 全部指向 t.me/example_spam，via_bot=PostBot。文字链（Text/Caption/关键词/AI）全程
// 看不到按钮内容 → text=="" 分支静默放行，journal 零记录。
// R63 的 ReplyMarkup 检测是唯一能命中该形态的规则层。

func strPtr(u string) *string { return &u }

// TestCheckInlineKeyboardSpamRealSample 用 09-29 漏判消息的原始按钮数据回归
func TestCheckInlineKeyboardSpamRealSample(t *testing.T) {
	rm := &tgbotapi.InlineKeyboardMarkup{InlineKeyboard: [][]tgbotapi.InlineKeyboardButton{
		{{Text: "点击.加我.联系", URL: strPtr("https://t.me/example_spam")}},
		{{Text: "点击.‌同⁠城.​安排​", URL: strPtr("https://t.me/example_spam")}},
		{{Text: "点击.同​城‍.‌速约", URL: strPtr("https://t.me/example_spam")}},
	}}
	if !checkInlineKeyboardSpam(rm) {
		t.Fatal("09-29 实锤按钮（加我/同城/速约 + t.me 链接）必须命中纯图菜单检测")
	}
	// 逐按钮独立验证：任一带 t.me 的按钮即命中
	for i, row := range rm.InlineKeyboard {
		if !checkInlineKeyboardSpam(&tgbotapi.InlineKeyboardMarkup{InlineKeyboard: [][]tgbotapi.InlineKeyboardButton{row}}) {
			t.Fatalf("第 %d 个按钮应单独命中", i+1)
		}
	}
}

// TestCheckInlineKeyboardSpamBenign 正常数据按钮/空键盘不命中（防误伤）
func TestCheckInlineKeyboardSpamBenign(t *testing.T) {
	cases := []*tgbotapi.InlineKeyboardMarkup{
		nil,
		{InlineKeyboard: [][]tgbotapi.InlineKeyboardButton{}},
		// 纯 callback 数据按钮（投票/翻页类，无 URL 无广告词）
		{InlineKeyboard: [][]tgbotapi.InlineKeyboardButton{
			{{Text: "选项一", CallbackData: strPtr("vote_1")}, {Text: "选项二", CallbackData: strPtr("vote_2")}},
		}},
		// 非 t.me 的普通链接按钮且按钮文字无引流词
		{InlineKeyboard: [][]tgbotapi.InlineKeyboardButton{
			{{Text: "项目文档", URL: strPtr("https://example.com/docs")}},
		}},
	}
	for i, rm := range cases {
		if checkInlineKeyboardSpam(rm) {
			t.Fatalf("用例 %d 不应命中（误伤风险）", i+1)
		}
	}
}

// TestPurePhotoAdKeyboardBan 纯图（无 caption）+ 广告按钮 → 直接处置（删除+禁言），
// 不得走 text=="" 的静默放行分支
func TestPurePhotoAdKeyboardBan(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)
	const chat = int64(-1009007)
	const uid = int64(8007)
	common.SetModeration(chat, true)

	msg := &tgbotapi.Message{
		MessageID: 210,
		Chat:      &tgbotapi.Chat{ID: chat, Type: "supergroup", Title: "菜单按钮测试群"},
		From:      &tgbotapi.User{ID: uid, FirstName: "引流号", UserName: "peter7", IsBot: false},
		Photo: []tgbotapi.PhotoSize{
			{FileID: "fake_photo_kb", FileUniqueID: "fake_unique_kb", Width: 634, Height: 634},
		},
		ReplyMarkup: &tgbotapi.InlineKeyboardMarkup{InlineKeyboard: [][]tgbotapi.InlineKeyboardButton{
			{{Text: "点击.加我.联系", URL: strPtr("https://t.me/example_spam")}},
			{{Text: "点击.同城.速约", URL: strPtr("https://t.me/example_spam")}},
		}},
	}

	seedAdmin(chat, uid, false)
	HandleGroupMessage(bot, msg)

	if !banned(uid) {
		t.Fatalf("纯图+广告按钮消息应进入处置链并记录封禁/禁言（banned=false, warn=%d）", punish.WarnCount(uid))
	}
}
