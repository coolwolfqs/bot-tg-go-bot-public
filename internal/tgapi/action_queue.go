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
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/safego"
	"tg-go-bot/internal/telemetry"
)

const (
	actionWorkerCount  = 4
	actionMaxAge       = 72 * time.Hour
	actionMaxBackoff   = 2 * time.Minute
	actionReleaseAging = 3 * time.Second
)

type ActionType string

const (
	ActionRestrict      ActionType = "restrict"
	ActionRestrictUntil ActionType = "restrict_until"
	ActionUnrestrict    ActionType = "unrestrict"
	ActionBan           ActionType = "ban"
	ActionUnban         ActionType = "unban"
)

// ActionTrace carries optional decision provenance through the durable action
// outbox. It is metadata only and does not alter queue ordering or execution.
// Empty fields keep legacy callers and old JSONL records fully compatible.
type ActionTrace struct {
	DecisionEventID     string `json:"decisionEventId,omitempty"`
	CorrelationID       string `json:"correlationId,omitempty"`
	PolicyVersion       int    `json:"policyVersion,omitempty"`
	StrategyFingerprint string `json:"strategyFingerprint,omitempty"`
}

type actionTask struct {
	ChatID    int64       `json:"chat_id"`
	UserID    int64       `json:"user_id"`
	Until     int64       `json:"until,omitempty"`
	Type      ActionType  `json:"type"`
	Source    string      `json:"source,omitempty"`
	CreatedAt int64       `json:"created_at"`
	NextAt    int64       `json:"next_at"`
	Attempts  int         `json:"attempts"`
	Trace     ActionTrace `json:"trace,omitempty"`
	// Bot 是入队时捕获的 bot 句柄（不持久化）。R114：worker 优先使用任务自带的
	// 句柄，仅在回放/旧任务（Bot=nil）时回退到进程级 actionBot——否则迟到的
	// 跨群扇出会覆盖全局 actionBot，把别的任务发给错误的 bot（REVIEW-BOT B8，
	// 也是 internal/blackbox 跨用例假失败的根因）。
	Bot *tgbotapi.BotAPI `json:"-"`
}
type actionEvent struct {
	Op   string      `json:"op"`
	Key  string      `json:"key,omitempty"`
	Task *actionTask `json:"task,omitempty"`
}

var (
	actionMu           sync.Mutex
	actionPersist      sync.Mutex
	banGuardMu         sync.RWMutex
	banGuard           func(chatID, userID int64, source string) bool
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

// SetBanGuard installs the process-level policy consulted both when a ban is
// enqueued and immediately before it is executed.  The action queue stays
// independent from admission/moderation packages; the composition root owns
// the callback wiring.
func SetBanGuard(guard func(chatID, userID int64, source string) bool) {
	banGuardMu.Lock()
	banGuard = guard
	banGuardMu.Unlock()
}

func banAllowed(chatID, userID int64, source string) bool {
	banGuardMu.RLock()
	guard := banGuard
	banGuardMu.RUnlock()
	return guard == nil || guard(chatID, userID, source)
}

func dropQueuedActionsForUser(userID, chatID int64, includeAllChats, includeRestrictions bool) int {
	if userID == 0 || (!includeAllChats && chatID == 0) {
		return 0
	}
	actionMu.Lock()
	defer actionMu.Unlock()
	ensureActionStoreLocked()
	removed := 0
	for key, task := range actionTasks {
		if task == nil || task.UserID != userID || actionInflight[key] {
			continue
		}
		if !includeAllChats && task.ChatID != chatID {
			continue
		}
		if task.Type != ActionBan && !(includeRestrictions && (task.Type == ActionRestrict || task.Type == ActionRestrictUntil)) {
			continue
		}
		delete(actionTasks, key)
		appendActionEventLocked(actionEvent{Op: "drop", Key: key})
		removed++
	}
	if removed > 0 {
		actionPending.Store(int64(len(actionTasks)))
		signalActionQueue()
	}
	return removed
}

// DropBanTasksForUser removes queued automatic bans for a user.  It is used
// when a user enters or completes a captcha session so a stale cross-group
// action cannot execute after the admission state has changed.  In-flight
// Telegram calls cannot be cancelled, but all not-yet-claimed tasks are
// removed durably.  Restriction tasks intentionally remain untouched.
func DropBanTasksForUser(userID int64) int {
	return dropQueuedActionsForUser(userID, 0, true, false)
}

// DropEnforcementTasksForUserInChat removes queued restrict/ban enforcement in
// one group.  It is used after a successful appeal to prevent a stale action
// from reapplying the old restriction after Telegram has converged.
func DropEnforcementTasksForUserInChat(chatID, userID int64) int {
	return dropQueuedActionsForUser(userID, chatID, false, true)
}

// DropEnforcementTasksForUser removes queued restrict/ban enforcement for a
// user across all groups.  It is intentionally separate from
// DropBanTasksForUser so captcha admission can keep its existing semantics.
func DropEnforcementTasksForUser(userID int64) int {
	return dropQueuedActionsForUser(userID, 0, true, true)
}

func actionOutboxPath() string {
	if p := strings.TrimSpace(os.Getenv("ACTION_OUTBOX_PATH")); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("CONFIG_PATH")); p != "" {
		return filepath.Join(filepath.Dir(p), "action_outbox.jsonl")
	}
	return "/opt/tg-unban-bot/action_outbox.jsonl"
}
func actionKey(t ActionType, chatID, userID int64) string {
	return fmt.Sprintf("%s:%d:%d", t, chatID, userID)
}

