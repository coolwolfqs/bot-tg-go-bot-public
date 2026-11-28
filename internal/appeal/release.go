package appeal

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
	"tg-go-bot/internal/telemetry"
	"tg-go-bot/internal/tgapi"
)

const appealOperationAttempts = 3

// SuccessHook is called only after Telegram reports the requested member state
// has converged.  The composition root uses it to release cross-domain
// admission and classifier state without creating an appeal->moderation
// dependency.
type SuccessHook func(userID, chatID int64, action string)

var (
	successHookMu sync.RWMutex
	successHook   SuccessHook
)

// SetSuccessHook wires the post-convergence state cleanup owned by the
// application composition root.  A nil hook is valid for package embedders.
func SetSuccessHook(hook SuccessHook) {
	successHookMu.Lock()
	successHook = hook
	successHookMu.Unlock()
}

func notifyAppealSuccess(userID, chatID int64, action string) {
	successHookMu.RLock()
	hook := successHook
	successHookMu.RUnlock()
	if hook == nil {
		return
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("[申诉] 成功后状态收敛回调异常: %v", recovered)
		}
	}()
	hook(userID, chatID, action)
}

func retryAppealOperation(operation func() error) error {
	var lastErr error
	for attempt := 0; attempt < appealOperationAttempts; attempt++ {
		lastErr = operation()
		if lastErr == nil || !tgapi.IsTransientError(lastErr) || attempt == appealOperationAttempts-1 {
			return lastErr
		}
		time.Sleep(time.Duration(250*(1<<attempt)) * time.Millisecond)
	}
	return lastErr
}

func appealGetMe(bot *tgbotapi.BotAPI) (tgbotapi.User, error) {
	if bot == nil {
		return tgbotapi.User{}, errors.New("bot unavailable")
	}
	var me tgbotapi.User
	err := retryAppealOperation(func() error {
		var err error
		me, err = tgapi.GetMe(bot)
		return err
	})
	return me, err
}

func appealGetMember(bot *tgbotapi.BotAPI, chatID, userID int64) (tgbotapi.ChatMember, error) {
	if bot == nil {
		return tgbotapi.ChatMember{}, errors.New("bot unavailable")
	}
	var member tgbotapi.ChatMember
	err := retryAppealOperation(func() error {
		var err error
		member, err = tgapi.GetChatMember(bot, tgbotapi.GetChatMemberConfig{
			ChatConfigWithUser: tgbotapi.ChatConfigWithUser{
				ChatID: chatID,
				UserID: userID,
			},
		})
		return err
	})
	return member, err
}

// appealRestrictionKind 报告成员在目标群的**限制类型**（""=未受限）：
// "unban" = 已被封禁（kicked）；"unmute" = 被禁言（restricted 且不能发言）。
//
// R124：本函数是"用户是否被限制"的**唯一判据**，同时用于：
//   - executeAppeal 的前置校验（申诉执行侧）；
//   - /start 的受限群自动识别（detectRestrictedGroups）。
//
// 两处同源，避免"识别说受限、执行说未受限"的判据分叉。
func appealRestrictionKind(member tgbotapi.ChatMember) string {
	switch member.Status {
	case "kicked":
		return "unban"
	case "restricted":
		if !member.CanSendMessages {
			return "unmute"
		}
	}
	return ""
}

func appealStateConverged(action string, member tgbotapi.ChatMember) bool {
	if action == "unban" {
		return member.Status != "kicked"
	}
	if action == "unmute" {
		return member.Status == "member" ||
			member.Status == "administrator" ||
			member.Status == "creator" ||
			(member.Status == "restricted" && member.CanSendMessages)
	}
	return false
}

func appealMemberStateMessage(action, groupName string, member tgbotapi.ChatMember) string {
	if action == "unmute" {
		if member.Status == "restricted" && member.CanSendMessages {
			return fmt.Sprintf("❌ 你在「%s」当前已经可以发言，无需重复解除禁言。", groupName)
		}
		return fmt.Sprintf("❌ 你在「%s」当前不是可自动解除的禁言状态（当前: %s）。", groupName, member.Status)
	}
	switch member.Status {
	case "restricted":
		if !member.CanSendMessages {
			return fmt.Sprintf("❌ 你在「%s」当前是禁言状态，请选择「解除禁言」，不是「解封」。", groupName)
		}
		return fmt.Sprintf("❌ 你在「%s」当前未被封禁，无需重复解封。", groupName)
	case "member", "administrator", "creator":
		return fmt.Sprintf("❌ 你在「%s」当前未被封禁（当前: %s）。", groupName, member.Status)
	case "left":
		return fmt.Sprintf("❌ 你当前不在「%s」中，没有可解除的封禁记录。", groupName)
	default:
		return fmt.Sprintf("❌ 你在「%s」的成员状态无法确认（当前: %s），请联系群管理员。", groupName, member.Status)
	}
}

