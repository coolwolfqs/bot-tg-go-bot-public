package moderation

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestR165MessageUnmarshalHarvestsExtraVisibleTextAndTopKeys(t *testing.T) {
	raw := `{
		"message_id": 1286237,
		"date": 1795817154,
		"chat": {"id": -1001000000001, "type": "supergroup", "title": "北京"},
		"from": {"id": 9238096204, "first_name": "Sarah", "last_name": "Ramirez"},
		"paid_media": {
			"star_count": 1,
			"description": "🔥【霸王龙REX单机全功能】独立特征，一人一版本，点我进霸王龙交流群"
		}
	}`
	var msg tgbotapi.Message
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if !strings.Contains(msg.ExtraVisibleText, "霸王龙REX单机全功能") {
		t.Fatalf("ExtraVisibleText = %q, want 霸王龙REX单机全功能", msg.ExtraVisibleText)
	}
	if len(msg.RawTopKeys) != 1 || msg.RawTopKeys[0] != "paid_media" {
		t.Fatalf("RawTopKeys = %v, want [paid_media]", msg.RawTopKeys)
	}
}

func TestR165StructuredGameCheatVariantsDetectedAndNormalPollSafe(t *testing.T) {
	beginR121Test(t)
	_, bot := sharedR121Bot(t)

	spamCards := []struct {
		name  string
		title string
		tasks []string
	}{
		{
			name:  "Luciana DMA",
			title: "🔥冷热门dma项目/接游戏定制",
			tasks: []string{"猎杀对决/cod23/PuBg刷bp", "合作：@Lucky989898988", "点我进项目频道"},
		},
		{
			name:  "Emery Pixel",
			title: "♠️SJZ · Pixel【PX】内部天卡",
			tasks: []string{"100% 过最新反作弊深度逆向ACE", "TG : @ceyyli QQ:2104341371", "点我加入频道"},
		},
		{
			name:  "Sarah REX",
			title: "🔥【霸王龙REX单机全功能】",
			tasks: []string{"独立特征，一人一版本，保障绝对稳定性", "点我进霸王龙交流群"},
		},
		{
			name:  "Rosemary REX",
			title: "🔥REX-霸王龙",
			tasks: []string{"独家稳定透视-自瞄-范围-共享雷达", "无200T 不10年 可过查挂", "点我加入交流群"},
		},
		{
			name:  "Natalie BattleAim",
			title: "🔥BattleAim单机全功能DMA产品",
			tasks: []string{"告别拉闸内存解密，迎来全新算法解密，未到期周卡全额退款", "BattleAim官方交流群：@BattleaimGQ", "交流群点我进"},
		},
	}

	for i, tc := range spamCards {
		tasks := make([]tgbotapi.ChecklistTask, 0, len(tc.tasks))
		for _, text := range tc.tasks {
			tasks = append(tasks, tgbotapi.ChecklistTask{Text: text})
		}
		msg := &tgbotapi.Message{
			MessageID: 95000 + i,
			Chat:      &tgbotapi.Chat{ID: -1001000000001, Type: "supergroup"},
			From:      &tgbotapi.User{ID: int64(950000 + i), FirstName: tc.name},
			Checklist: &tgbotapi.Checklist{Title: tc.title, Tasks: tasks},
		}
		if !reviewStructuredMessage(bot, msg) {
			t.Errorf("%s: expected structured game-cheat checklist to be deleted", tc.name)
		}
	}

	normalPoll := &tgbotapi.Message{
		MessageID: 95100,
		Chat:      &tgbotapi.Chat{ID: -1001000000001, Type: "supergroup"},
		From:      &tgbotapi.User{ID: 950100, FirstName: "北京群友"},
		Poll: &tgbotapi.Poll{
			Question: "周末聚餐大家想去哪家？",
			Options: []tgbotapi.PollOption{
				{Text: "海底捞"},
				{Text: "烤鸭店"},
			},
		},
	}
	if reviewStructuredMessage(bot, normalPoll) {
		t.Fatal("normal group poll must not be deleted by structured ad rule")
	}
}

func TestR165VisionPhotosFallsBackToVideoAndAnimationThumbnails(t *testing.T) {
	videoMsg := &tgbotapi.Message{
		Video: &tgbotapi.Video{
			FileID:    "vid-1",
			Thumbnail: &tgbotapi.PhotoSize{FileID: "thumb-vid-1", FileSize: 12000},
		},
	}
	if got := visionPhotosFromMessage(videoMsg); len(got) != 1 || got[0].FileID != "thumb-vid-1" {
		t.Fatalf("video thumbnail fallback = %+v, want thumb-vid-1", got)
	}

	animMsg := &tgbotapi.Message{
		Animation: &tgbotapi.Animation{
			FileID:    "anim-1",
			Thumbnail: &tgbotapi.PhotoSize{FileID: "thumb-anim-1", FileSize: 8000},
		},
	}
	if got := visionPhotosFromMessage(animMsg); len(got) != 1 || got[0].FileID != "thumb-anim-1" {
		t.Fatalf("animation thumbnail fallback = %+v, want thumb-anim-1", got)
	}
}

func TestR165NewcomerEmptyMediaSlidingWindow(t *testing.T) {
	resetNewcomerEmptyMediaForTest()
	defer resetNewcomerEmptyMediaForTest()
	base := time.Date(2026, 11, 28, 6, 0, 0, 0, time.UTC)
	for i := 1; i <= 4; i++ {
		if got := recordNewcomerEmptyMedia(-1001000000001, 9197984961, base.Add(time.Duration(i)*5*time.Minute), ""); got != i {
			t.Fatalf("step %d: got %d, want %d", i, got, i)
		}
	}
	// After 31 minutes past the first 3 entries, window slides cleanly.
	if got := recordNewcomerEmptyMedia(-1001000000001, 9197984961, base.Add(46*time.Minute), ""); got != 2 {
		t.Fatalf("after slide: got %d, want 2", got)
	}
}

func TestR165NewcomerAlbumCountsAsOneEmptyMedia(t *testing.T) {
	resetNewcomerEmptyMediaForTest()
	defer resetNewcomerEmptyMediaForTest()
	now := time.Date(2026, 11, 28, 6, 0, 0, 0, time.UTC)
	var got int
	for i := 0; i < 8; i++ { // 8 张图的正常相册
		got = recordNewcomerEmptyMedia(-1001, 777, now.Add(time.Duration(i)*time.Second), "album-1")
	}
	if got != 1 {
		t.Fatalf("album of 8 photos counted %d, want 1", got)
	}
	if got = recordNewcomerEmptyMedia(-1001, 777, now.Add(time.Minute), "album-2"); got != 2 {
		t.Fatalf("second album counted %d, want 2", got)
	}
}

func TestR165UnmarshalIgnoresPinnedMessageText(t *testing.T) {
	raw := `{"message_id":1,"date":1,"chat":{"id":-100,"type":"supergroup"},"from":{"id":9,"first_name":"a"},
		"pinned_message":{"message_id":2,"date":1,"chat":{"id":-100,"type":"supergroup"},"text":"他人置顶内容 @someone_bot"}}`
	var msg tgbotapi.Message
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		t.Fatal(err)
	}
	if msg.ExtraVisibleText != "" {
		t.Fatalf("pinned message text leaked into sender text: %q", msg.ExtraVisibleText)
	}
}