func ensureActionStoreLocked() {
	p := actionOutboxPath()
	if actionLoaded && actionPath == p {
		return
	}
	if actionLoaded && actionPath != p {
		// A process normally keeps one configured outbox for its whole lifetime,
		// but tests and controlled embedders may switch CONFIG_PATH at runtime.
		// Never execute tasks loaded from the previous store with the new BotAPI
		// or write their completion events into the new JSONL file.  The old file
		// remains intact and can be replayed if that configuration is restored.
		actionTasks = map[string]*actionTask{}
		actionInflight = map[string]bool{}
		actionPending.Store(0)
		actionInFlight.Store(0)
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
		if json.Unmarshal(s.Bytes(), &e) != nil {
			continue
		}
		switch e.Op {
		case "upsert":
			if e.Task == nil || e.Task.ChatID == 0 || e.Task.UserID == 0 {
				continue
			}
			actionTasks[actionKey(e.Task.Type, e.Task.ChatID, e.Task.UserID)] = e.Task
		case "done", "drop", "dlq":
			// dlq：panic 隔离后的死信，语义上等价于终态；原始任务体保留在
			// action-dlq.jsonl 供人工核查，绝不会在重启后被重新执行。
			if e.Key != "" {
				delete(actionTasks, e.Key)
			}
		}
	}
	actionPending.Store(int64(len(actionTasks)))
}

