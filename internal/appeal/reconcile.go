package appeal

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
	"tg-go-bot/internal/telemetry"
	"tg-go-bot/internal/tgapi"
)

// ReconciliationRequest is deliberately narrow: the control plane can inspect
// one user across managed groups, or one exact managed group, and an apply is
// allowed only with an explicit confirmation. No bulk/unscoped mutation exists.
type ReconciliationRequest struct {
	UserID   int64
	ChatID   int64
	Action   string // auto, unban or unmute
	FromUnix int64
	ToUnix   int64
	Apply    bool
	Confirm  bool
}

type reconciliationObservation struct {
	ChatID          int64  `json:"chatId"`
	ChatName        string `json:"chatName"`
	BotStatus       string `json:"botStatus,omitempty"`
	BotIsAdmin      bool   `json:"botIsAdmin"`
	MemberStatus    string `json:"memberStatus,omitempty"`
	CanSendMessages bool   `json:"canSendMessages"`
	Error           string `json:"error,omitempty"`
	CheckedAt       string `json:"checkedAt"`
}

type reconciliationHistoryRow struct {
	At      string `json:"at"`
	ChatID  int64  `json:"chatId,omitempty"`
	Action  string `json:"action,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	Error   string `json:"error,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

func normalizeReconciliationAction(action string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "", "auto":
		return "auto", nil
	case "unban", "unmute":
		return strings.ToLower(strings.TrimSpace(action)), nil
	default:
		return "", errors.New("对账操作只能是 auto、unban 或 unmute")
	}
}

func reconciliationGroups(chatID int64) ([]int64, error) {
	groups := common.GetManagedGroupIDs()
	if chatID == 0 {
		return groups, nil
	}
	if !common.IsManagedGroup(chatID) {
		return nil, errors.New("只能对已托管群组执行申诉对账")
	}
	return []int64{chatID}, nil
}

func reconciliationEventInRange(event telemetry.Event, chatID, fromUnix, toUnix int64) bool {
	if event.Type != "appeal" || event.UserID == 0 {
		return false
	}
	if chatID != 0 && event.ChatID != chatID {
		return false
	}
	if fromUnix == 0 && toUnix == 0 {
		return true
	}
	at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(event.At))
	if err != nil {
		return false
	}
	ts := at.Unix()
	return (fromUnix == 0 || ts >= fromUnix) && (toUnix == 0 || ts <= toUnix)
}

func reconciliationConverged(action string, member tgbotapi.ChatMember) bool {
	return appealStateConverged(action, member)
}

func reconciliationAdminStatus(status string) bool {
	return status == "creator" || status == "administrator"
}

