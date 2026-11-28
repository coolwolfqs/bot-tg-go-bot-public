package blackbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestBBJoinLeaveServiceMessagesEnterDurableCleanup(t *testing.T) {
	h := newHarness(t)
	outbox := filepath.Join(t.TempDir(), "delete_outbox.jsonl")
	t.Setenv("DELETE_OUTBOX_PATH", outbox)
	joinID, leaveID := 880001, 880002

	h.dispatch(tgbotapi.Update{Message: &tgbotapi.Message{
		MessageID:      joinID,
		Chat:           &tgbotapi.Chat{ID: h.chat, Type: "supergroup"},
		NewChatMembers: []tgbotapi.User{{ID: 70001, FirstName: "新成员"}},
	}})
	h.dispatch(tgbotapi.Update{Message: &tgbotapi.Message{
		MessageID:      leaveID,
		Chat:           &tgbotapi.Chat{ID: h.chat, Type: "supergroup"},
		LeftChatMember: &tgbotapi.User{ID: 70002, FirstName: "离开成员"},
	}})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(outbox)
		if err == nil {
			seen := map[int]bool{}
			for _, line := range splitNonEmpty(raw) {
				var event struct {
					Op   string `json:"op"`
					Task *struct {
						MessageID int    `json:"message_id"`
						Reason    string `json:"reason"`
					} `json:"task"`
				}
				if json.Unmarshal([]byte(line), &event) == nil && event.Op == "upsert" && event.Task != nil && event.Task.Reason == "system" {
					seen[event.Task.MessageID] = true
				}
			}
			if seen[joinID] && seen[leaveID] {
				return
			}
		}
		// R118 保留：outbox 落盘轮询的**间隔**（条件驱动循环，非固定等待）。
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("join/leave service messages were not durably queued: %s", outbox)
}

func splitNonEmpty(raw []byte) []string {
	lines := make([]string, 0)
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}
