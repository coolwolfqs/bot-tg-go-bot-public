package telemetry

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// M3 (R183): Multi-channel active alert engine (generic Webhook for Feishu /
// WeCom / DingTalk / Slack / custom receivers) with non-blocking delivery and
// per-event cooldown so alert storms never block moderation.

type AlertChannelsConfig struct {
	Enabled        bool   `json:"enabled"`
	WebhookURL     string `json:"webhookUrl"`
	OnBurstShield  bool   `json:"onBurstShield"`
	OnAIDegraded   bool   `json:"onAiDegraded"`
	OnQueueBacklog bool   `json:"onQueueBacklog"`
	UpdatedAt      string `json:"updatedAt,omitempty"`
}

var (
	alertMu       sync.Mutex
	alertLastSent = map[string]time.Time{}
	alertCooldown = time.Minute
)

func AlertConfigPath() string {
	return filepath.Join(filepath.Dir(DefaultStorePath()), "alert-channels.json")
}

func LoadAlertConfig() AlertChannelsConfig {
	raw, err := os.ReadFile(AlertConfigPath())
	if err != nil {
		return AlertChannelsConfig{OnBurstShield: true, OnAIDegraded: true, OnQueueBacklog: true}
	}
	var cfg AlertChannelsConfig
	if json.Unmarshal(raw, &cfg) != nil {
		return AlertChannelsConfig{OnBurstShield: true, OnAIDegraded: true, OnQueueBacklog: true}
	}
	return cfg
}

func SaveAlertConfig(cfg AlertChannelsConfig) error {
	path := AlertConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	cfg.WebhookURL = strings.TrimSpace(cfg.WebhookURL)
	cfg.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func SendWebhookAlert(webhookURL, title, text string, extra map[string]any) error {
	webhookURL = strings.TrimSpace(webhookURL)
	if webhookURL == "" {
		return fmt.Errorf("webhookUrl 为空")
	}
	// Compatible with generic JSON + Feishu/DingTalk/Slack text fields.
	body := map[string]any{
		"msg_type": "text",
		"title":    title,
		"text":     text,
		"content":  map[string]any{"text": title + "\n" + text},
		"at":       time.Now().UTC().Format(time.RFC3339),
	}
	if len(extra) > 0 {
		body["meta"] = extra
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Post(webhookURL, "application/json", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook HTTP %d", resp.StatusCode)
	}
	return nil
}

func maybeDispatchAlert(e Event) {
	cfg := LoadAlertConfig()
	if !cfg.Enabled || strings.TrimSpace(cfg.WebhookURL) == "" {
		return
	}
	var kind, title, text string
	switch {
	case e.Type == "burst_shield" && e.Action == "activate" && cfg.OnBurstShield:
		kind = fmt.Sprintf("burst:%d", e.ChatID)
		title = "[tg-go-bot] 团伙爆发护盾激活"
		text = fmt.Sprintf("群组 %d 触发 5 分钟多账号限制爆发，已自动开启 10 分钟新号严格复核。", e.ChatID)
	case e.Type == "queue" && (e.Outcome == "rejected" || e.Outcome == "expired") && cfg.OnQueueBacklog:
		kind = "queue:" + e.Action
		title = "[tg-go-bot] 审核队列异常"
		text = fmt.Sprintf("队列 %s 出现 %s（%s）。", e.Action, e.Outcome, e.Detail)
	default:
		return
	}
	alertMu.Lock()
	if last, ok := alertLastSent[kind]; ok && time.Since(last) < alertCooldown {
		alertMu.Unlock()
		return
	}
	alertLastSent[kind] = time.Now()
	alertMu.Unlock()

	go func() {
		_ = SendWebhookAlert(cfg.WebhookURL, title, text, map[string]any{
			"type":   e.Type,
			"chatId": e.ChatID,
			"action": e.Action,
		})
	}()
}
