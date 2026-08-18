package tgapi

// Delete queue: Telegram 删除不是一次性 best-effort 操作。
// 网络抖动、代理 EOF、重启和群内突发都会让同步删除失败；任务必须持久化，
// 由独立有界 worker 重试，不能阻塞消息审核线程，也不能失败后直接丢弃。

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const (
	// Telegram 代理在突发新连接时会出现 connection canceled；4 个有界 worker
	// 足够覆盖正常群流量，也能避免删除风暴把同一代理压到超时。
	deleteWorkerCount          = 4
	deleteMaxAge               = 72 * time.Hour
	deleteMaxBackoff           = 10 * time.Minute
	deleteModerationMaxBackoff = 30 * time.Second
	deleteRequestTimeout       = 8 * time.Second
)

type DeleteReason string

const (
	DeleteReasonModeration DeleteReason = "moderation"
	DeleteReasonBotMessage DeleteReason = "bot_message"
	DeleteReasonVote       DeleteReason = "vote"
	DeleteReasonSystem     DeleteReason = "system"
	DeleteReasonAgent      DeleteReason = "agent"
)

// DeleteFailureHook lets the owning module surface a Telegram-side failure
// without making the queue depend on a business package. The hook is used for
// diagnostics only; deletion, retry and persistence remain owned here.
type DeleteFailureHook func(chatID int64, reason DeleteReason, err error)

type deleteTask struct {
	ChatID    int64        `json:"chat_id"`
	MessageID int          `json:"message_id"`
	Reason    DeleteReason `json:"reason"`
	CreatedAt int64        `json:"created_at"`
	NextAt    int64        `json:"next_at"`
	Attempts  int          `json:"attempts"`
}

type deleteEvent struct {
	Op   string      `json:"op"`
	Key  string      `json:"key,omitempty"`
	Task *deleteTask `json:"task,omitempty"`
}

var (
	deleteMu       sync.Mutex
	deleteTasks    = map[string]*deleteTask{}
	deleteInflight = map[string]bool{}
	deleteBot      *tgbotapi.BotAPI
	deletePath     string
	deleteLoaded   bool
	deleteWake     = make(chan struct{}, 1)
	deleteStart    sync.Once
	deleteStopOnce sync.Once
	deleteStop     chan struct{}
	deleteWorkers  sync.WaitGroup
	deleteStarted  bool
	deleteStopped  bool
	deletePersist  sync.Mutex
	deleteClient   = &http.Client{Timeout: deleteRequestTimeout, Transport: InstrumentTransport(&http.Transport{DisableKeepAlives: true, MaxConnsPerHost: deleteWorkerCount, ForceAttemptHTTP2: false, TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{}})}

	deletePending   atomic.Int64
	deleteSuccess   atomic.Int64
	deleteFailures  atomic.Int64
	deleteLastError atomic.Int64

	deleteFailureHookMu sync.RWMutex
	deleteFailureHook   DeleteFailureHook
)

// SetDeleteFailureHook installs the optional observer for failed deletion
// attempts. Hooks must be cheap and must not assume they run on a request
// goroutine; the queue invokes them from a worker.
func SetDeleteFailureHook(hook DeleteFailureHook) {
	deleteFailureHookMu.Lock()
	deleteFailureHook = hook
	deleteFailureHookMu.Unlock()
}

func notifyDeleteFailure(chatID int64, reason DeleteReason, err error) {
	deleteFailureHookMu.RLock()
	hook := deleteFailureHook
	deleteFailureHookMu.RUnlock()
	if hook == nil {
		return
	}
	defer func() {
		if recover() != nil {
			log.Printf("[删除队列] 失败观察器 panic 已恢复")
		}
	}()
	hook(chatID, reason, err)
}

func deleteKey(chatID int64, messageID int) string {
	return fmt.Sprintf("%d:%d", chatID, messageID)
}

func deleteOutboxPath() string {
	if p := strings.TrimSpace(os.Getenv("DELETE_OUTBOX_PATH")); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("CONFIG_PATH")); p != "" {
		return filepath.Join(filepath.Dir(p), "delete_outbox.jsonl")
	}
	return "/var/lib/tg-go-bot/delete_outbox.jsonl"
}

