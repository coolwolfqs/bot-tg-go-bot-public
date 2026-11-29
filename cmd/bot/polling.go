package main

import (
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/controlapi"
	"tg-go-bot/internal/tgapi"
)

const (
	pollingDisconnectAlertAfter = 2 * time.Minute
	// R151：长轮询健康检查防抖——单次/两次瞬时超时仅标 warning（不判离线），
	// 连续失败 ≥3 次才判 degraded（离线），消除网络抖动引起的控制台误报闪烁。
	pollingDegradedThreshold = 3
)

func pollingHealthForFailure(consecutiveFailures int, err error) (status, detail string) {
	sanitized := tgapi.SanitizeError(err)
	if consecutiveFailures < pollingDegradedThreshold {
		return "warning", fmt.Sprintf("Telegram GetUpdates 瞬时失败 (%d/%d): %s", consecutiveFailures, pollingDegradedThreshold, sanitized)
	}
	return "degraded", fmt.Sprintf("Telegram GetUpdates 连续失败 %d 次: %s", consecutiveFailures, sanitized)
}

// pollUpdatesLoop 提供可停止、指数退避的 long polling，并在持续断连时告警。
func pollUpdatesLoop(bot *tgbotapi.BotAPI, config tgbotapi.UpdateConfig, stop <-chan struct{}) <-chan tgbotapi.Update {
	out := make(chan tgbotapi.Update, 128)
	controlapi.SetComponentHealth("polling", "starting", "long polling 正在建立")
	go func() {
		defer close(out)
		backoff := time.Second
		var failureSince time.Time
		consecutiveFailures := 0
		alerted := false
		for {
			select {
			case <-stop:
				controlapi.SetComponentHealth("polling", "stopped", "收到退出信号")
				return
			default:
			}

			updates, err := bot.GetUpdates(config)
			if err != nil {
				consecutiveFailures++
				status, detail := pollingHealthForFailure(consecutiveFailures, err)
				controlapi.SetComponentHealth("polling", status, detail)
				if failureSince.IsZero() {
					failureSince = time.Now()
				}
				log.Printf("[轮询] 拉取更新失败(%d次)，%s 后重试: %s", consecutiveFailures, backoff, tgapi.SanitizeError(err))
				if !alerted && time.Since(failureSince) >= pollingDisconnectAlertAfter {
					sendPollingAlert(bot, "⚠️ Telegram 轮询已连续中断超过 2 分钟，请检查网络。")
					alerted = true
				}
				t := time.NewTimer(backoff)
				select {
				case <-stop:
					t.Stop()
					return
				case <-t.C:
				}
				if backoff < 30*time.Second {
					backoff *= 2
					if backoff > 30*time.Second {
						backoff = 30 * time.Second
					}
				}
				continue
			}

			if alerted {
				sendPollingAlert(bot, "✅ Telegram 轮询连接已恢复。")
			}
			consecutiveFailures = 0
			controlapi.SetComponentHealth("polling", "ready", "Telegram GetUpdates 正常")
			failureSince = time.Time{}
			alerted = false
			backoff = time.Second
			for _, update := range updates {
				if update.UpdateID >= config.Offset {
					config.Offset = update.UpdateID + 1
				}
				select {
				case <-stop:
					return
				case out <- update:
				}
			}
		}
	}()
	return out
}

func loadAlertChatID() int64 {
	raw := strings.TrimSpace(os.Getenv("ALERT_CHAT_ID"))
	if raw == "" {
		return 0
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		log.Printf("[告警] ALERT_CHAT_ID 无效: %q", raw)
		return 0
	}
	return id
}

func sendPollingAlert(bot *tgbotapi.BotAPI, text string) {
	if chatID := loadAlertChatID(); chatID != 0 {
		tgapi.SafeSend(bot, tgbotapi.NewMessage(chatID, text))
	}
}
