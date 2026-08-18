package tgapi

// Durable Telegram side-effect queue. Moderation decisions must not wait for
// restrict/ban/unban network calls; this queue persists those actions and gives
// them bounded, observable retries without creating unbounded goroutines.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/telemetry"
)

const (
	actionWorkerCount = 4
	actionMaxAge      = 72 * time.Hour
	actionMaxBackoff  = 2 * time.Minute
)

type ActionType string

const (
	ActionRestrict      ActionType = "restrict"
	ActionRestrictUntil ActionType = "restrict_until"
	ActionUnrestrict    ActionType = "unrestrict"
	ActionBan           ActionType = "ban"
	ActionUnban         ActionType = "unban"
)

type actionTask struct {
	ChatID    int64      `json:"chat_id"`
	UserID    int64      `json:"user_id"`
	Until     int64      `json:"until,omitempty"`
	Type      ActionType `json:"type"`
	Source    string     `json:"source,omitempty"`
	CreatedAt int64      `json:"created_at"`
	NextAt    int64      `json:"next_at"`
	Attempts  int        `json:"attempts"`
}
type actionEvent struct {
	Op   string      `json:"op"`
	Key  string      `json:"key,omitempty"`
	Task *actionTask `json:"task,omitempty"`
}

var (
	actionMu           sync.Mutex
	actionPersist      sync.Mutex
	actionTasks        = map[string]*actionTask{}
	actionInflight     = map[string]bool{}
	actionBot          *tgbotapi.BotAPI
	actionPath         string
	actionLoaded       bool
	actionWake         = make(chan struct{}, 1)
	actionStart        sync.Once
	actionCompactStart sync.Once
	actionStopOnce     sync.Once
	actionStop         chan struct{}
	actionWorkers      sync.WaitGroup
	actionStarted      bool
	actionStopped      bool
	actionPending      atomic.Int64
	actionInFlight     atomic.Int64
	actionSuccess      atomic.Int64
	actionFailures     atomic.Int64
	actionLastError    atomic.Int64
)

func actionOutboxPath() string {
	if p := strings.TrimSpace(os.Getenv("ACTION_OUTBOX_PATH")); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("CONFIG_PATH")); p != "" {
		return filepath.Join(filepath.Dir(p), "action_outbox.jsonl")
	}
	return "/var/lib/tg-go-bot/action_outbox.jsonl"
}
func actionKey(t ActionType, chatID, userID int64) string {
	return fmt.Sprintf("%s:%d:%d", t, chatID, userID)
}

func ensureActionStoreLocked() {
	p := actionOutboxPath()
	if actionLoaded && actionPath == p {
		return
	}
	actionLoaded, actionPath = true, p
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		log.Printf("[动作队列] 创建目录失败: %v", err)
		return
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		log.Printf("[动作队列] 加载失败: %v", err)
		return
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		var e actionEvent
		if json.Unmarshal(s.Bytes(), &e) != nil || e.Task == nil || e.Task.ChatID == 0 || e.Task.UserID == 0 {
			continue
		}
		switch e.Op {
		case "upsert":
			actionTasks[actionKey(e.Task.Type, e.Task.ChatID, e.Task.UserID)] = e.Task
		case "done", "drop":
			delete(actionTasks, e.Key)
		}
	}
	actionPending.Store(int64(len(actionTasks)))
}

func appendActionEventLocked(e actionEvent) {
	if actionPath == "" {
		return
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return
	}
	actionPersist.Lock()
	defer actionPersist.Unlock()
	f, err := os.OpenFile(actionPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("[动作队列] 写入失败: %v", err)
		return
	}
	_, _ = f.Write(append(raw, '\n'))
	_ = f.Close()
}
func signalActionQueue() {
	select {
	case actionWake <- struct{}{}:
	default:
	}
}

func enqueueAction(bot *tgbotapi.BotAPI, task *actionTask) {
	if task == nil || task.ChatID == 0 || task.UserID == 0 {
		return
	}
	actionMu.Lock()
	if actionStopped {
		actionMu.Unlock()
		return
	}
	ensureActionStoreLocked()
	if bot != nil {
		actionBot = bot
	}
	key := actionKey(task.Type, task.ChatID, task.UserID)
	if old := actionTasks[key]; old != nil {
		if task.Until > old.Until {
			old.Until = task.Until
		}
		if task.NextAt < old.NextAt || old.NextAt <= 0 {
			old.NextAt = task.NextAt
		}
		if old.Source == "" {
			old.Source = task.Source
		}
		appendActionEventLocked(actionEvent{Op: "upsert", Task: old})
		actionMu.Unlock()
		signalActionQueue()
		return
	}
	actionTasks[key] = task
	actionPending.Store(int64(len(actionTasks)))
	appendActionEventLocked(actionEvent{Op: "upsert", Task: task})
	actionMu.Unlock()
	signalActionQueue()
}

