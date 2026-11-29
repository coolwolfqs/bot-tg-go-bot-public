package moderation

// R121 P4：AI 遥测补身份（chatId/userId）—— 解锁"漏放"（假阴性）度量。
// 仅新增遥测字段，不改变任何决策行为。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/telemetry"
)

func newNormalAIServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{
				{"message": map[string]interface{}{"content": `{"category":"normal","confidence":0.95,"reason":"test"}`}},
			},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAIModelStageTelemetryCarriesIdentity(t *testing.T) {
	telemetry.ResetForTest()
	t.Cleanup(telemetry.ResetForTest)
	srv := newNormalAIServer(t)
	previous := common.GetConfig()
	common.SetConfig(&common.Config{APIBase: srv.URL, APIKey: "test-key", AIModel: "test-model"})
	t.Cleanup(func() { common.SetConfig(previous) })

	chatID, userID := int64(-100770011), int64(770011)
	correlationID := "corr-r121-p4-stage"
	_ = aiAnalyzeWithSignalsForChatUser(chatID, userID, "欢迎交流", nil, "用户", nil, 0, 0, nil, nil,
		0, false, 0, 0, 0, false, false, "", 0, nil, false, false, false, nil, correlationID)

	found := false
	for _, e := range telemetry.Snapshot().Recent {
		if e.Type == "moderation_model_stage" && e.CorrelationID == correlationID {
			found = true
			if e.ChatID != chatID || e.UserID != userID {
				t.Fatalf("moderation_model_stage 应带身份: chat=%d user=%d, got chat=%d user=%d", chatID, userID, e.ChatID, e.UserID)
			}
		}
	}
	if !found {
		t.Fatal("未找到 moderation_model_stage 事件")
	}
}

func TestAIModelObservationTelemetryCarriesIdentity(t *testing.T) {
	telemetry.ResetForTest()
	t.Cleanup(telemetry.ResetForTest)
	srv := newNormalAIServer(t)
	previous := common.GetConfig()
	common.SetConfig(&common.Config{APIBase: srv.URL, APIKey: "test-key", AIModel: "test-model"})
	t.Cleanup(func() { common.SetConfig(previous) })
	beginR121Test(t)
	mock, bot := sharedR121Bot(t)
	chatID, userID := int64(-100770012), int64(770012)
	_ = mock
	task := &aiTask{
		bot: bot, msg: tgbotapiMessageForTest(chatID, 8101),
		chatID: chatID, userID: userID, userName: "用户", text: "欢迎交流",
		enqueuedAt: time.Now(),
	}
	processAITask(task)

	found := false
	for _, e := range telemetry.Snapshot().Recent {
		if e.Type == "model_observation" {
			found = true
			if e.ChatID != chatID || e.UserID != userID {
				t.Fatalf("model_observation 应带身份: chat=%d user=%d, got chat=%d user=%d", chatID, userID, e.ChatID, e.UserID)
			}
		}
	}
	if !found {
		t.Fatal("未找到 model_observation 事件")
	}
}
