package admin

import (
	"context"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

const systemCleanupProbeInterval = 5 * time.Minute

// SystemMessageCleanupStatus is a read-only health contract for the control
// plane. The policy is global, but the Telegram permission is group-scoped.
// Keeping this in admin (the owner of membership events) avoids making 8099
// infer runtime capability from a welcome/goodbye switch.
type SystemMessageCleanupStatus struct {
	Enabled           bool   `json:"enabled"`
	Ready             bool   `json:"ready"`
	BotStatus         string `json:"botStatus"`
	CanDeleteMessages bool   `json:"canDeleteMessages"`
	Message           string `json:"message"`
	CheckedAt         string `json:"checkedAt,omitempty"`
	LastFailure       string `json:"lastFailure,omitempty"`
	LastFailureAt     string `json:"lastFailureAt,omitempty"`
}

type systemCleanupState struct {
	status    SystemMessageCleanupStatus
	lastProbe time.Time
	probing   bool
}

var systemCleanup = struct {
	sync.RWMutex
	items map[int64]*systemCleanupState
}{items: map[int64]*systemCleanupState{}}

func defaultSystemMessageCleanupStatus() SystemMessageCleanupStatus {
	return SystemMessageCleanupStatus{
		Enabled:   true,
		BotStatus: "unknown",
		Message:   "正在检测机器人删除权限",
	}
}

// StartSystemMessageCleanupMonitor probes every managed group at startup and
// refreshes the result periodically. Telegram permissions are external state;
// the dashboard must show that state instead of treating a queued delete as a
// successful delete.
func StartSystemMessageCleanupMonitor(bot *tgbotapi.BotAPI) {
	StartSystemMessageCleanupMonitorContext(context.Background(), bot)
}

// StartSystemMessageCleanupMonitorContext owns the periodic probe ticker by
// the process lifecycle. Individual permission probes remain asynchronous so
// Telegram latency cannot block the monitor or update dispatch.
func StartSystemMessageCleanupMonitorContext(ctx context.Context, bot *tgbotapi.BotAPI) {
	if bot == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for _, chatID := range common.GetManagedGroupIDs() {
		RefreshSystemMessageCleanup(bot, chatID)
	}
	go func() {
		ticker := time.NewTicker(systemCleanupProbeInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				for _, chatID := range common.GetManagedGroupIDs() {
					RefreshSystemMessageCleanup(bot, chatID)
				}
			}
		}
	}()
}

// RefreshSystemMessageCleanup is throttled and asynchronous so a Telegram
// permission probe never blocks update dispatch or the deletion queue.
func RefreshSystemMessageCleanup(bot *tgbotapi.BotAPI, chatID int64) {
	if bot == nil || chatID == 0 {
		return
	}
	systemCleanup.Lock()
	state := systemCleanup.items[chatID]
	if state == nil {
		state = &systemCleanupState{status: defaultSystemMessageCleanupStatus()}
		systemCleanup.items[chatID] = state
	}
	if state.probing || (!state.lastProbe.IsZero() && time.Since(state.lastProbe) < systemCleanupProbeInterval) {
		systemCleanup.Unlock()
		return
	}
	state.probing = true
	systemCleanup.Unlock()

	go func() {
		status := probeSystemMessageCleanup(bot, chatID)
		systemCleanup.Lock()
		current := systemCleanup.items[chatID]
		if current == nil {
			current = &systemCleanupState{}
			systemCleanup.items[chatID] = current
		}
		current.status = status
		current.lastProbe = time.Now()
		current.probing = false
		systemCleanup.Unlock()
	}()
}

func probeSystemMessageCleanup(bot *tgbotapi.BotAPI, chatID int64) SystemMessageCleanupStatus {
	status := defaultSystemMessageCleanupStatus()
	status.CheckedAt = time.Now().Format(time.RFC3339)
	if bot.Self.ID == 0 {
		status.Message = "机器人身份未就绪，暂不能核验删除权限"
		return status
	}
	member, err := tgapi.GetChatMember(bot, tgbotapi.GetChatMemberConfig{
		ChatConfigWithUser: tgbotapi.ChatConfigWithUser{ChatID: chatID, UserID: bot.Self.ID},
	})
	if err != nil {
		status.Message = "暂时无法核验 Telegram 删除权限，删除任务会继续保留重试"
		return status
	}
	status.BotStatus = member.Status
	status.CanDeleteMessages = member.Status == "creator" || (member.Status == "administrator" && member.CanDeleteMessages)
	status.Ready = status.CanDeleteMessages
	if status.Ready {
		status.Message = "机器人具备删除消息权限，入群/退群系统提示会自动清理"
	} else if member.Status == "administrator" {
		status.Message = "机器人是管理员，但没有删除消息权限，请开启“删除消息”"
	} else {
		status.Message = "机器人当前不是管理员，无法删除入群/退群系统提示"
	}
	return status
}

// GetSystemMessageCleanupStatus returns a safe snapshot for Control API and
// 8099. Unknown is intentionally not reported as ready.
func GetSystemMessageCleanupStatus(chatID int64) SystemMessageCleanupStatus {
	systemCleanup.RLock()
	state := systemCleanup.items[chatID]
	if state == nil {
		systemCleanup.RUnlock()
		return defaultSystemMessageCleanupStatus()
	}
	status := state.status
	systemCleanup.RUnlock()
	return status
}

// RecordDeleteFailure is registered as a tgapi observer by the executable.
// It turns a previously silent Telegram rejection into an actionable group
// health state while leaving retry ownership inside tgapi.
func RecordDeleteFailure(chatID int64, reason tgapi.DeleteReason, err error) {
	if reason != tgapi.DeleteReasonSystem || err == nil {
		return
	}
	systemCleanup.Lock()
	state := systemCleanup.items[chatID]
	if state == nil {
		state = &systemCleanupState{status: defaultSystemMessageCleanupStatus()}
		systemCleanup.items[chatID] = state
	}
	message := tgapi.SanitizeError(err)
	if strings.Contains(strings.ToLower(message), "not enough rights") || strings.Contains(strings.ToLower(message), "message can't be deleted") {
		state.status.Message = "Telegram 拒绝删除系统提示，请将机器人设为管理员并开启“删除消息”"
	} else {
		state.status.Message = "Telegram 删除系统提示失败，任务已保留并会自动重试"
	}
	state.status.Ready = false
	state.status.CanDeleteMessages = false
	state.status.LastFailure = message
	state.status.LastFailureAt = time.Now().Format(time.RFC3339)
	systemCleanup.Unlock()
}
