package blackbox

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestBBStructuredSpam(t *testing.T) {
	tests := []struct {
		name, payload string
		delete        bool
	}{
		{"checklist advertisement", `"checklist":{"title":"霸王龙REX单机全功能","tasks":[{"id":1,"text":"随机独立特征，一人一版本"},{"id":2,"text":"交流：@example_REX"}]}`, true},
		{"forwarded DMA advertisement", `"forward_origin":{"type":"channel","date":1700000000,"chat":{"id":-1001119,"type":"channel"},"message_id":25},"checklist":{"title":"三角洲超内HD全功能公益中","tasks":[{"id":1,"text":"稳定四月无拉闸"},{"id":2,"text":"全产品 dma 纯算法公益"},{"id":3,"text":"用户交流：@example_dma"}]}`, true},
		{"poll option advertisement", `"poll":{"question":"选哪个方案","options":[{"text":"单机全功能，一人一版本"},{"text":"联系 @example_REX"}]}`, true},
		{"ordinary forwarded checklist", `"forward_origin":{"type":"channel","date":1700000000,"chat":{"id":-1001119,"type":"channel"},"message_id":25},"checklist":{"title":"周末徒步","tasks":[{"id":1,"text":"联系 @example_trip 确认集合时间"}]}`, false},
		{"technical survey", `"poll":{"question":"DMA 控制器技术讨论","options":[{"text":"看驱动文档"},{"text":"联系 @example_dev 交流"}]}`, false},
		{"hidden Telegram contact after emoji", `"poll":{"question":"单机全功能，一人一版本","options":[{"text":"详情"},{"text":"📌联系供应方","text_entities":[{"type":"text_link","offset":2,"length":5,"url":"https://t.me/example_sales"}]}]}`, true},
		{"lookalike contact domain", `"poll":{"question":"单机全功能，一人一版本","options":[{"text":"详情"},{"text":"联系供应方","text_entities":[{"type":"text_link","offset":0,"length":5,"url":"https://t.me.example.org/example_sales"}]}]}`, false},
		{"unrelated link and contact label", `"poll":{"question":"单机全功能，一人一版本","options":[{"text":"联系编辑；引用来源","text_entities":[{"type":"text_link","offset":5,"length":4,"url":"https://t.me/example_source"}]},{"text":"原文"}]}`, false},
	}
	h := newHarness(t)
	h.mock.setMember(h.chat, adminU, "administrator")
	for i, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			id := 81000 + i
			body := fmt.Sprintf(`{"update_id":%d,"message":{"message_id":%d,"chat":{"id":%d,"type":"supergroup"},"from":{"id":%d,"first_name":"成员"},%s}}`, id, id, h.chat, id, test.payload)
			var update tgbotapi.Update
			if err := json.Unmarshal([]byte(body), &update); err != nil {
				t.Fatal(err)
			}
			h.dispatch(update)
			deleted := func() bool {
				for _, call := range h.callsInChat("deleteMessage", h.chat) {
					if call.Params["message_id"] == fmt.Sprint(id) {
						return true
					}
				}
				return false
			}
			if test.delete && !h.waitFor("结构化广告删除", 2*time.Second, deleted) {
				t.Fatal("advertisement was not deleted")
			}
			h.settle(t)
			if deleted() != test.delete {
				t.Fatalf("deleted = %v, want %v", deleted(), test.delete)
			}
		})
	}
	var edited tgbotapi.Update
	body := fmt.Sprintf(`{"update_id":82001,"edited_message":{"message_id":82000,"chat":{"id":%d,"type":"supergroup"},"from":{"id":90001,"first_name":"成员"},%s}}`, h.chat, tests[0].payload)
	if err := json.Unmarshal([]byte(body), &edited); err != nil {
		t.Fatal(err)
	}
	h.dispatch(edited)
	adminMessage := *edited.EditedMessage
	adminMessage.MessageID = 82002
	adminMessage.From = &tgbotapi.User{ID: adminU, FirstName: "管理员"}
	h.dispatch(tgbotapi.Update{UpdateID: 82002, Message: &adminMessage})
	h.settle(t)
	editedDeleted := false
	for _, call := range h.callsInChat("deleteMessage", h.chat) {
		switch call.Params["message_id"] {
		case "82000":
			editedDeleted = true
		case "82002":
			t.Fatal("administrator checklist must be exempt")
		}
	}
	if !editedDeleted {
		t.Fatal("edited checklist advertisement was not deleted")
	}
	if h.mock.called("restrictChatMember") || h.mock.called("banChatMember") {
		t.Fatal("structured content must not trigger account punishment")
	}
}
