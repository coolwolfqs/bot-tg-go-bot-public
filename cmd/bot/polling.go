package main

import (
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/controlapi"
	"tg-go-bot/internal/tgapi"
)

const pollingDisconnectAlertAfter = 2 * time.Minute

// pollUpdatesLoop 提供可停止、指数退避的 long polling，并在持续断连时告警。
func pollUpdatesLoop(bot *tgbotapi.BotAPI, config tgbotapi.UpdateConfig, stop <-chan struct{}) <-chan tgbotapi.Update {
	out := make(chan tgbotapi.Update, 128)
	controlapi.SetComponentHealth("polling", "starting", "long polling 正在建立")
	go func() {
		defer close(out)
		backoff := time.Second
		var failureSince time.Time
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
				controlapi.SetComponentHealth("polling", "degraded", tgapi.SanitizeError(err))
				if failureSince.IsZero() {
					failureSince = time.Now()
				}
				log.Printf("[轮询] 拉取更新失败，%s 后重试: %s", backoff, tgapi.SanitizeError(err))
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
