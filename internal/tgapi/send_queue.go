package tgapi

import (
	"context"
	"log"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/telemetry"
)

type textTask struct {
	bot             *tgbotapi.BotAPI
	chatID          int64
	text, parseMode string
	delay           time.Duration
	reason          DeleteReason
	replyTo         int
	trackMessage    bool
}

var textQueue struct {
	once     sync.Once
	stopOnce sync.Once
	mu       sync.Mutex
	ch       chan textTask
	stop     chan struct{}
	wg       sync.WaitGroup
	started  bool
	stopped  bool
}

func StartSendQueue() {
	textQueue.once.Do(func() {
		textQueue.mu.Lock()
		textQueue.ch = make(chan textTask, 256)
		textQueue.stop = make(chan struct{})
		textQueue.started = true
		textQueue.mu.Unlock()
		for i := 0; i < 2; i++ {
			workerID := i
			textQueue.wg.Add(1)
			go func() {
				defer textQueue.wg.Done()
				textWorker(workerID)
			}()
		}
		log.Printf("[发送队列] 已启动: 2 worker / 256")
	})
}

// EnqueueText is the bounded notification path used by moderation. It keeps
// Bot API send latency out of the decision worker; the sent message still
// enters the durable delete outbox after Telegram acknowledges it.
func EnqueueText(bot *tgbotapi.BotAPI, chatID int64, text, parseMode string, delay time.Duration, reason DeleteReason) bool {
	return enqueueText(bot, chatID, text, parseMode, delay, reason, 0, true)
}

// EnqueueTextReply is the common outbound port for conversational replies.
// Agent and other modules do not call BotAPI.Send directly; this keeps retry,
// bounded concurrency and telemetry in the tgapi owner.
func EnqueueTextReply(bot *tgbotapi.BotAPI, chatID int64, text string, replyTo int) bool {
	return enqueueText(bot, chatID, text, "", 0, DeleteReasonAgent, replyTo, false)
}

func enqueueText(bot *tgbotapi.BotAPI, chatID int64, text, parseMode string, delay time.Duration, reason DeleteReason, replyTo int, trackMessage bool) bool {
	if bot == nil || chatID == 0 || text == "" {
		return false
	}
	StartSendQueue()
	task := textTask{bot: bot, chatID: chatID, text: text, parseMode: parseMode, delay: delay, reason: reason, replyTo: replyTo, trackMessage: trackMessage}
	textQueue.mu.Lock()
	ch, stop, stopped := textQueue.ch, textQueue.stop, textQueue.stopped
	textQueue.mu.Unlock()
	if stopped || ch == nil || stop == nil {
		return false
	}
	select {
	case <-stop:
		return false
	case ch <- task:
		return true
	default:
		log.Printf("[发送队列] 已满，丢弃低优先级通知 chat=%d reason=%s", chatID, reason)
		telemetry.ObserveAction("send_message", "failure", "queue_full")
		return false
	}
}

func textWorker(id int) {
	textQueue.mu.Lock()
	ch, stop := textQueue.ch, textQueue.stop
	textQueue.mu.Unlock()
	for {
		var task textTask
		select {
		case <-stop:
			return
		case task = <-ch:
		}
		var err error
		var sent tgbotapi.Message
		for attempt := 1; attempt <= 3; attempt++ {
			msg := tgbotapi.NewMessage(task.chatID, task.text)
			msg.ParseMode = task.parseMode
			if task.replyTo > 0 {
				msg.ReplyToMessageID = task.replyTo
			}
			sent, err = task.bot.Send(msg)
			if err == nil {
				telemetry.ObserveAction("send_message", "success", "")
				break
			}
			if attempt < 3 {
				time.Sleep(time.Duration(attempt) * 250 * time.Millisecond)
			}
		}
		if err != nil {
			telemetry.ObserveAction("send_message", "failure", telemetry.CategorizeError(err, 0))
			log.Printf("[发送队列] 通知失败 chat=%d reason=%s", task.chatID, task.reason)
			continue
		}
		if task.trackMessage {
			chatID := sent.Chat.ID
			if chatID == 0 {
				chatID = task.chatID
			}
			TrackBotMessage(task.bot, chatID, sent.MessageID, task.delay, task.reason)
		}
	}
}

// StopSendQueue stops the bounded outbound workers. A queued conversational
// reply is intentionally left in memory only; business writes are carried by
// the durable ChangeSet/outboxes and can be retried by the caller.
func StopSendQueue(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	textQueue.mu.Lock()
	started, stop := textQueue.started, textQueue.stop
	if started {
		textQueue.stopped = true
	}
	textQueue.mu.Unlock()
	if !started || stop == nil {
		return nil
	}
	textQueue.stopOnce.Do(func() { close(stop) })
	done := make(chan struct{})
	go func() {
		textQueue.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
