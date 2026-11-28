package moderation

import (
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

func TestEditedMessageSelectedForModeration(t *testing.T) {
	message := &tgbotapi.Message{MessageID: 17, Chat: &tgbotapi.Chat{ID: -1001, Type: "supergroup"}}
	if !isGroupReviewUpdate(tgbotapi.Update{EditedMessage: message}) {
		t.Fatal("edited_message was not routed")
	}
	if !isGroupReviewUpdate(tgbotapi.Update{Message: message}) {
		t.Fatal("ordinary message stopped matching")
	}
	message.Text = "/help"
	if !isGroupReviewUpdate(tgbotapi.Update{EditedMessage: message}) {
		t.Fatal("edited command must pass version fencing")
	}
	if isGroupReviewUpdate(tgbotapi.Update{Message: message}) {
		t.Fatal("ordinary slash command should remain outside content moderation")
	}
}

func resetMessageVersionsForTest(t *testing.T) {
	t.Helper()
	editedVersions.Lock()
	oldLatest, oldOrder := editedVersions.latest, editedVersions.order
	editedVersions.latest, editedVersions.order = make(map[editedMessageKey]*messageVersionState), nil
	editedVersions.Unlock()
	t.Cleanup(func() {
		editedVersions.Lock()
		editedVersions.latest, editedVersions.order = oldLatest, oldOrder
		editedVersions.Unlock()
	})
}

func TestMessageVersionRejectsOutOfOrderAndFencesStaleTask(t *testing.T) {
	resetMessageVersionsForTest(t)
	key := editedMessageKey{chatID: -1001, messageID: 17}
	if !registerMessageVersion(key.chatID, key.messageID, 100) || !registerMessageVersion(key.chatID, key.messageID, 105) {
		t.Fatal("new version rejected")
	}
	if registerMessageVersion(key.chatID, key.messageID, 103) {
		t.Fatal("older update accepted")
	}
	task := &aiTask{chatID: key.chatID, msg: &tgbotapi.Message{MessageID: key.messageID}, messageVersion: 100, editedReview: true}
	called := false
	if withCurrentMessageVersion(task, func() { called = true }) || called {
		t.Fatal("stale task reached result application")
	}
	current := &aiTask{chatID: key.chatID, msg: &tgbotapi.Message{MessageID: key.messageID}, messageVersion: 105}
	if !withCurrentMessageVersion(current, func() { called = true }) || !called {
		t.Fatal("current task did not pass gate")
	}
}

func TestMessageVersionWatermarkIsBounded(t *testing.T) {
	resetMessageVersionsForTest(t)
	for i := 0; i < editedVersionLimit+25; i++ {
		registerMessageVersion(-1001, i+1, i+1)
	}
	editedVersions.Lock()
	defer editedVersions.Unlock()
	if len(editedVersions.latest) != editedVersionLimit {
		t.Fatalf("state count=%d want %d", len(editedVersions.latest), editedVersionLimit)
	}
}

func TestEditedReviewUsesOnlyCurrentContent(t *testing.T) {
	resetMessageVersionsForTest(t)
	msg := &tgbotapi.Message{MessageID: 23, Chat: &tgbotapi.Chat{ID: -1007, Type: "supergroup"}, From: &tgbotapi.User{ID: 77, FirstName: "member"}, Text: "  example  "}
	task := editedReviewTask(nil, msg, 200, "example")
	if task.observeOnly || !editedTask(task) || task.messageVersion != 200 || task.text != "example" || !task.preserveMessageUntilResult || task.userName != "member" {
		t.Fatalf("bad edit task: %#v", task)
	}
	if task.repeatCount != 0 || task.history != nil || task.rotationActive || task.crossGroup || task.isNewcomer {
		t.Fatalf("edited task inherited behavior state: %#v", task)
	}
	msg.ReplyToMessage = &tgbotapi.Message{Text: "quoted spam"}
	msg.Quote = &tgbotapi.TextQuote{Text: "external quoted spam"}
	if got := editedReviewContent(msg); got != "example" {
		t.Fatalf("edited review must contain own content only, got %q", got)
	}
}

func TestEditedReviewIsolationFlags(t *testing.T) {
	photo := &aiTask{preserveMessageUntilResult: true, messageVersion: 200}
	if editedTask(photo) {
		t.Fatal("ordinary preserved photo must not be treated as an edited review")
	}
	edited := &aiTask{editedReview: true, messageVersion: 200, userName: "real-user"}
	if got := modelReviewUserName(edited); got != "group-member" {
		t.Fatalf("model name=%q want anonymized label", got)
	}
	if got := modelReviewUserName(photo); got != "" {
		t.Fatalf("ordinary photo model name=%q want original empty name", got)
	}
	request := scoredDecisionRequest{skipProfileContext: true}
	if shouldResolveReviewProfile(request) {
		t.Fatal("edited review must skip Telegram profile resolution")
	}
	request.skipProfileContext = false
	if !shouldResolveReviewProfile(request) {
		t.Fatal("regular review must preserve existing profile resolution")
	}
}

func TestEditedReviewPolicyGate(t *testing.T) {
	tests := []struct {
		name   string
		result *common.AnalysisResult
		want   bool
	}{
		{"high-confidence current Qwen ad", &common.AnalysisResult{Category: "ad", Confidence: .99, Origin: "ai"}, true},
		{"normal edit", &common.AnalysisResult{Category: "normal", Confidence: .99, Origin: "ai"}, false},
		{"uncertain Qwen edit", &common.AnalysisResult{Category: "ad", Confidence: .55, Origin: "ai"}, false},
		{"Qwen unavailable", &common.AnalysisResult{Category: "ad", Confidence: .99, Origin: "ai_unavailable"}, false},
		{"fallback result", &common.AnalysisResult{Category: "ad", Confidence: .99, Origin: "ai_fallback"}, false},
		{"nil result", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			task := &aiTask{preserveMessageUntilResult: true, messageVersion: 200, editedReview: true}
			got := editedResultMayEnterPolicy(task, tt.result)
			if got != tt.want {
				t.Fatalf("editedResultMayEnterPolicy()=%v want %v", got, tt.want)
			}
		})
	}
}
