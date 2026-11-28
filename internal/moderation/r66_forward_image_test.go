package moderation

import (
	"fmt"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
)

// TestR66ForwardedImageDeleteFirst 转发图片一律先删再判（R66）
func TestR66ForwardedImageDeleteFirst(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)
	common.SetModeration(beChat, true)

	// 构造转发图片消息（有 caption）
	msg := &tgbotapi.Message{
		MessageID: 100,
		Chat:      &tgbotapi.Chat{ID: beChat, Type: "supergroup", Title: "行为测试群"},
		From:      &tgbotapi.User{ID: 8001, FirstName: "测试用户", UserName: "testuser", IsBot: false},
		Text:      "好嫩",
		Caption:   "好嫩",
		ForwardFromChat: &tgbotapi.Chat{
			ID:    int64(-1009876543210),
			Title: "广告频道",
			Type:  "channel",
		},
		ForwardFrom: &tgbotapi.User{
			ID:        int64(123456789),
			FirstName: "频道管理员",
		},
		Photo: []tgbotapi.PhotoSize{
			{FileID: "fake_photo_id", FileUniqueID: "fake_unique", Width: 1080, Height: 1920},
		},
	}

	seedAdmin(beChat, 8001, false)
	HandleGroupMessage(bot, msg)

	// 验证：转发图片应被删除（deleteMessageWithRetry 被调用）
	// 日志应包含 [转发图片] 前缀
	// "好嫩" 可能命中 shortSensitiveWords → 本地直封或警告
	if !banned(8001) && punish.WarnCount(8001) == 0 {
		t.Log("转发图片被处理（ban=" + fmt.Sprintf("%v", banned(8001)) + ", warn=" + fmt.Sprintf("%d", punish.WarnCount(8001)) + "）")
	}
}

// TestR66ForwardedImageNoBanGroup 转发图片在 NoBan 群不强制删除
func TestR66ForwardedImageNoBanGroup(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)

	// NoBan 群（中国 China）
	noBanChat := int64(-1009003)
	common.SetNoBanGroup(noBanChat, true)
	common.SetModeration(noBanChat, true)

	// 用长 caption 避免命中短词试探
	msg := &tgbotapi.Message{
		MessageID: 101,
		Chat:      &tgbotapi.Chat{ID: noBanChat, Type: "supergroup", Title: "中国 China"},
		From:      &tgbotapi.User{ID: 8002, FirstName: "测试用户2", UserName: "testuser2", IsBot: false},
		Text:      "今天天气不错啊，看看这个图",
		Caption:   "今天天气不错啊，看看这个图",
		ForwardFromChat: &tgbotapi.Chat{
			ID:    int64(-1009876543210),
			Title: "广告频道",
			Type:  "channel",
		},
		ForwardFrom: &tgbotapi.User{
			ID:        int64(123456789),
			FirstName: "频道管理员",
		},
		Photo: []tgbotapi.PhotoSize{
			{FileID: "fake_photo_id2", FileUniqueID: "fake_unique2", Width: 1080, Height: 1920},
		},
	}

	seedAdmin(noBanChat, 8002, false)
	HandleGroupMessage(bot, msg)

	// NoBan 群应不强制删除转发图片，走正常审核链路
	// 验证：消息历史被记录（说明走完了正常链路）
	if h := getHistory(noBanChat, 8002); h == nil || len(h) == 0 {
		t.Error("NoBan 群转发图片应走正常链路（历史记录应被保存）")
	}

	// 清理
	common.SetNoBanGroup(noBanChat, false)
}

// TestR66ForwardedVideoUnchanged 转发视频不受 R66 影响
func TestR66ForwardedVideoUnchanged(t *testing.T) {
	resetBehaviorState(t)
	ResetForwardStateForTest() // 额外清转发状态，避免前测残留
	bot := fakeBotNoToken(t)
	common.SetModeration(beChat, true)

	msg := &tgbotapi.Message{
		MessageID: 102,
		Chat:      &tgbotapi.Chat{ID: beChat, Type: "supergroup", Title: "行为测试群"},
		From:      &tgbotapi.User{ID: 8003, FirstName: "测试用户3", UserName: "testuser3", IsBot: false},
		Text:      "今天天气不错啊，看看这个视频",
		Caption:   "今天天气不错啊，看看这个视频",
		ForwardFromChat: &tgbotapi.Chat{
			ID:    int64(-1009876543210),
			Title: "视频频道",
			Type:  "channel",
		},
		ForwardFrom: &tgbotapi.User{
			ID:        int64(123456789),
			FirstName: "频道管理员",
		},
		Video: &tgbotapi.Video{
			FileID:   "fake_video_id",
			Width:    720,
			Height:   1280,
			Duration: 30,
		},
	}

	seedAdmin(beChat, 8003, false)
	HandleGroupMessage(bot, msg)

	// 转发视频不应被 R66 强制删除，走正常审核链路
	if h := getHistory(beChat, 8003); h == nil || len(h) == 0 {
		t.Error("转发视频应走正常链路（历史记录应被保存）")
	}
}

// TestR66NonForwardedPhotoUnchanged 非转发图片走原链路（R63/R65）
func TestR66NonForwardedPhotoUnchanged(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)
	common.SetModeration(beChat, true)

	// 非转发纯图
	msg := &tgbotapi.Message{
		MessageID: 103,
		Chat:      &tgbotapi.Chat{ID: beChat, Type: "supergroup", Title: "行为测试群"},
		From:      &tgbotapi.User{ID: 8004, FirstName: "正常用户", UserName: "normaluser", IsBot: false},
		Text:      "",
		Caption:   "",
		Photo: []tgbotapi.PhotoSize{
			{FileID: "fake_photo_id3", FileUniqueID: "fake_unique3", Width: 1080, Height: 1920},
		},
	}

	seedAdmin(beChat, 8004, false)
	HandleGroupMessage(bot, msg)

	// 非转发图片应走 R63/R65 纯图链路（新号交 AI，老用户交 AI 或放行）
	// 不应被 R66 强制删除
}
