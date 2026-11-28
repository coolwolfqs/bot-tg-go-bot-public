package tgapi

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/safego"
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
	textWorkerLoop(id, ch, stop)
}

// textWorkerLoop 消费发送队列。单条任务的 panic 在 lane 内恢复后继续消费：
// 未恢复的 panic 会终止整个进程（systemd 重启期间 13 群失去审核）。
// 发送任务没有 in-flight 认领（从 channel 取出即完成生命周期），因此无需额外
// 释放队列状态；未送达的通知按既有语义丢弃（业务写入由持久化 outbox 承担）。
func textWorkerLoop(id int, ch <-chan textTask, stop <-chan struct{}) {
	for {
		var task textTask
		select {
		case <-stop:
			return
		case task = <-ch:
		}
		// R114 §2：发送任务没有重试语义（未送达即丢弃），panic 只做隔离记录：
		// 写 DLQ（不含消息正文）+ telemetry action_panic_isolated，lane 继续消费。
		safego.RunRecovered("sendQueueWorker", func(panicValue any) {
			summary := panicSummary(panicValue)
			appendQueueDeadLetter(deleteDeadLetterPath(), queueDeadLetter{
				Queue: "send", Key: fmt.Sprintf("%d", task.chatID), Type: string(task.reason),
				ChatID: task.chatID, Panic: summary,
			})
			observePanicIsolated("send", fmt.Sprintf("chat=%d reason=%s panic=%s", task.chatID, task.reason, summary))
			log.Printf("[发送队列] worker panic 已隔离（通知丢弃）chat=%d reason=%s panic=%s", task.chatID, task.reason, summary)
		}, func() { deliverTextTask(task) })
	}
}

func deliverTextTask(task textTask) {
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
		return
	}
	if task.trackMessage {
		chatID := sent.Chat.ID
		if chatID == 0 {
			chatID = task.chatID
		}
		TrackBotMessage(task.bot, chatID, sent.MessageID, task.delay, task.reason)
	}
}

// SendQueueMetricsSnapshot 返回统一发送队列的当前深度与容量（R118：测试 quiesce
// 屏障用；生产只读探针，不改变队列行为）。注意 len(ch) 不含 worker 正在发送的那一条，
// 因此调用方应配合"静默窗口"一起判断空闲。
func SendQueueMetricsSnapshot() (pending, capacity int) {
	textQueue.mu.Lock()
	defer textQueue.mu.Unlock()
	if textQueue.ch == nil {
		return 0, 0
	}
	return len(textQueue.ch), cap(textQueue.ch)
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