func newAction(bot *tgbotapi.BotAPI, typ ActionType, chatID, userID int64, until int64, source string) {
	now := time.Now().Unix()
	StartActionQueue(bot)
	enqueueAction(bot, &actionTask{ChatID: chatID, UserID: userID, Until: until, Type: typ, Source: source, CreatedAt: now, NextAt: now})
}
func EnqueueRestrict(bot *tgbotapi.BotAPI, chatID, userID int64, source string) {
	newAction(bot, ActionRestrict, chatID, userID, 0, source)
}
func EnqueueRestrictUntil(bot *tgbotapi.BotAPI, chatID, userID int64, until int64, source string) {
	newAction(bot, ActionRestrictUntil, chatID, userID, until, source)
}
func EnqueueUnrestrict(bot *tgbotapi.BotAPI, chatID, userID int64, source string) {
	newAction(bot, ActionUnrestrict, chatID, userID, 0, source)
}
func EnqueueBan(bot *tgbotapi.BotAPI, chatID, userID int64, source string) {
	newAction(bot, ActionBan, chatID, userID, 0, source)
}
func EnqueueUnban(bot *tgbotapi.BotAPI, chatID, userID int64, source string) {
	newAction(bot, ActionUnban, chatID, userID, 0, source)
}

func StartActionQueue(bot *tgbotapi.BotAPI) {
	actionStart.Do(func() {
		actionMu.Lock()
		ensureActionStoreLocked()
		actionBot = bot
		actionStop = make(chan struct{})
		actionStarted = true
		actionMu.Unlock()
		for i := 0; i < actionWorkerCount; i++ {
			workerID := i
			actionWorkers.Add(1)
			go func() {
				defer actionWorkers.Done()
				actionWorker(workerID)
			}()
		}
		actionCompactStart.Do(func() {
			actionWorkers.Add(1)
			go func() {
				defer actionWorkers.Done()
				t := time.NewTicker(5 * time.Minute)
				defer t.Stop()
				for {
					select {
					case <-actionStop:
						return
					case <-t.C:
						compactActionOutbox()
					}
				}
			}()
		})
		log.Printf("[动作队列] 已启动: %d worker, 待处理 %d", actionWorkerCount, actionPending.Load())
		signalActionQueue()
	})
	if bot != nil {
		actionMu.Lock()
		actionBot = bot
		actionMu.Unlock()
	}
}

func claimAction() (*actionTask, time.Duration, string) {
	actionMu.Lock()
	defer actionMu.Unlock()
	now := time.Now().Unix()
	wait := 30 * time.Second
	var selected *actionTask
	key := ""
	for k, t := range actionTasks {
		if actionInflight[k] {
			continue
		}
		if t.NextAt <= now {
			if selected == nil || actionBefore(t, selected) {
				selected = t
				key = k
			}
			continue
		}
		if d := time.Duration(t.NextAt-now) * time.Second; d < wait {
			wait = d
		}
	}
	if selected == nil {
		return nil, wait, ""
	}
	actionInflight[key] = true
	actionInFlight.Store(int64(len(actionInflight)))
	copy := *selected
	return &copy, 0, key
}
func actionBefore(a, b *actionTask) bool {
	if actionPriority(a.Type) != actionPriority(b.Type) {
		return actionPriority(a.Type) < actionPriority(b.Type)
	}
	return a.CreatedAt < b.CreatedAt
}
func actionPriority(t ActionType) int {
	switch t {
	case ActionRestrict, ActionRestrictUntil:
		return 0
	case ActionBan:
		return 1
	case ActionUnrestrict, ActionUnban:
		return 2
	default:
		return 3
	}
}