// appendActionEventLocked 追加一条 outbox 事件。返回值让调用方（未来）可以感知
// "耐久队列不可用"；失败时即使调用方忽略返回值，也会留下限频日志 + telemetry。
func appendActionEventLocked(e actionEvent) error {
	if actionPath == "" {
		return nil
	}
	raw, err := json.Marshal(e)
	if err != nil {
		reportOutboxPersistFailure("动作队列", "marshal", err)
		return err
	}
	actionPersist.Lock()
	defer actionPersist.Unlock()
	f, err := guardedOpenFile(actionPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		reportOutboxPersistFailure("动作队列", "open", err)
		return err
	}
	// O_CREATE 的权限位只在新建文件时生效：若文件是历史遗留的 0644，
	// 打开后仍会是 0644。显式 Chmod 以确保既有文件也被收紧。
	_ = f.Chmod(0o600)
	payload := append(raw, '\n')
	n, writeErr := f.Write(payload)
	if writeErr == nil && n != len(payload) {
		writeErr = io.ErrShortWrite
	}
	if closeErr := f.Close(); writeErr == nil && closeErr != nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		reportOutboxPersistFailure("动作队列", "write", writeErr)
		return writeErr
	}
	return nil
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
		task.Bot = bot
	}
	key := actionKey(task.Type, task.ChatID, task.UserID)
	if old := actionTasks[key]; old != nil {
		if task.Bot != nil {
			old.Bot = task.Bot
		}
		if task.Until > old.Until {
			old.Until = task.Until
		}
		if task.NextAt < old.NextAt || old.NextAt <= 0 {
			old.NextAt = task.NextAt
		}
		if old.Source == "" {
			old.Source = task.Source
		}
		mergeActionTrace(&old.Trace, task.Trace)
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

func mergeActionTrace(dst *ActionTrace, src ActionTrace) {
	if dst == nil {
		return
	}
	// Coalesced tasks from different decisions cannot identify a single source.
	if dst.DecisionEventID != src.DecisionEventID {
		dst.DecisionEventID = ""
	}
	if dst.CorrelationID == "" {
		dst.CorrelationID = src.CorrelationID
	}
	if dst.PolicyVersion == 0 {
		dst.PolicyVersion = src.PolicyVersion
	}
	if dst.StrategyFingerprint == "" {
		dst.StrategyFingerprint = src.StrategyFingerprint
	}
}

func newAction(bot *tgbotapi.BotAPI, typ ActionType, chatID, userID int64, until int64, source string) {
	newActionWithTrace(bot, typ, chatID, userID, until, source, ActionTrace{})
}

func newActionWithTrace(bot *tgbotapi.BotAPI, typ ActionType, chatID, userID int64, until int64, source string, trace ActionTrace) {
	now := time.Now().Unix()
	StartActionQueue(bot)
	enqueueAction(bot, &actionTask{ChatID: chatID, UserID: userID, Until: until, Type: typ, Source: source, CreatedAt: now, NextAt: now, Trace: trace})
}
func EnqueueRestrict(bot *tgbotapi.BotAPI, chatID, userID int64, source string) {
	newAction(bot, ActionRestrict, chatID, userID, 0, source)
}
func EnqueueRestrictWithTrace(bot *tgbotapi.BotAPI, chatID, userID int64, source string, trace ActionTrace) {
	newActionWithTrace(bot, ActionRestrict, chatID, userID, 0, source, trace)
}
func EnqueueRestrictUntilWithTrace(bot *tgbotapi.BotAPI, chatID, userID int64, until int64, source string, trace ActionTrace) {
	newActionWithTrace(bot, ActionRestrictUntil, chatID, userID, until, source, trace)
}
func EnqueueUnrestrict(bot *tgbotapi.BotAPI, chatID, userID int64, source string) {
	newAction(bot, ActionUnrestrict, chatID, userID, 0, source)
}
func EnqueueUnrestrictWithTrace(bot *tgbotapi.BotAPI, chatID, userID int64, source string, trace ActionTrace) {
	newActionWithTrace(bot, ActionUnrestrict, chatID, userID, 0, source, trace)
}
func EnqueueBan(bot *tgbotapi.BotAPI, chatID, userID int64, source string) {
	EnqueueBanWithTrace(bot, chatID, userID, source, ActionTrace{})
}
func EnqueueBanWithTrace(bot *tgbotapi.BotAPI, chatID, userID int64, source string, trace ActionTrace) {
	if !banAllowed(chatID, userID, source) {
		// The admission policy deliberately drops the stale ban rather than
		// leaving it in the outbox to execute after a later restart.
		telemetry.ObserveAction(string(ActionBan), "suppressed", "admission_pending")
		recordActionTraceEvent(ActionBan, chatID, userID, "suppressed", source, "admission_pending", 0, trace, 0)
		return
	}
	newActionWithTrace(bot, ActionBan, chatID, userID, 0, source, trace)
}
func EnqueueUnban(bot *tgbotapi.BotAPI, chatID, userID int64, source string) {
	newAction(bot, ActionUnban, chatID, userID, 0, source)
}

func recordActionTraceEvent(kind ActionType, chatID, userID int64, outcome, detail, errCategory string, duration int64, trace ActionTrace, until int64) {
	event := telemetry.Event{
		Type: "action", ChatID: chatID, UserID: userID, Action: string(kind), Outcome: outcome,
		Detail: detail, Error: errCategory, Duration: duration, DecisionEventID: trace.DecisionEventID, ActionUntil: until,
		CorrelationID: trace.CorrelationID, PolicyVersion: trace.PolicyVersion, StrategyFingerprint: trace.StrategyFingerprint,
	}
	telemetry.RecordEvent(event)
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
	var agedRelease *actionTask
	agedReleaseKey := ""
	for k, t := range actionTasks {
		if actionInflight[k] || actionTargetInflightLocked(t) {
			continue
		}
		if t.NextAt <= now {
			// A release that has waited beyond the aging window is promoted
			// ahead of unrelated enforcement. This prevents a busy group from
			// starving verified appeals, while the target-inflight gate above
			// preserves ordering for the same user/group.
			if isReleaseAction(t.Type) && now-t.CreatedAt >= int64(actionReleaseAging/time.Second) {
				if agedRelease == nil || t.CreatedAt < agedRelease.CreatedAt {
					agedRelease, agedReleaseKey = t, k
				}
				continue
			}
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
	if agedRelease != nil {
		selected, key = agedRelease, agedReleaseKey
	}
	if selected == nil {
		return nil, wait, ""
	}
	actionInflight[key] = true
	actionInFlight.Store(int64(len(actionInflight)))
	copy := *selected
	return &copy, 0, key
}

func isReleaseAction(typ ActionType) bool {
	return typ == ActionUnrestrict || typ == ActionUnban
}

func isEnforcementAction(typ ActionType) bool {
	return typ == ActionRestrict || typ == ActionRestrictUntil || typ == ActionBan
}

func actionTargetInflightLocked(task *actionTask) bool {
	if task == nil {
		return false
	}
	for key, inflight := range actionInflight {
		if !inflight {
			continue
		}
		current := actionTasks[key]
		if current != nil && current.ChatID == task.ChatID && current.UserID == task.UserID {
			return true
		}
	}
	return false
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
	actionMu.Lock()
	stop := actionStop
	actionMu.Unlock()
	actionWorkerLoop(id, stop)
}

// actionWorkerLoop 是动作 lane 的主循环。stop 由调用方注入：生产传入进程级
// actionStop，测试可传入独立通道，避免依赖进程单例。
func actionWorkerLoop(id int, stop <-chan struct{}) {
	for {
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
		runActionTask(task, key)
	}
}

// runActionTask 处理一个已认领的动作任务。panic 必须在本 loop 内恢复：未恢复
// 的 panic 会终止整个进程（systemd 重启期间 13 群失去审核）；同时 recover 后
// 必须释放 in-flight 认领并按最大退避重排，否则该动作键会永久卡死、或对确定性
// panic 热循环重试。
func runActionTask(task *actionTask, key string) {
	safego.RunRecovered("actionWorker", func(panicValue any) { recoverActionTask(key, panicValue) }, func() {
		bot := task.Bot
		if bot == nil {
			actionMu.Lock()
			bot = actionBot
			actionMu.Unlock()
		}
		started := time.Now()
		if task.Type == ActionBan && !banAllowed(task.ChatID, task.UserID, task.Source) {
			// A pending admission session may have started after this task was
			// queued.  Suppress it at the last safe point as well as at enqueue
			// time, and remove it from the durable outbox.
			suppressClaimedAction(key)
			telemetry.ObserveAction(string(task.Type), "suppressed", "admission_pending")
			recordActionTraceEvent(task.Type, task.ChatID, task.UserID, "suppressed", task.Source, "admission_pending", time.Since(started).Milliseconds(), task.Trace, task.Until)
			log.Printf("[动作队列] 入群审核期间抑制封禁 chat=%d user=%d source=%s", task.ChatID, task.UserID, task.Source)
			return
		}
		err := executeAction(bot, task)
		finishActionTask(task, key, err, started)
	})
}

// suppressClaimedAction 丢弃一条在入群审核期间被抑制的封禁任务（含持久化 drop 事件）。
func suppressClaimedAction(key string) {
	actionMu.Lock()
	defer actionMu.Unlock()
	delete(actionInflight, key)
	actionInFlight.Store(int64(len(actionInflight)))
	if actionTasks[key] != nil {
		delete(actionTasks, key)
		actionPending.Store(int64(len(actionTasks)))
		appendActionEventLocked(actionEvent{Op: "drop", Key: key})
	}
}

// recoverActionTask 处理一次 lane panic（R114 §2）：
//   - 释放 in-flight 认领，保证 lane 不会卡死；
//   - 任务**不进入常规退避重试**（panic 可能发生在副作用已发生之后，重试会
//     重复禁言/封禁），而是移出活跃队列、写 DLQ 并向 outbox 追加 `dlq` 事件
//     （重启后不会被重新加载执行）；
//   - telemetry action_panic_isolated +1，日志含 key 与 panic 摘要。
func recoverActionTask(key string, panicValue any) {
	// 簿记阶段的二次异常不得再次升级为进程退出。
	defer func() { _ = recover() }()
	summary := panicSummary(panicValue)
	actionMu.Lock()
	delete(actionInflight, key)
	actionInFlight.Store(int64(len(actionInflight)))
	task := actionTasks[key]
	if task != nil {
		delete(actionTasks, key)
		actionPending.Store(int64(len(actionTasks)))
		appendActionEventLocked(actionEvent{Op: "dlq", Key: key})
	}
	actionMu.Unlock()
	if task != nil {
		appendQueueDeadLetter(actionDeadLetterPath(), queueDeadLetter{
			Queue: "action", Key: key, Type: string(task.Type), ChatID: task.ChatID, UserID: task.UserID,
			Source: task.Source, Attempts: task.Attempts + 1, Panic: summary,
		})
	}
	observePanicIsolated("action", fmt.Sprintf("key=%s panic=%s", key, summary))
	signalActionQueue()
	log.Printf("[动作队列] worker panic 已隔离（不再重试，已入 DLQ）key=%s panic=%s", key, summary)
}

type actionOutcome int

const (
	actionOutcomeNone actionOutcome = iota
	actionOutcomeSuccess
	actionOutcomeDrop
	actionOutcomeRetry
)

// finishActionTask 把一次执行结果落到队列状态并把可观测副作用（telemetry、
// trace、日志）发出去。全部锁在内部用 defer 释放：即使清理路径 panic，也不会
// 让 actionMu 永久占用。
func finishActionTask(task *actionTask, key string, err error, started time.Time) {
	outcome, category, attempts := applyActionResult(task, key, err)
	switch outcome {
	case actionOutcomeSuccess:
		actionSuccess.Add(1)
		telemetry.ObserveAction(string(task.Type), "success", "")
		recordActionTraceEvent(task.Type, task.ChatID, task.UserID, "success", task.Source, "", time.Since(started).Milliseconds(), task.Trace, task.Until)
	case actionOutcomeDrop:
		telemetry.ObserveAction(string(task.Type), "failure", category)
		recordActionTraceEvent(task.Type, task.ChatID, task.UserID, "failure", task.Source, category, time.Since(started).Milliseconds(), task.Trace, task.Until)
		log.Printf("[动作队列] 终止 chat=%d user=%d type=%s reason=%s", task.ChatID, task.UserID, task.Type, category)
	case actionOutcomeRetry:
		telemetry.ObserveAction(string(task.Type), "failure", category)
		recordActionTraceEvent(task.Type, task.ChatID, task.UserID, "failure", task.Source, category, time.Since(started).Milliseconds(), task.Trace, task.Until)
		if attempts == 1 || attempts%5 == 0 {
			log.Printf("[动作队列] 失败，稍后重试 chat=%d user=%d type=%s attempt=%d reason=%s", task.ChatID, task.UserID, task.Type, attempts, category)
		}
		signalActionQueue()
	}
}

// applyActionResult 在 actionMu 保护下更新队列状态（与改造前逐行等价）。
func applyActionResult(task *actionTask, key string, err error) (actionOutcome, string, int) {
	actionMu.Lock()
	defer actionMu.Unlock()
	delete(actionInflight, key)
	actionInFlight.Store(int64(len(actionInflight)))
	current := actionTasks[key]
	if current == nil {
		return actionOutcomeNone, "", 0
	}
	if err == nil {
		delete(actionTasks, key)
		actionPending.Store(int64(len(actionTasks)))
		appendActionEventLocked(actionEvent{Op: "done", Key: key})
		return actionOutcomeSuccess, "", 0
	}
	actionFailures.Add(1)
	actionLastError.Store(time.Now().Unix())
	category := telemetry.CategorizeError(err, 0)
	if !isTransientActionError(err) || time.Since(time.Unix(current.CreatedAt, 0)) > actionMaxAge {
		delete(actionTasks, key)
		actionPending.Store(int64(len(actionTasks)))
		appendActionEventLocked(actionEvent{Op: "drop", Key: key})
		return actionOutcomeDrop, category, current.Attempts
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
	return actionOutcomeRetry, category, current.Attempts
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

// PendingAction is a read-only, credential-free view of queued moderation
// actions for targeted reconciliation. It deliberately exposes no BotAPI
// response or request body.
type PendingAction struct {
	ChatID    int64      `json:"chatId"`
	UserID    int64      `json:"userId"`
	Type      ActionType `json:"type"`
	Source    string     `json:"source,omitempty"`
	CreatedAt int64      `json:"createdAt"`
	NextAt    int64      `json:"nextAt"`
	Attempts  int        `json:"attempts"`
	InFlight  bool       `json:"inFlight"`
}

// PendingActionsForUser returns the durable action state for one user and
// optional group. It is read-only and intentionally does not claim or wake a
// worker.
func PendingActionsForUser(userID, chatID int64) []PendingAction {
	if userID == 0 {
		return nil
	}
	actionMu.Lock()
	ensureActionStoreLocked()
	result := make([]PendingAction, 0)
	for key, task := range actionTasks {
		if task == nil || task.UserID != userID || (chatID != 0 && task.ChatID != chatID) {
			continue
		}
		result = append(result, PendingAction{ChatID: task.ChatID, UserID: task.UserID, Type: task.Type, Source: task.Source, CreatedAt: task.CreatedAt, NextAt: task.NextAt, Attempts: task.Attempts, InFlight: actionInflight[key]})
	}
	actionMu.Unlock()
	sort.Slice(result, func(i, j int) bool {
		if result[i].CreatedAt != result[j].CreatedAt {
			return result[i].CreatedAt < result[j].CreatedAt
		}
		if result[i].ChatID != result[j].ChatID {
			return result[i].ChatID < result[j].ChatID
		}
		return result[i].Type < result[j].Type
	})
	return result
}

type ActionQueueMetrics struct {
	Pending              int   `json:"pending"`
	InFlight             int   `json:"inFlight"`
	ReleasePending       int   `json:"releasePending"`
	EnforcementPending   int   `json:"enforcementPending"`
	OldestPendingAgeSecs int64 `json:"oldestPendingAgeSeconds"`
	Success              int64 `json:"success"`
	Failures             int64 `json:"failures"`
	LastErrorUnix        int64 `json:"lastErrorUnix"`
}

func ActionQueueMetricsSnapshot() ActionQueueMetrics {
	actionMu.Lock()
	p := len(actionTasks)
	i := len(actionInflight)
	releasePending, enforcementPending := 0, 0
	oldestAge := int64(0)
	now := time.Now().Unix()
	for _, task := range actionTasks {
		if task == nil {
			continue
		}
		if isReleaseAction(task.Type) {
			releasePending++
		}
		if isEnforcementAction(task.Type) {
			enforcementPending++
		}
		if task.CreatedAt > 0 && now >= task.CreatedAt && now-task.CreatedAt > oldestAge {
			oldestAge = now - task.CreatedAt
		}
	}
	actionMu.Unlock()
	telemetry.SetActionQueue(p, i)
	return ActionQueueMetrics{
		Pending: p, InFlight: i, ReleasePending: releasePending, EnforcementPending: enforcementPending,
		OldestPendingAgeSecs: oldestAge, Success: actionSuccess.Load(), Failures: actionFailures.Load(), LastErrorUnix: actionLastError.Load(),
	}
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
	// 不能用 os.Create：它按 0666&~umask 建文件（通常 0644），
	// 重命名后会让 outbox 重新变成世界可读。
	f, err := guardedOpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		actionMu.Unlock()
		return
	}
	enc := json.NewEncoder(f)
	writeErr := error(nil)
	for _, t := range tasks {
		if err := enc.Encode(actionEvent{Op: "upsert", Task: t}); err != nil {
			writeErr = err
			break
		}
	}
	if writeErr == nil {
		writeErr = f.Sync()
	}
	closeErr := f.Close()
	if writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		_ = os.Remove(tmp)
		log.Printf("[动作队列] outbox 压缩失败，保留原文件: %v", writeErr)
	} else if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		log.Printf("[动作队列] outbox 原子替换失败: %v", err)
	}
	actionMu.Unlock()
}