// ReconcileAppeal performs a bounded read-only audit by default. The apply
// branch mutates only the exact managed group requested, verifies the final
// Telegram state, and never calls cross-group SyncUnban. This keeps a repair
// from unexpectedly releasing the same user elsewhere.
func ReconcileAppeal(ctx context.Context, bot *tgbotapi.BotAPI, request ReconciliationRequest) (map[string]any, error) {
	if request.UserID <= 0 {
		return nil, errors.New("userId 必须是正数")
	}
	if bot == nil {
		return nil, errors.New("bot unavailable")
	}
	if request.Apply && !request.Confirm {
		return nil, errors.New("定向修复必须显式 confirm=true")
	}
	if request.Apply && request.ChatID == 0 {
		return nil, errors.New("定向修复必须指定一个 chatId，先用 dry-run 核对范围")
	}
	action, err := normalizeReconciliationAction(request.Action)
	if err != nil {
		return nil, err
	}
	if request.FromUnix < 0 || request.ToUnix < 0 || (request.FromUnix > 0 && request.ToUnix > 0 && request.FromUnix > request.ToUnix) {
		return nil, errors.New("申诉时间范围无效")
	}
	groups, err := reconciliationGroups(request.ChatID)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	result := map[string]any{
		"userId":               request.UserID,
		"chatId":               request.ChatID,
		"action":               action,
		"dryRun":               !request.Apply,
		"applyRequested":       request.Apply,
		"confirmationRequired": true,
		"generatedAt":          time.Now().UTC().Format(time.RFC3339Nano),
		"observations":         []reconciliationObservation{},
		"appealHistory":        []reconciliationHistoryRow{},
		"automaticBanLedger":   punish.AutomaticBanRecords(request.UserID, request.ChatID),
		"pendingActions":       tgapi.PendingActionsForUser(request.UserID, request.ChatID),
		"applied":              []map[string]any{},
		"warnings":             []string{},
	}
	warnings := make([]string, 0, 4)
	addWarning := func(message string) { warnings = append(warnings, message) }

	if events, loadErr := telemetry.LoadEvents(10000); loadErr != nil {
		addWarning("申诉历史读取失败: " + tgapi.SanitizeError(loadErr))
	} else {
		history := make([]reconciliationHistoryRow, 0)
		for _, event := range events {
			if event.UserID != request.UserID || !reconciliationEventInRange(event, request.ChatID, request.FromUnix, request.ToUnix) {
				continue
			}
			history = append(history, reconciliationHistoryRow{At: event.At, ChatID: event.ChatID, Action: event.Action, Outcome: event.Outcome, Error: event.Error, Detail: event.Detail})
		}
		sort.Slice(history, func(i, j int) bool { return history[i].At < history[j].At })
		result["appealHistory"] = history
	}

	botMe, botErr := appealGetMe(bot)
	if botErr != nil {
		addWarning("机器人身份无法确认，所有 apply 操作均跳过: " + tgapi.SanitizeError(botErr))
	}

	observations := make([]reconciliationObservation, 0, len(groups))
	for _, chatID := range groups {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		observation := reconciliationObservation{ChatID: chatID, ChatName: common.GetGroupName(chatID), CheckedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		if botErr == nil {
			botMember, memberErr := appealGetMember(bot, chatID, botMe.ID)
			if memberErr != nil {
				observation.Error = "机器人状态查询失败: " + tgapi.SanitizeError(memberErr)
			} else {
				observation.BotStatus = botMember.Status
				observation.BotIsAdmin = reconciliationAdminStatus(botMember.Status)
				if !observation.BotIsAdmin {
					observation.Error = "机器人不是 creator/administrator"
				}
			}
		} else {
			observation.Error = "机器人身份无法确认"
		}
		member, memberErr := appealGetMember(bot, chatID, request.UserID)
		if memberErr != nil {
			if observation.Error != "" {
				observation.Error += "; "
			}
			observation.Error += "用户状态查询失败: " + tgapi.SanitizeError(memberErr)
		} else {
			observation.MemberStatus = member.Status
			observation.CanSendMessages = member.CanSendMessages
		}
		observations = append(observations, observation)
	}
	result["observations"] = observations

	if request.Apply {
		// Only the exact requested observation can reach this branch because
		// apply requires request.ChatID above.
		index := -1
		for i := range observations {
			if observations[i].ChatID == request.ChatID {
				index = i
				break
			}
		}
		if index < 0 {
			addWarning("未找到指定群组的状态快照，未执行修复")
		} else {
			observation := observations[index]
			resolvedAction := action
			if resolvedAction == "auto" {
				switch {
				case observation.MemberStatus == "kicked":
					resolvedAction = "unban"
				case observation.MemberStatus == "restricted" && !observation.CanSendMessages:
					resolvedAction = "unmute"
				default:
					resolvedAction = "none"
				}
			}
			if resolvedAction == "none" {
				addWarning("目标群当前没有可定向解除的 kicked/restricted 状态，未执行修复")
			} else if observation.Error != "" || !observation.BotIsAdmin {
				addWarning("目标群状态或机器人权限未确认，未执行修复")
			} else if (resolvedAction == "unban" && observation.MemberStatus != "kicked") || (resolvedAction == "unmute" && (observation.MemberStatus != "restricted" || observation.CanSendMessages)) {
				addWarning("目标状态与指定操作不匹配，未执行修复")
			} else {
				finalMember, operationErr := reconcileTarget(ctx, bot, request.ChatID, request.UserID, resolvedAction)
				if operationErr != nil {
					addWarning("定向修复失败且未标记成功: " + tgapi.SanitizeError(operationErr))
				} else if !reconciliationConverged(resolvedAction, finalMember) {
					addWarning("Telegram 未确认定向修复已收敛，未标记成功")
				} else {
					tgapi.DropEnforcementTasksForUserInChat(request.ChatID, request.UserID)
					if resolvedAction == "unban" {
						punish.ClearAutomaticBan(request.ChatID, request.UserID)
					}
					punish.ClearBanCooldown(request.UserID)
					notifyAppealSuccess(request.UserID, request.ChatID, resolvedAction)
					applied := []map[string]any{{"chatId": request.ChatID, "action": resolvedAction, "finalStatus": finalMember.Status, "scope": "targeted"}}
					result["applied"] = applied
					addWarning("本次仅处理指定群组，未对其他群执行自动解封")
				}
			}
		}
	}
	result["warnings"] = warnings
	outcome := "dry_run"
	if request.Apply {
		outcome = "no_change"
		if applied, ok := result["applied"].([]map[string]any); ok && len(applied) > 0 {
			outcome = "applied"
		}
	}
	telemetry.RecordEvent(telemetry.Event{Type: "reconciliation", ChatID: request.ChatID, UserID: request.UserID, Action: action, Outcome: outcome, Detail: "targeted_appeal_reconciliation", Actor: "control-api"})
	return result, nil
}

func reconcileTarget(ctx context.Context, bot *tgbotapi.BotAPI, chatID, userID int64, action string) (tgbotapi.ChatMember, error) {
	if err := ctx.Err(); err != nil {
		return tgbotapi.ChatMember{}, err
	}
	var operationErr error
	var member tgbotapi.ChatMember
	for cycle := 0; cycle < 2; cycle++ {
		if action == "unban" {
			operationErr = retryAppealOperation(func() error { return tgapi.UnbanUser(bot, chatID, userID) })
		} else {
			operationErr = retryAppealOperation(func() error { return tgapi.RestrictUser(bot, chatID, userID, tgapi.UnmutePermissions()) })
		}
		if operationErr == nil {
			member, operationErr = appealGetMember(bot, chatID, userID)
		}
		if operationErr == nil && reconciliationConverged(action, member) {
			return member, nil
		}
		if operationErr != nil && !tgapi.IsTransientError(operationErr) {
			return member, operationErr
		}
		if cycle == 0 {
			time.Sleep(400 * time.Millisecond)
		}
	}
	if operationErr == nil {
		return member, fmt.Errorf("telegram member state did not converge")
	}
	return member, operationErr
}