func actionWorker(id int) {
	for {
		actionMu.Lock()
		stop := actionStop
		actionMu.Unlock()
		select {
		case <-stop:
			return
		default:
		}
		task, wait, key := claimAction()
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
			case <-actionWake:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
						{
						}
					}
				}
			case <-timer.C:
			}
			continue
		}
		actionMu.Lock()
		bot := actionBot
		actionMu.Unlock()
		started := time.Now()
		err := executeAction(bot, task)
		actionMu.Lock()
		delete(actionInflight, key)
		actionInFlight.Store(int64(len(actionInflight)))
		current := actionTasks[key]
		if current == nil {
			actionMu.Unlock()
			continue
		}
		if err == nil {
			delete(actionTasks, key)
			actionPending.Store(int64(len(actionTasks)))
			appendActionEventLocked(actionEvent{Op: "done", Key: key})
			actionMu.Unlock()
			actionSuccess.Add(1)
			telemetry.ObserveAction(string(task.Type), "success", "")
			telemetry.RecordEvent(telemetry.Event{Type: "action", ChatID: task.ChatID, UserID: task.UserID, Action: string(task.Type), Outcome: "success", Duration: time.Since(started).Milliseconds(), Detail: task.Source})
			continue
		}
		actionFailures.Add(1)
		actionLastError.Store(time.Now().Unix())
		category := telemetry.CategorizeError(err, 0)
		telemetry.ObserveAction(string(task.Type), "failure", category)
		telemetry.RecordEvent(telemetry.Event{Type: "action", ChatID: task.ChatID, UserID: task.UserID, Action: string(task.Type), Outcome: "failure", Duration: time.Since(started).Milliseconds(), Error: category, Detail: task.Source})
		if !isTransientActionError(err) || time.Since(time.Unix(current.CreatedAt, 0)) > actionMaxAge {
			delete(actionTasks, key)
			actionPending.Store(int64(len(actionTasks)))
			appendActionEventLocked(actionEvent{Op: "drop", Key: key})
			actionMu.Unlock()
			log.Printf("[动作队列] 终止 chat=%d user=%d type=%s reason=%s", task.ChatID, task.UserID, task.Type, category)
			continue
		}
		current.Attempts++
		backoff := 500 * time.Millisecond
		for i := 1; i < current.Attempts; i++ {
			backoff *= 2
			if backoff >= actionMaxBackoff {
				backoff = actionMaxBackoff
				break
			}
		}
		current.NextAt = nextRetryUnix(time.Now(), backoff)
		appendActionEventLocked(actionEvent{Op: "upsert", Task: current})
		actionMu.Unlock()
		if current.Attempts == 1 || current.Attempts%5 == 0 {
			log.Printf("[动作队列] 失败，稍后重试 chat=%d user=%d type=%s attempt=%d reason=%s", task.ChatID, task.UserID, task.Type, current.Attempts, category)
		}
		signalActionQueue()
	}
}

// StopActionQueue stops workers and waits for in-flight Telegram requests to
// return. It is intentionally one-way because the queue owns process-lifetime
// workers and its outbox is replayed on the next process start.
func StopActionQueue(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	actionMu.Lock()
	started, stop := actionStarted, actionStop
	if started {
		actionStopped = true
	}
	actionMu.Unlock()
	if !started || stop == nil {
		return nil
	}
	actionStopOnce.Do(func() {
		close(stop)
		signalActionQueue()
	})
	done := make(chan struct{})
	go func() {
		actionWorkers.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func isTransientActionError(err error) bool {
	s := strings.ToLower(errString(err))
	return strings.Contains(s, "request failed") || strings.Contains(s, "timeout") || strings.Contains(s, "deadline") || strings.Contains(s, "context canceled") || strings.Contains(s, "eof") || strings.Contains(s, "internal server") || strings.Contains(s, "too many requests") || strings.Contains(s, "circuit open")
}
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
func executeAction(bot *tgbotapi.BotAPI, t *actionTask) error {
	if bot == nil {
		return errors.New("bot unavailable")
	}
	switch t.Type {
	case ActionRestrict:
		return RestrictUser(bot, t.ChatID, t.UserID, MutePermissions())
	case ActionRestrictUntil:
		return RestrictUserUntil(bot, t.ChatID, t.UserID, MutePermissions(), t.Until)
	case ActionUnrestrict:
		return RestrictUser(bot, t.ChatID, t.UserID, UnmutePermissions())
	case ActionBan:
		return BanUser(bot, t.ChatID, t.UserID)
	case ActionUnban:
		return UnbanUser(bot, t.ChatID, t.UserID)
	default:
		return errors.New("unknown action")
	}
}

type ActionQueueMetrics struct {
	Pending       int   `json:"pending"`
	InFlight      int   `json:"inFlight"`
	Success       int64 `json:"success"`
	Failures      int64 `json:"failures"`
	LastErrorUnix int64 `json:"lastErrorUnix"`
}

func ActionQueueMetricsSnapshot() ActionQueueMetrics {
	actionMu.Lock()
	p := len(actionTasks)
	i := len(actionInflight)
	actionMu.Unlock()
	telemetry.SetActionQueue(p, i)
	return ActionQueueMetrics{Pending: p, InFlight: i, Success: actionSuccess.Load(), Failures: actionFailures.Load(), LastErrorUnix: actionLastError.Load()}
}

func compactActionOutbox() {
	actionMu.Lock()
	ensureActionStoreLocked()
	p := actionPath
	tasks := make([]*actionTask, 0, len(actionTasks))
	for _, t := range actionTasks {
		c := *t
		tasks = append(tasks, &c)
	}
	if p == "" {
		actionMu.Unlock()
		return
	}
	tmp := p + ".tmp"
	actionPersist.Lock()
	defer actionPersist.Unlock()
	f, err := os.Create(tmp)
	if err != nil {
		actionMu.Unlock()
		return
	}
	enc := json.NewEncoder(f)
	for _, t := range tasks {
		_ = enc.Encode(actionEvent{Op: "upsert", Task: t})
	}
	_ = f.Close()
	_ = os.Rename(tmp, p)
	actionMu.Unlock()
}