func ensureDeleteStoreLocked() {
	requestedPath := deleteOutboxPath()
	if deleteLoaded && deletePath == requestedPath {
		return
	}
	// Tests and controlled restarts can point CONFIG_PATH/DELETE_OUTBOX_PATH at a
	// new state directory. Rebind the append target, but keep in-memory tasks:
	// an old worker may be retrying while the process-level test/runtime context
	// changes, and resetting the map here would lose that deletion.
	deletePath = requestedPath
	deleteLoaded = true
	if err := os.MkdirAll(filepath.Dir(deletePath), 0o755); err != nil {
		log.Printf("[删除队列] 创建目录失败: %v", err)
		return
	}
	f, err := os.Open(deletePath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("[删除队列] 加载失败: %v", err)
		}
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var event deleteEvent
		if json.Unmarshal(sc.Bytes(), &event) != nil {
			continue
		}
		switch event.Op {
		case "upsert":
			if event.Task == nil || event.Task.MessageID <= 0 || event.Task.CreatedAt <= 0 {
				continue
			}
			deleteTasks[deleteKey(event.Task.ChatID, event.Task.MessageID)] = event.Task
		case "done", "drop":
			delete(deleteTasks, event.Key)
		}
	}
	if err := sc.Err(); err != nil {
		log.Printf("[删除队列] 读取失败: %v", err)
	}
	deletePending.Store(int64(len(deleteTasks)))
}

func appendDeleteEventLocked(event deleteEvent) {
	if deletePath == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(deletePath), 0o755); err != nil {
		log.Printf("[删除队列] 创建目录失败: %v", err)
		return
	}
	raw, err := json.Marshal(event)
	if err != nil {
		return
	}
	deletePersist.Lock()
	defer deletePersist.Unlock()
	f, err := os.OpenFile(deletePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("[删除队列] 写入失败: %v", err)
		return
	}
	_ = f.Chmod(0o600)
	_, _ = f.Write(append(raw, '\n'))
	_ = f.Close()
}

func signalDeleteQueue() {
	select {
	case deleteWake <- struct{}{}:
	default:
	}
}

func enqueueDeleteAt(bot *tgbotapi.BotAPI, chatID int64, messageID int, reason DeleteReason, due time.Time) {
	if messageID <= 0 || chatID == 0 {
		return
	}
	deleteMu.Lock()
	if deleteStopped {
		deleteMu.Unlock()
		return
	}
	ensureDeleteStoreLocked()
	if bot != nil {
		deleteBot = bot
	}
	key := deleteKey(chatID, messageID)
	now := time.Now()
	if task := deleteTasks[key]; task != nil {
		if due.Unix() < task.NextAt || task.NextAt <= 0 {
			task.NextAt = due.Unix()
		}
		if task.Reason == "" {
			task.Reason = reason
		}
		appendDeleteEventLocked(deleteEvent{Op: "upsert", Task: task})
		deleteMu.Unlock()
		signalDeleteQueue()
		return
	}
	task := &deleteTask{ChatID: chatID, MessageID: messageID, Reason: reason, CreatedAt: now.Unix(), NextAt: due.Unix()}
	deleteTasks[key] = task
	deletePending.Store(int64(len(deleteTasks)))
	appendDeleteEventLocked(deleteEvent{Op: "upsert", Task: task})
	deleteMu.Unlock()
	signalDeleteQueue()
}

// EnqueueDelete schedules immediate deletion without blocking the update handler.
func EnqueueDelete(bot *tgbotapi.BotAPI, chatID int64, messageID int, reason DeleteReason) {
	StartDeleteQueue(bot)
	enqueueDeleteAt(bot, chatID, messageID, reason, time.Now())
}

// TrackBotMessage registers a bot message for delayed deletion. It is idempotent
// and survives process restart through the outbox.
func TrackBotMessage(bot *tgbotapi.BotAPI, chatID int64, messageID int, delay time.Duration, reason DeleteReason) {
	if delay < 0 {
		delay = 0
	}
	StartDeleteQueue(bot)
	enqueueDeleteAt(bot, chatID, messageID, reason, time.Now().Add(delay))
}

