// Package registry 提供更新处理器注册与分发机制。
//
// 路由平台只依赖本包做分发；业务模块通过 Register 接入，
// 互不感知、平台零改动。
package registry

import (
	"log"
	"sort"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/whitelist"
)

// Handler 描述一个更新处理器。
// Match 返回是否处理该 update；Handle 返回是否已消费（消费后停止分发）。
type Handler struct {
	Name string
	// Stage is the business phase of a handler. New modules should use Stage
	// and EventKinds instead of inventing a global integer priority. Priority
	// remains as a compatibility tie-breaker for handlers that have not yet
	// migrated.
	Stage      Stage
	EventKinds []EventKind
	Priority   int // legacy tie-breaker; retained during the migration window
	Match      func(u tgbotapi.Update) bool
	Handle     func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool
}

// Stage describes an explicit business phase in the update pipeline. The
// order is intentionally owned by the registry rather than by package
// registration order, so adding a module cannot silently move an existing
// safety gate.
type Stage string

const (
	StageExemption  Stage = "exemption"
	StageMembership Stage = "membership"
	StageCommand    Stage = "command"
	StageGuard      Stage = "guard"
	StageObserve    Stage = "observe"
	StageContent    Stage = "content"
	StageCallback   Stage = "callback"
	StageFallback   Stage = "fallback"
)

type EventKind string

const (
	EventMessage       EventKind = "message"
	EventEditedMessage EventKind = "edited_message"
	EventCallback      EventKind = "callback_query"
	EventChatMember    EventKind = "chat_member"
	EventMyChatMember  EventKind = "my_chat_member"
	EventOther         EventKind = "other"
)

// Registry 是处理器注册表。
type Registry struct {
	handlers []*Handler
}

func New() *Registry {
	return &Registry{}
}

// Register 按优先级插入 handler。
func (r *Registry) Register(h *Handler) {
	if h == nil || h.Match == nil || h.Handle == nil {
		log.Printf("[registry] 忽略无效 handler: %+v", h)
		return
	}
	if h.Name == "" {
		h.Name = "anonymous"
	}
	if h.Stage == "" {
		h.Stage = legacyStage(h.Priority)
	}
	r.handlers = append(r.handlers, h)
	sort.SliceStable(r.handlers, func(i, j int) bool {
		left, right := stageOrder(r.handlers[i].Stage), stageOrder(r.handlers[j].Stage)
		if left != right {
			return left < right
		}
		if r.handlers[i].Priority != r.handlers[j].Priority {
			return r.handlers[i].Priority < r.handlers[j].Priority
		}
		return r.handlers[i].Name < r.handlers[j].Name
	})
	log.Printf("[registry] 注册 handler: %s (stage=%s, events=%v, legacy_priority=%d, total=%d)", h.Name, h.Stage, h.EventKinds, h.Priority, len(r.handlers))
}

// Dispatch 按优先级分发 update，第一个消费的 handler 停止分发。
// 任何 handler panic 由调用方（路由平台）的 recover 兜底。
func (r *Registry) Dispatch(bot *tgbotapi.BotAPI, u tgbotapi.Update) {
	// Global user exemption is intentionally below the polling layer and above
	// every module. It prevents a whitelisted person's ordinary messages,
	// group commands, appeals, statistics and member operations from reaching
	// business handlers. Private appeal commands and callbacks are explicit
	// control-plane paths handled by their owning modules.
	if whitelist.ShouldBypass(u) {
		return
	}
	for _, h := range r.handlers {
		if !matchesEventKind(h.EventKinds, updateKind(u)) {
			continue
		}
		if !h.Match(u) {
			continue
		}
		if h.Handle(bot, u) {
			return
		}
	}
}

func stageOrder(stage Stage) int {
	switch stage {
	case StageExemption:
		return 0
	case StageMembership:
		return 10
	case StageCommand:
		return 20
	case StageGuard:
		return 30
	case StageObserve:
		return 40
	case StageContent:
		return 50
	case StageCallback:
		return 60
	case StageFallback:
		return 90
	default:
		return 80
	}
}

func legacyStage(priority int) Stage {
	switch {
	case priority <= 0:
		return StageExemption
	case priority == 1:
		return StageMembership
	case priority <= 3:
		return StageCommand
	case priority <= 5:
		return StageGuard
	case priority <= 7:
		return StageContent
	case priority <= 8:
		return StageContent
	case priority <= 11:
		return StageCallback
	default:
		return StageFallback
	}
}

func matchesEventKind(allowed []EventKind, kind EventKind) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, item := range allowed {
		if item == kind || item == EventOther && kind == EventOther {
			return true
		}
	}
	return false
}

func updateKind(u tgbotapi.Update) EventKind {
	switch {
	case u.CallbackQuery != nil:
		return EventCallback
	case u.MyChatMember != nil:
		return EventMyChatMember
	case u.ChatMember != nil:
		return EventChatMember
	case u.Message != nil:
		return EventMessage
	case u.EditedMessage != nil:
		return EventEditedMessage
	default:
		return EventOther
	}
}
