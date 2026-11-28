package controlapi

import (
	"net/http"
	"time"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/model"
	"tg-go-bot/internal/telemetry"
)

type MetricsProfile struct {
	GeneratedAt       string                       `json:"generatedAt"`
	Business          telemetry.BusinessMetrics    `json:"business"`
	Model             model.RuntimeSnapshot        `json:"model"`
	ModelFallbackRate float64                      `json:"modelFallbackRate"`
	Operations        telemetry.OperationsSnapshot `json:"operations"`
	TelegramNetwork   TelegramNetworkSnapshot      `json:"telegramNetwork"`
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	business, err := telemetry.BusinessSnapshot()
	if err != nil {
		write(w, http.StatusServiceUnavailable, map[string]any{"error": "业务事件投影不可用", "detail": err.Error()})
		return
	}
	modelRuntime := model.RuntimeStatus()
	fallbackRate := 0.0
	if modelRuntime.Requests > 0 {
		fallbackRate = float64(modelRuntime.Fallbacks) / float64(modelRuntime.Requests)
	}
	profile := MetricsProfile{GeneratedAt: time.Now().UTC().Format(time.RFC3339Nano), Business: business, Model: modelRuntime, ModelFallbackRate: fallbackRate, Operations: telemetry.Snapshot(), TelegramNetwork: telegramNetworkSnapshot()}
	write(w, http.StatusOK, envelope(profile, common.GetBotSettings().Version))
}