// executeAppeal executes an appeal with precondition checks, bounded retries,
// and a Telegram read-after-write confirmation.  The legacy implementation is
// kept in handler.go only as a historical reference for this remote repair;
// this function is the active worker entrypoint.
func executeAppeal(task *appealExecTask) {
	if task == nil || task.bot == nil {
		log.Printf("[申诉] 忽略无效执行任务")
		return
	}
	bot := task.bot
	chatID := task.chatID
	userID := task.userID
	action := task.action
	actionLabel := task.actionLabel
	targetCID := task.targetCID
	targetName := task.targetName
	started := time.Now()
	var attribution *telemetry.DecisionAttribution
	// R122：终态词汇统一为 granted/rejected（此前为 success/failure），并复用统一的
	// appeal 事件出口；Detail 只放非隐私原因码（不再写群名）。**行为零变化**。
	outcome := appealOutcomeRejected
	failureReason := ""
	defer func() {
		detail := "ok"
		if outcome != appealOutcomeGranted {
			detail = "failed"
		}
		event := telemetry.Event{
			Type: "appeal", ChatID: targetCID, UserID: userID, Action: action,
			Outcome: outcome, Duration: time.Since(started).Milliseconds(),
			Detail: detail, Error: failureReason,
		}
		// 只有确认的执行回执能关联处置；缺失证据仍保留申诉结果。
		if attr := attribution; attr != nil {
			if attr.CorrelationID != "" {
				event.CorrelationID = attr.CorrelationID
			}
			event.Payload = attr.ToPayload()

		}
		if outcome == appealOutcomeGranted && attribution == nil {
			event.Payload = map[string]any{"executionAttribution": "unverified"}
		}
		telemetry.RecordEvent(event)
	}()

	fail := func(message string, err error) {
		if err != nil {
			failureReason = tgapi.SanitizeError(err)
			if failureReason == "" {
				failureReason = message
			}
		} else {
			failureReason = message
		}
		if task.progressMsgID > 0 {
			_, _ = tgapi.RequestWithRetry(bot, tgbotapi.NewDeleteMessage(chatID, task.progressMsgID))
		}
		if message == "" && err != nil {
			message = friendlyError(err, action, targetName)
		}
		if message == "" {
			message = fmt.Sprintf("❌ %s失败，请稍后重试或联系群管理员。", actionLabel)
		}
		tgapi.SafeSend(bot, tgbotapi.NewMessage(chatID, message))
	}

	if action != "unban" && action != "unmute" {
		fail("❌ 无效的申诉操作，请重新发送 /start。", nil)
		return
	}

	// 机器人权限检查必须 fail closed。原实现在 getMe 失败时跳过了
	// 管理员校验，造成“网络失败仍继续写操作”的不可解释行为。
	botMe, err := appealGetMe(bot)
	if err != nil {
		fail("❌ 暂时无法确认机器人在目标群的管理权限，请稍后重试。", err)
		return
	}
	botMember, err := appealGetMember(bot, targetCID, botMe.ID)
	if err != nil {
		fail("❌ 暂时无法确认机器人在目标群的管理权限，请稍后重试。", err)
		return
	}
	if botMember.Status != "creator" && botMember.Status != "administrator" {
		fail(fmt.Sprintf("❌ %s失败：机器人在「%s」不是管理员。请联系该群管理员设置。", actionLabel, targetName), nil)
		return
	}

	member, err := appealGetMember(bot, targetCID, userID)
	if err != nil {
		errText := strings.ToLower(tgapi.SanitizeError(err))
		if strings.Contains(errText, "member not found") ||
			strings.Contains(errText, "user not found") ||
			strings.Contains(errText, "participant") {
			fail(fmt.Sprintf("❌ 你在「%s」中没有受限制的记录，或当前不在该群中。", targetName), err)
		} else {
			fail("❌ 查询群状态失败，请稍后重试。", err)
		}
		return
	}

	// R124：改用共享判据 appealRestrictionKind（与 /start 自动识别同源），
	// 判定结果与失败文案与原实现完全一致。
	if appealRestrictionKind(member) != action {
		fail(appealMemberStateMessage(action, targetName, member), nil)
		return
	}

	attribution = telemetry.LookupExecutedDecisionAttribution(userID, targetCID, action, member.UntilDate)

	// 先清理目标群的旧限制动作和用户的旧自动封禁动作，避免一个
	// 已经排队的 ban/restrict 在申诉成功后又把 Telegram 状态写回去。
	tgapi.DropEnforcementTasksForUser(userID)

	converged := false
	var operationErr error
	for cycle := 0; cycle < 2; cycle++ {
		if action == "unban" {
			operationErr = retryAppealOperation(func() error {
				return tgapi.UnbanUser(bot, targetCID, userID)
			})
		} else {
			operationErr = retryAppealOperation(func() error {
				return tgapi.RestrictUser(bot, targetCID, userID, tgapi.UnmutePermissions())
			})
		}
		if operationErr != nil {
			failureReason = tgapi.SanitizeError(operationErr)
			if !tgapi.IsTransientError(operationErr) || cycle == 1 {
				break
			}
			time.Sleep(400 * time.Millisecond)
			continue
		}

		member, operationErr = appealGetMember(bot, targetCID, userID)
		if operationErr != nil {
			failureReason = tgapi.SanitizeError(operationErr)
			if !tgapi.IsTransientError(operationErr) || cycle == 1 {
				break
			}
			time.Sleep(400 * time.Millisecond)
			continue
		}
		if appealStateConverged(action, member) {
			converged = true
			break
		}
		failureReason = "telegram member state did not converge"
		if cycle == 0 {
			time.Sleep(400 * time.Millisecond)
		}
	}
	if !converged {
		if operationErr != nil && tgapi.IsTransientError(operationErr) {
			fail("❌ Telegram 网络暂时不稳定，操作结果未能确认；系统不会把这次申诉标记为成功，请稍后重试。", operationErr)
		} else if operationErr != nil {
			fail("", operationErr)
		} else {
			fail("❌ Telegram 未确认「"+targetName+"」的状态已完成变更，系统不会把这次申诉标记为成功，请联系管理员核查。", nil)
		}
		return
	}

	if task.progressMsgID > 0 {
		_, _ = tgapi.RequestWithRetry(bot, tgbotapi.NewDeleteMessage(chatID, task.progressMsgID))
	}
	// The Telegram state is now authoritative.  Cleanup is intentionally after
	// read-after-write confirmation so a failed appeal cannot erase protections.
	tgapi.DropEnforcementTasksForUser(userID)
	if action == "unban" {
		punish.ClearBanCooldown(userID)
		punish.SyncUnban(bot, userID, targetCID)
	}
	notifyAppealSuccess(userID, targetCID, action)
	outcome = appealOutcomeGranted

	newCount := IncAppealCount(userID)
	remaining := MaxAppealCount - newCount
	if remaining < 0 {
		remaining = 0
	}
	successTxt := fmt.Sprintf(`✅ **%s成功！**

你在「%s」的%s已解除。

⚠️ 请遵守群规，避免再次被管理处罚。

已解封 %d/%d 次，剩余 %d 次。`,
		actionLabel, targetName, map[string]string{"unban": "封禁", "unmute": "禁言"}[action], newCount, MaxAppealCount, remaining)
	successMsg := tgbotapi.NewMessage(chatID, successTxt)
	successMsg.ParseMode = "Markdown"
	tgapi.SafeSend(bot, successMsg)

	notifyTxt := fmt.Sprintf(
		"🔈 %s 已%s，请大家监督其发言。",
		task.userDisplay, map[string]string{"unban": "解封", "unmute": "解除禁言"}[action],
	)
	notifyMsg := tgbotapi.NewMessage(targetCID, notifyTxt)
	notifyMsg.ParseMode = "Markdown"
	tgapi.SendWithAutoDelete(bot, notifyMsg, common.DeleteDelay)

	log.Printf("[申诉] %s: %s(%d) in %s(%d)", actionLabel, task.userDisplay, userID, targetName, targetCID)
}