// StartDeleteQueue loads pending tasks and starts bounded deletion workers.
func StartDeleteQueue(bot *tgbotapi.BotAPI) {
	deleteStart.Do(func() {
		deleteMu.Lock()
		ensureDeleteStoreLocked()
		deleteBot = bot
		deleteStop = make(chan struct{})
		deleteStarted = true
		deleteMu.Unlock()
		for i := 0; i < deleteWorkerCount; i++ {
			workerID := i
			deleteWorkers.Add(1)
			go func() {
				defer deleteWorkers.Done()
				deleteWorker(workerID)
			}()
		}
		deleteWorkers.Add(1)
		go func() {
			defer deleteWorkers.Done()
			deleteCompactor()
		}()
		log.Printf("[删除队列] 已启动: %d worker, 待处理 %d", deleteWorkerCount, deletePending.Load())
		signalDeleteQueue()
	})
}

func claimDeleteTask() (*deleteTask, time.Duration) {
	deleteMu.Lock()
	defer deleteMu.Unlock()
	now := time.Now().Unix()
	var selected *deleteTask
	var selectedKey string
	var wait time.Duration = 30 * time.Second
	for key, task := range deleteTasks {
		if deleteInflight[key] {
			continue
		}
		if task.NextAt <= now {
			// 审核删除优先于机器人提示/投票卡片清理，避免网络抖动时
			// 大量 bot_message 任务把真正的垃圾消息挤到退避队列后面。
			if selected == nil || deleteTaskBefore(task, selected) {
				selected = task
				selectedKey = key
			}
			continue
		}
		if d := time.Duration(task.NextAt-now) * time.Second; d < wait {
			wait = d
		}
	}
	if selected == nil {
		return nil, wait
	}
	deleteInflight[selectedKey] = true
	copy := *selected
	return &copy, 0
}

func deleteReasonPriority(reason DeleteReason) int {
	switch reason {
	case DeleteReasonModeration:
		return 0
	case DeleteReasonSystem:
		return 1
	case DeleteReasonVote:
		return 2
	case DeleteReasonBotMessage:
		return 3
	default:
		return 4
	}
}

// deleteTaskBefore 给到期任务一个稳定的选择顺序：先处理审核删除，再处理更早创建的任务。
func deleteTaskBefore(a, b *deleteTask) bool {
	pa, pb := deleteReasonPriority(a.Reason), deleteReasonPriority(b.Reason)
	if pa != pb {
		return pa < pb
	}
	if a.CreatedAt != b.CreatedAt {
		return a.CreatedAt < b.CreatedAt
	}
	return deleteKey(a.ChatID, a.MessageID) < deleteKey(b.ChatID, b.MessageID)
}

