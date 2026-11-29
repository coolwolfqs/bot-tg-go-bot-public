package controlapi

import (
	"encoding/json"
	"net/http"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/telemetry"
)

func (s *Server) alertChannelsGet(w http.ResponseWriter, r *http.Request) {
	write(w, http.StatusOK, envelope(telemetry.LoadAlertConfig(), common.GetBotSettings().Version))
}

func (s *Server) alertChannelsPut(w http.ResponseWriter, r *http.Request) {
	var cfg telemetry.AlertChannelsConfig
	if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
		write(w, http.StatusBadRequest, map[string]any{"error": "请求体无效"})
		return
	}
	if err := telemetry.SaveAlertConfig(cfg); err != nil {
		write(w, http.StatusInternalServerError, map[string]any{"error": "保存告警配置失败", "detail": err.Error()})
		return
	}
	write(w, http.StatusOK, envelope(telemetry.LoadAlertConfig(), common.GetBotSettings().Version))
}

func (s *Server) alertChannelsTestPost(w http.ResponseWriter, r *http.Request) {
	var body struct {
		WebhookURL string `json:"webhookUrl"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	url := body.WebhookURL
	if url == "" {
		url = telemetry.LoadAlertConfig().WebhookURL
	}
	if err := telemetry.SendWebhookAlert(url, "[tg-go-bot] 告警通道测试", "收到此消息说明 8099 Webhook 告警通道已连通。", map[string]any{"test": true}); err != nil {
		write(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	write(w, http.StatusOK, envelope(map[string]any{"ok": true, "message": "测试告警发送成功"}, common.GetBotSettings().Version))
}