func deleteWorker(id int) {
	for {
		deleteMu.Lock()
		stop := deleteStop
		deleteMu.Unlock()
		select {
		case <-stop:
			return
		default:
		}
		task, wait := claimDeleteTask()
		if task == nil {
			timer := time.NewTimer(wait)
			select {
			case <-stop:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				return
			case <-deleteWake:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
			case <-timer.C:
			}
			continue
		}

		deleteMu.Lock()
		bot := deleteBot
		deleteMu.Unlock()
		err := deleteTelegramMessage(bot, task)
		if err != nil {
			notifyDeleteFailure(task.ChatID, task.Reason, err)
		}
		key := deleteKey(task.ChatID, task.MessageID)
		deleteMu.Lock()
		// In-flight is a transient claim, not a historical index. Removing the
		// key after every attempt keeps memory bounded when the bot processes a
		// large number of deletions over its lifetime.
		delete(deleteInflight, key)
		current := deleteTasks[key]
		if current == nil {
			deleteMu.Unlock()
			continue
		}
		if err == nil {
			delete(deleteTasks, key)
			deletePending.Store(int64(len(deleteTasks)))
			appendDeleteEventLocked(deleteEvent{Op: "done", Key: key})
			deleteMu.Unlock()
			deleteSuccess.Add(1)
			removeLegacyMessage(task.ChatID, task.MessageID)
			continue
		}

		deleteFailures.Add(1)
		deleteLastError.Store(time.Now().Unix())
		if !isTransientDeleteError(err) {
			// 系统出入群通知经常因为机器人权限暂时缺失而被 Telegram
			// 返回 permanent-looking 的 "message can't be deleted"。如果
			// 这里直接 drop，管理员补授删除权限后这条任务永远不会恢复，
			// 也让控制台看起来像“已处理”。保留 72h、低频重试，权限
			// 修复后可以自动收敛；超过保留期再丢弃，避免队列无界增长。
			if shouldRetrySystemDeleteFailure(task, time.Now()) {
				current.Attempts++
				current.NextAt = nextRetryUnix(time.Now(), deleteMaxBackoff)
				appendDeleteEventLocked(deleteEvent{Op: "upsert", Task: current})
				attempts := current.Attempts
				deleteMu.Unlock()
				if attempts == 1 || attempts%10 == 0 {
					log.Printf("[删除队列] 系统消息删除被 Telegram 拒绝，保留重试 chat=%d msg=%d attempt=%d error=%s", task.ChatID, task.MessageID, attempts, sanitizeDeleteError(err))
				}
				signalDeleteQueue()
				continue
			}
			// Telegram 的权限不足、消息不可删除等错误重试 72h 没有收益，
			// 反而会持续挤占真正垃圾消息的队列。网络/429/5xx 仍走持久化重试。
			delete(deleteTasks, key)
			deletePending.Store(int64(len(deleteTasks)))
			appendDeleteEventLocked(deleteEvent{Op: "drop", Key: key})
			deleteMu.Unlock()
			log.Printf("[删除队列] 不可重试，移除 chat=%d msg=%d reason=%s error=%s", task.ChatID, task.MessageID, task.Reason, sanitizeDeleteError(err))
			continue
		}
		current.Attempts++
		age := time.Since(time.Unix(current.CreatedAt, 0))
		if age > deleteMaxAge {
			delete(deleteTasks, key)
			deletePending.Store(int64(len(deleteTasks)))
			appendDeleteEventLocked(deleteEvent{Op: "drop", Key: key})
			deleteMu.Unlock()
			log.Printf("[删除队列] 超过保留期，放弃 chat=%d msg=%d reason=%s", task.ChatID, task.MessageID, task.Reason)
			continue
		}
		backoff := 500 * time.Millisecond
		for i := 1; i < current.Attempts; i++ {
			backoff *= 2
			maxBackoff := deleteMaxBackoff
			if current.Reason == DeleteReasonModeration {
				maxBackoff = deleteModerationMaxBackoff
			}
			if backoff >= maxBackoff {
				backoff = maxBackoff
				break
			}
		}
		current.NextAt = nextRetryUnix(time.Now(), backoff)
		appendDeleteEventLocked(deleteEvent{Op: "upsert", Task: current})
		deleteMu.Unlock()
		if current.Attempts == 1 || current.Attempts%10 == 0 {
			log.Printf("[删除队列] 删除失败，稍后重试 chat=%d msg=%d reason=%s attempt=%d", task.ChatID, task.MessageID, task.Reason, current.Attempts)
		}
		signalDeleteQueue()
	}
}

func shouldRetrySystemDeleteFailure(task *deleteTask, now time.Time) bool {
	if task == nil || task.Reason != DeleteReasonSystem || task.CreatedAt <= 0 {
		return false
	}
	return now.Sub(time.Unix(task.CreatedAt, 0)) <= deleteMaxAge
}

func deleteTelegramMessage(bot *tgbotapi.BotAPI, task *deleteTask) error {
	if bot == nil {
		return errors.New("bot unavailable")
	}
	payload := map[string]interface{}{"chat_id": task.ChatID, "message_id": task.MessageID}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, tgAPIPathForBot(bot, "deleteMessage"), bytes.NewReader(body))
	if err != nil {
		return errors.New("build delete request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := deleteClient.Do(req)
	if err != nil {
		// Do not return the URL-bearing error: BotAPI tokens must never enter logs.
		return fmt.Errorf("telegram delete request failed: %s", SanitizeError(err))
	}
	defer resp.Body.Close()
	var result struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return errors.New("invalid telegram delete response")
	}
	if result.OK || strings.Contains(strings.ToLower(result.Description), "message to delete not found") {
		return nil
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError ||
		strings.Contains(strings.ToLower(result.Description), "retry after") {
		return fmt.Errorf("telegram delete transient response: %s", strings.TrimSpace(result.Description))
	}
	return fmt.Errorf("telegram delete rejected: %s", strings.TrimSpace(result.Description))
}

func isTransientDeleteError(err error) bool {
	s := strings.ToLower(sanitizeDeleteError(err))
	return strings.Contains(s, "telegram delete request failed") ||
		strings.Contains(s, "telegram delete transient response") ||
		strings.Contains(s, "timeout") || strings.Contains(s, "deadline") ||
		strings.Contains(s, "context canceled") ||
		strings.Contains(s, "eof") || strings.Contains(s, "circuit open") ||
		strings.Contains(s, "request canceled") || strings.Contains(s, "invalid telegram delete response") ||
		strings.Contains(s, "too many requests") || strings.Contains(s, "internal server") ||
		strings.Contains(s, "bad gateway") || strings.Contains(s, "service unavailable")
}

func sanitizeDeleteError(err error) string {
	if err == nil {
		return ""
	}
	return strings.NewReplacer("\n", " ", "\r", " ").Replace(SanitizeError(err))
}

func deleteCompactor() {
	deleteMu.Lock()
	stop := deleteStop
	deleteMu.Unlock()
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			compactDeleteOutbox()
		}
	}
}

// StopDeleteQueue stops the durable deletion workers and waits for in-flight
// requests. Pending outbox records remain on disk for the next process start.
func StopDeleteQueue(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	deleteMu.Lock()
	started, stop := deleteStarted, deleteStop
	if started {
		deleteStopped = true
	}
	deleteMu.Unlock()
	if !started || stop == nil {
		return nil
	}
	deleteStopOnce.Do(func() {
		close(stop)
		signalDeleteQueue()
	})
	done := make(chan struct{})
	go func() {
		deleteWorkers.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func compactDeleteOutbox() {
	deleteMu.Lock()
	ensureDeleteStoreLocked()
	path := deletePath
	tasks := make([]*deleteTask, 0, len(deleteTasks))
	for _, task := range deleteTasks {
		copy := *task
		tasks = append(tasks, &copy)
	}
	if path == "" {
		deleteMu.Unlock()
		return
	}
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].CreatedAt < tasks[j].CreatedAt })
	tmp := path + ".tmp"
	deletePersist.Lock()
	defer deletePersist.Unlock()
	f, err := os.Create(tmp)
	if err != nil {
		deleteMu.Unlock()
		return
	}
	enc := json.NewEncoder(f)
	for _, task := range tasks {
		_ = enc.Encode(deleteEvent{Op: "upsert", Task: task})
	}
	_ = f.Close()
	_ = os.Rename(tmp, path)
	deleteMu.Unlock()
}

// DeleteQueueMetrics is a cheap snapshot for the Control API and 8099.
type DeleteQueueMetrics struct {
	Pending       int   `json:"pending"`
	InFlight      int   `json:"inFlight"`
	Success       int64 `json:"success"`
	Failures      int64 `json:"failures"`
	LastErrorUnix int64 `json:"lastErrorUnix"`
}

func DeleteQueueMetricsSnapshot() DeleteQueueMetrics {
	deleteMu.Lock()
	pending, inflight := len(deleteTasks), 0
	for _, active := range deleteInflight {
		if active {
			inflight++
		}
	}
	deleteMu.Unlock()
	return DeleteQueueMetrics{Pending: pending, InFlight: inflight, Success: deleteSuccess.Load(), Failures: deleteFailures.Load(), LastErrorUnix: deleteLastError.Load()}
}

// SweepDeleteQueue wakes workers and migrates legacy bot-message records.
func SweepDeleteQueue(bot *tgbotapi.BotAPI) {
	deleteMu.Lock()
	ensureDeleteStoreLocked()
	if deleteBot == nil && bot != nil {
		deleteBot = bot
	}
	deleteMu.Unlock()
	for _, record := range legacyMessagesSnapshot() {
		due := time.Unix(record.Ts, 0).Add(20 * time.Second)
		if record.DueAt > 0 {
			due = time.Unix(record.DueAt, 0)
		}
		enqueueDeleteAt(bot, record.Chat, record.Msg, DeleteReasonBotMessage, due)
	}
	signalDeleteQueue()
}

// resetDeleteQueueForTest keeps tests deterministic without exposing mutable state.
func resetDeleteQueueForTest(path string) {
	deleteMu.Lock()
	deleteTasks = map[string]*deleteTask{}
	deleteInflight = map[string]bool{}
	deletePath = path
	deleteLoaded = true
	deleteBot = nil
	deletePending.Store(0)
	deleteSuccess.Store(0)
	deleteFailures.Store(0)
	deleteLastError.Store(0)
	deleteMu.Unlock()
}
