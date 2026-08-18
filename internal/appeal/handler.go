package appeal

import (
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

// ── 解封执行队列（08-06：FIFO 排队 + 并发/速率限制，防滥用防攻击） ──
// 并发限制若用「超时拒绝」会误伤正常解禁（用户等 15 秒被拒）——改为有界 FIFO 队列：
//   - 排队等待：队列未满不拒绝，按顺序执行，无超时踢出；
//   - worker 池限并发：maxAppealWorkers 个（按 Telegram API ban/unban 限流与 bot 性能评估）；
//   - 全局速率限制：maxAppealPerMin/分钟，超限自节流（不拒绝，排队用户最终都被处理）；
//   - 队列满（被攻击/突发）：提示稍后重试，拒绝新请求（攻击面有界）。
const (
	maxAppealWorkers  = 3   // 并发解封 worker
	appealQueueSize   = 100 // 排队上限；满则提示稍后重试
	maxAppealPerMin   = 20  // 全局速率：每分钟最多执行 20 次解封（防攻击）
	maxAttemptsPerDay = 5   // 单用户每日申诉尝试上限（防自动化解禁）
	attemptWindow     = 24 * time.Hour
)

type appealExecTask struct {
	bot           *tgbotapi.BotAPI
	chatID        int64 // 私聊会话（回复用户）
	userID        int64
	action        string // unban / unmute
	actionLabel   string
	userDisplay   string
	targetCID     int64
	targetName    string
	progressMsgID int
}

var (
	appealExecCh   = make(chan *appealExecTask, appealQueueSize)
	appealExecOnce sync.Once
)

// 全局速率滑动窗口（最近执行时间戳）
var (
	appealRateMu    sync.Mutex
	appealRateTimes []int64
)

// 单用户每日尝试计数（内存态，24h 窗口；重启由操作者控制，攻击者无法触发）
var (
	attemptMu sync.Mutex
	attemptTs = map[int64][]int64{}
)

// startAppealWorkers 启动解封执行池（懒加载，进程生命周期一次）
func startAppealWorkers() {
	appealExecOnce.Do(func() {
		for i := 0; i < maxAppealWorkers; i++ {
			go appealWorker()
		}
		log.Printf("[申诉] 解封执行池已启动: %d 并发, 队列上限 %d", maxAppealWorkers, appealQueueSize)
	})
}

func appealWorker() {
	for task := range appealExecCh {
		// Recover per task so one malformed state or unexpected Telegram
		// response cannot permanently remove a worker from the pool.
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[申诉] task panic 已恢复: %v", r)
				}
			}()
			waitAppealRateSlot() // 全局速率自节流
			executeAppeal(task)
		}()
	}
}

// waitAppealRateSlot 全局速率：滑动窗口（60 秒）内超过上限则等待最旧记录过期
func waitAppealRateSlot() {
	for {
		now := time.Now().Unix()
		appealRateMu.Lock()
		cutoff := now - 60
		kept := appealRateTimes[:0]
		for _, ts := range appealRateTimes {
			if ts > cutoff {
				kept = append(kept, ts)
			}
		}
		appealRateTimes = kept
		if len(appealRateTimes) < maxAppealPerMin {
			appealRateTimes = append(appealRateTimes, now)
			appealRateMu.Unlock()
			return
		}
		oldest := appealRateTimes[0]
		appealRateMu.Unlock()
		time.Sleep(time.Duration(oldest+60-now) * time.Second) // 等待最旧记录过期
	}
}

// allowAppealAttempt 单用户每日尝试次数限制（24h 窗口内 maxAttemptsPerDay 次）
func allowAppealAttempt(userID int64) bool {
	now := time.Now().Unix()
	cutoff := now - int64(attemptWindow/time.Second)
	attemptMu.Lock()
	defer attemptMu.Unlock()
	kept := attemptTs[userID][:0]
	for _, ts := range attemptTs[userID] {
		if ts > cutoff {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= maxAttemptsPerDay {
		attemptTs[userID] = kept
		return false
	}
	attemptTs[userID] = append(kept, now)
	return true
}

var (
	appealsMu sync.RWMutex
	appeals   = make(map[int64]*common.UserAppeal) // user_id -> state
)

// StateDB 操作用于 handler 访问
func getAppeal(userID int64) *common.UserAppeal {
	loadAppealStates() // 08-06 首次访问恢复持久化会话（跨重启）
	appealsMu.RLock()
	defer appealsMu.RUnlock()
	if a, ok := appeals[userID]; ok {
		return a
	}
	return nil
}

func setAppeal(userID int64, a *common.UserAppeal) {
	appealsMu.Lock()
	appeals[userID] = a
	appealsMu.Unlock()
	persistAppeals() // 08-06 落盘，重启不丢
}

func clearAppeal(userID int64) {
	appealsMu.Lock()
	delete(appeals, userID)
	appealsMu.Unlock()
	persistAppeals() // 08-06 落盘
}

// ── 处理私聊消息 ──────────────────────────────────────────

// HandlePrivateMessage 处理用户私聊消息（/start 等）
func HandlePrivateMessage(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) bool {
	if msg == nil || msg.From == nil || msg.Chat == nil {
		return false
	}
	userID := msg.From.ID
	chatID := msg.Chat.ID
	text := strings.TrimSpace(msg.Text)

	// 转发即删：用户转发残留消息（bot 消息/系统消息）→ 删除原消息
	// 利用 forward_from_message_id 定位原始消息（Telegram API 无法枚举历史消息）
	if msg.ForwardFromMessageID > 0 && msg.ForwardFromChat != nil {
		handleForwardDelete(bot, chatID, msg.ForwardFromChat.ID, msg.ForwardFromMessageID)
		return true
	}

	parts := strings.Fields(text)
	command := ""
	if len(parts) > 0 {
		command = strings.ToLower(strings.Split(parts[0], "@")[0])
	}

	switch command {
	case "/start":
		log.Printf("[申诉] 收到 /start: user=%d chat=%d", userID, chatID)
		handleStart(bot, chatID, userID, msg.From.FirstName)
		return true
	case "/help":
		handleHelp(bot, chatID)
		return true
	case "/cancel":
		clearAppeal(userID)
		tgapi.SafeSend(bot, tgbotapi.NewMessage(chatID, "👋 已取消当前操作。需要帮助随时 /help"))
		return true
	default:
		// 交给 Agent 或其他独立模块；申诉状态只由显式命令推进。
		return false
	}
}

// handleForwardDelete 转发即删：删除被转发的残留消息
func handleForwardDelete(bot *tgbotapi.BotAPI, chatID int64, origChatID int64, origMsgID int) {
	del := tgbotapi.NewDeleteMessage(origChatID, origMsgID)
	if _, err := bot.Request(del); err == nil {
		tgapi.SafeSend(bot, tgbotapi.NewMessage(chatID, "✅ 已清理该残留消息。"))
		log.Printf("[转发即删] 已删除 %d 群的残留消息 %d", origChatID, origMsgID)
	} else {
		tgapi.SafeSend(bot, tgbotapi.NewMessage(chatID, "❌ 无法删除该消息（可能已过期、无权限，或不是可删除类型）。"))
		log.Printf("[转发即删] 删除失败 %d:%d: %s", origChatID, origMsgID, tgapi.SanitizeError(err))
	}
}

// handleHelp 输出私聊帮助信息
func handleHelp(bot *tgbotapi.BotAPI, chatID int64) {
	groups := common.GetConfig()
	var gl string
	if groups != nil && len(groups.ManagedGroups) > 0 {
		for _, g := range groups.ManagedGroups {
			gl += fmt.Sprintf("  • %s\n", g.Name)
		}
	}

	helpText := fmt.Sprintf(
		"🤖 **解封申诉机器人**\n\n"+
			"管理以下群组：\n%s\n\n"+
			"**可用命令：**\n"+
			"/start — 开始解封/解禁申诉\n"+
			"/cancel — 取消当前操作\n"+
			"/help — 显示此帮助\n\n"+
			"被禁言/封禁的用户可以在这里申诉，选择群组后确认身份即可解除。",
		gl,
	)

	msg := tgbotapi.NewMessage(chatID, helpText)
	msg.ParseMode = "Markdown"
	tgapi.SafeSend(bot, msg)
}

// ── 处理回调查询 ──────────────────────────────────────────

// HandleCallback 处理所有申诉相关的回调查询
// 返回 true 表示已处理，false 表示不是本模块的回调
func HandleCallback(bot *tgbotapi.BotAPI, cq *tgbotapi.CallbackQuery) bool {
	if cq == nil {
		return false
	}
	if cq.From == nil || cq.Message == nil || cq.Message.Chat == nil {
		tgapi.SafeAnswerCallback(bot, cq.ID, "操作已失效")
		log.Printf("[申诉] 忽略不完整回调: callback=%s data=%s", cq.ID, cq.Data)
		return true
	}
	userID := cq.From.ID
	chatID := cq.Message.Chat.ID
	data := cq.Data

	// 投票回调由 moderation 模块负责；不要在通用申诉入口提前应答，
	// 否则同一个 callback_query_id 可能被两个模块重复 answer。
	if strings.HasPrefix(data, "vote_") {
		return false
	}

	// 应答回调（防止按钮转圈）
	tgapi.SafeAnswerCallback(bot, cq.ID, "")

	// 获取当前用户状态
	state := getAppeal(userID)

	// 取消操作（在任何步骤都有效）
	if data == "cancel" {
		clearAppeal(userID)
		editMsg := tgbotapi.NewEditMessageText(chatID, cq.Message.MessageID, "❌ 已取消。需要帮助随时 /start")
		tgapi.SafeSend(bot, editMsg)
		return true
	}

	// 根据当前状态路由
	switch {
	case strings.HasPrefix(data, "act_"):
		handleActionSelect(bot, cq, chatID, userID, data)

	case strings.HasPrefix(data, "g_"):
		handleGroupSelect(bot, cq, chatID, userID, data)

	case data == "yes" || data == "no":
		// 状态检查
		if state == nil || state.State != common.StateConfirm {
			editMsg := tgbotapi.NewEditMessageText(chatID, cq.Message.MessageID, "⏰ 对话已过期，请重新发送 /start")
			tgapi.SafeSend(bot, editMsg)
			return true
		}
		if data == "yes" {
			handleConfirm(bot, cq, chatID, userID, state)
		} else {
			clearAppeal(userID)
			editMsg := tgbotapi.NewEditMessageText(chatID, cq.Message.MessageID, "❌ 已取消")
			tgapi.SafeSend(bot, editMsg)
		}

	default:
		// 未知/过期回调
		editMsg := tgbotapi.NewEditMessageText(chatID, cq.Message.MessageID, "⏰ 对话已过期，请重新发送 /start")
		tgapi.SafeSend(bot, editMsg)
		return true
	}

	return true
}

// ── 子流程 ────────────────────────────────────────────────

func handleStart(bot *tgbotapi.BotAPI, chatID int64, userID int64, firstName string) {
	if len(common.GetManagedGroupIDs()) == 0 {
		msg := tgbotapi.NewMessage(chatID, "❌ 机器人尚未配置托管群组。\n请联系管理员设置。")
		tgapi.SafeSend(bot, msg)
		return
	}

	setAppeal(userID, &common.UserAppeal{State: common.StateAction})

	txt := fmt.Sprintf("你好 %s！👋\n请选择你要申诉的操作：", firstName)
	msg := tgbotapi.NewMessage(chatID, txt)
	msg.ReplyMarkup = ActionKeyboard()
	tgapi.SafeSend(bot, msg)
}

func handleActionSelect(bot *tgbotapi.BotAPI, cq *tgbotapi.CallbackQuery, chatID int64, userID int64, data string) {
	action := strings.TrimPrefix(data, "act_")
	if action != "unmute" && action != "unban" {
		return
	}

	label := "解除禁言"
	if action == "unban" {
		label = "解封"
	}

	setAppeal(userID, &common.UserAppeal{
		State:  common.StateGroup,
		Action: action,
	})

	txt := fmt.Sprintf("📋 你选择了「%s」\n请选择你被限制的群组：", label)
	editMsg := tgbotapi.NewEditMessageText(chatID, cq.Message.MessageID, txt)
	kb := GroupKeyboard()
	editMsg.ReplyMarkup = &kb
	tgapi.SafeSend(bot, editMsg)
}

func handleGroupSelect(bot *tgbotapi.BotAPI, cq *tgbotapi.CallbackQuery, chatID int64, userID int64, data string) {
	cidStr := strings.TrimPrefix(data, "g_")
	cid, err := ParseCID(cidStr)
	if err != nil {
		editMsg := tgbotapi.NewEditMessageText(chatID, cq.Message.MessageID, "⏰ 群组选择已失效，请重新发送 /start")
		if _, editErr := bot.Request(editMsg); editErr != nil {
			log.Printf("[申诉] 更新群组选择失败: %s", tgapi.SanitizeError(editErr))
		}
		log.Printf("[申诉] 非法群组回调: user=%d data=%s", userID, data)
		return
	}

	state := getAppeal(userID)
	if state == nil {
		// 08-06 修复：状态丢失（bot 重启/会话过期）时明确提示，不再静默卡住
		editMsg := tgbotapi.NewEditMessageText(chatID, cq.Message.MessageID,
			"⏰ 会话已过期（可能是机器人重启导致）。\n请重新发送 /start 开始申诉。")
		tgapi.SafeSend(bot, editMsg)
		return
	}

	state.State = common.StateConfirm
	state.TargetCID = cid
	state.TargetName = common.GetGroupName(cid)
	setAppeal(userID, state)

	display := cq.From.FirstName + " " + cq.From.LastName
	if cq.From.UserName != "" {
		display += fmt.Sprintf(" (@%s)", cq.From.UserName)
	}

	actionLabel := "解除禁言"
	if state.Action == "unban" {
		actionLabel = "解封"
	}

	txt := fmt.Sprintf(
		"📋 **请确认**\n\n"+
			"操作: %s\n"+
			"群组: %s\n"+
			"你的账号: %s\n"+
			"你的 ID: `%d`\n\n"+
			"确认是你本人吗？",
		actionLabel, state.TargetName, display, userID,
	)

	editMsg := tgbotapi.NewEditMessageText(chatID, cq.Message.MessageID, txt)
	editMsg.ParseMode = "Markdown"
	kb := ConfirmKeyboard()
	editMsg.ReplyMarkup = &kb
	tgapi.SafeSend(bot, editMsg)
}

func handleConfirm(bot *tgbotapi.BotAPI, cq *tgbotapi.CallbackQuery, chatID int64, userID int64, state *common.UserAppeal) {
	clearAppeal(userID)

	targetCID := state.TargetCID
	targetName := state.TargetName
	action := state.Action
	actionLabel := "解封"
	if action == "unmute" {
		actionLabel = "解除禁言"
	}
	appealPolicy := common.GetEffectiveSettings(targetCID).Appeal
	if (action == "unban" && !appealPolicy.AutoUnban) || (action == "unmute" && !appealPolicy.AutoUnmute) {
		tgapi.SafeSend(bot, tgbotapi.NewMessage(chatID, "❌ 该群已关闭此类自动处理，请联系群管理员人工处理。"))
		return
	}
	if GetAppealCount(userID) >= appealPolicy.MaxSuccessCount {
		tgapi.SafeSend(bot, tgbotapi.NewMessage(chatID, fmt.Sprintf("❌ 你已达到该群自动处理上限（%d 次），请联系管理员。", appealPolicy.MaxSuccessCount)))
		return
	}

	userDisplay := cq.From.FirstName
	if cq.From.UserName != "" {
		userDisplay += " (@" + cq.From.UserName + ")"
	}

	// ── 防滥用快速检查（无 API 调用，确认时即时反馈） ──
	if denyMsg, ok := preAppealCheck(userID); !ok {
		tgapi.SafeSend(bot, tgbotapi.NewMessage(chatID, denyMsg))
		log.Printf("[申诉] 拒绝申诉: user=%d target=%s | %s", userID, targetName, denyMsg)
		return
	}

	// 发送处理中提示
	progress := tgbotapi.NewMessage(chatID, "⏳ 正在处理，请稍候...")
	progressMsg := tgapi.SafeSend(bot, progress)
	if progressMsg == nil {
		log.Printf("[申诉] 处理中提示发送失败: user=%d target=%d", userID, targetCID)
		return
	}

	// ── 入队执行（08-06：FIFO 排队，无超时踢出；队列满=被攻击/突发才拒绝） ──
	startAppealWorkers()
	task := &appealExecTask{
		bot: bot, chatID: chatID, userID: userID,
		action: action, actionLabel: actionLabel, userDisplay: userDisplay,
		targetCID: targetCID, targetName: targetName,
		progressMsgID: progressMsg.MessageID,
	}
	select {
	case appealExecCh <- task:
		log.Printf("[申诉] %s入队: %s(%d) in %s(%d)", actionLabel, cq.From.FirstName, userID, targetName, targetCID)
	default:
		// 队列满：解封申请过多（攻击/突发）→ 拒绝并提示
		delProgress := tgbotapi.NewDeleteMessage(chatID, progressMsg.MessageID)
		bot.Request(delProgress)
		tgapi.SafeSend(bot, tgbotapi.NewMessage(chatID, "⏳ 当前解封申请过多，系统繁忙。\n请稍后重试，或联系群管理员处理。"))
		log.Printf("[申诉] 队列满拒绝: user=%d target=%s", userID, targetName)
	}
}

// preAppealCheck 申诉入队前的防滥用三重检查（纯逻辑，无网络，便于单测）。
// 返回 (拒绝消息, 是否放行)：
//  1. 累计解封次数（持久化）超过 MaxAppealCount → 转人工；
//  2. 封禁冷却中（punish.RecordBan 30 分钟，08-06 防封了秒解；R38 归一到 punish 域）；
//  3. 单用户每日尝试上限 maxAttemptsPerDay（防自动化解禁刷尝试）。
func preAppealCheck(userID int64) (string, bool) {
	if appealCount := GetAppealCount(userID); appealCount >= MaxAppealCount {
		return fmt.Sprintf("❌ 你已累计解封 %d 次。\n为避免滥用，后续解封请联系群管理员处理。", appealCount), false
	}
	if rem := punish.BanCooldownRemaining(userID); rem > 0 {
		minutes := int(rem.Minutes()) + 1
		return fmt.Sprintf("❌ 你刚被封禁，约 %d 分钟后才可自动解封。\n如需立即处理，请联系群管理员。", minutes), false
	}
	if !allowAppealAttempt(userID) {
		return fmt.Sprintf("❌ 你今日尝试解封已达 %d 次上限。\n请联系群管理员处理，或明天再试。", maxAttemptsPerDay), false
	}
	return "", true
}

// executeAppeal 执行解封/解禁（在 worker 池中运行，受全局速率限制保护）
func executeAppeal(task *appealExecTask) {
	bot := task.bot
	chatID := task.chatID
	userID := task.userID
	action := task.action
	actionLabel := task.actionLabel
	targetCID := task.targetCID
	targetName := task.targetName
	started := time.Now()
	outcome := "failure"
	defer func() {
		telemetry.RecordEvent(telemetry.Event{Type: "appeal", ChatID: targetCID, UserID: userID, Action: action, Outcome: outcome, Duration: time.Since(started).Milliseconds(), Detail: targetName})
	}()

	// ── 前置检查（只读 API 调用，在队列内执行避免攻击时打爆 API） ──

	// 1. 检查机器人权限
	botMe, err := bot.GetMe()
	if err == nil {
		botMember, err := bot.GetChatMember(
			tgbotapi.GetChatMemberConfig{
				ChatConfigWithUser: tgbotapi.ChatConfigWithUser{
					ChatID: targetCID,
					UserID: botMe.ID,
				},
			},
		)
		if err != nil || (botMember.Status != "creator" && botMember.Status != "administrator") {
			delProgress := tgbotapi.NewDeleteMessage(chatID, task.progressMsgID)
			bot.Request(delProgress)
			tgapi.SafeSend(bot, tgbotapi.NewMessage(chatID,
				fmt.Sprintf("❌ %s失败：机器人在「%s」不是管理员。\n请联系该群管理员设置。", actionLabel, targetName)))
			return
		}
	}

	// 2. 检查用户在目标群的状态
	member, err := bot.GetChatMember(
		tgbotapi.GetChatMemberConfig{
			ChatConfigWithUser: tgbotapi.ChatConfigWithUser{
				ChatID: targetCID,
				UserID: userID,
			},
		},
	)
	if err != nil {
		delProgress := tgbotapi.NewDeleteMessage(chatID, task.progressMsgID)
		bot.Request(delProgress)
		errStr := strings.ToLower(err.Error())
		if strings.Contains(errStr, "member not found") || strings.Contains(errStr, "user not found") || strings.Contains(errStr, "participant") {
			tgapi.SafeSend(bot, tgbotapi.NewMessage(chatID,
				fmt.Sprintf("❌ 你在「%s」中没有受限制的记录。\n你不在该群中或从未加入过该群。", targetName)))
			return
		}
		tgapi.SafeSend(bot, tgbotapi.NewMessage(chatID, fmt.Sprintf("❌ 查询群状态失败: %v", err)))
		return
	}

	// 3. 根据操作类型做具体检查
	if action == "unmute" {
		if member.Status != "restricted" {
			delProgress := tgbotapi.NewDeleteMessage(chatID, task.progressMsgID)
			bot.Request(delProgress)
			tgapi.SafeSend(bot, tgbotapi.NewMessage(chatID,
				fmt.Sprintf("❌ 你在「%s」未被禁言 (当前: %s)\n如需要解封请重新选择「解封」。", targetName, member.Status)))
			return
		}
	} else { // unban
		if member.Status == "member" {
			delProgress := tgbotapi.NewDeleteMessage(chatID, task.progressMsgID)
			bot.Request(delProgress)
			tgapi.SafeSend(bot, tgbotapi.NewMessage(chatID,
				fmt.Sprintf("❌ 你在「%s」未被封禁（当前是普通成员）", targetName)))
			return
		}
		if member.Status == "creator" || member.Status == "administrator" {
			delProgress := tgbotapi.NewDeleteMessage(chatID, task.progressMsgID)
			bot.Request(delProgress)
			tgapi.SafeSend(bot, tgbotapi.NewMessage(chatID,
				fmt.Sprintf("❌ 你是「%s」的%s，不需要解封。", targetName, member.Status)))
			return
		}
	}

	// ── 执行 ──
	if action == "unban" {
		err = tgapi.UnbanUser(bot, targetCID, userID)
	} else {
		err = tgapi.RestrictUser(bot, targetCID, userID, tgapi.UnmutePermissions())
	}

	// 删除进度提示
	delProgress := tgbotapi.NewDeleteMessage(chatID, task.progressMsgID)
	bot.Request(delProgress)

	if err != nil {
		errMsg := friendlyError(err, action, targetName)
		tgapi.SafeSend(bot, tgbotapi.NewMessage(chatID, errMsg))
		return
	}
	outcome = "success"

	// 私聊成功通知（含剩余解封次数提示）
	newCount := IncAppealCount(userID)
	remaining := MaxAppealCount - newCount
	if remaining < 0 {
		remaining = 0
	}
	successTxt := fmt.Sprintf("✅ **%s成功！**\n\n你在「%s」的%s已解除。\n\n⚠️ 请遵守群规，避免再次被管理处罚。\n\n已解封 %d/%d 次，剩余 %d 次。",
		actionLabel, targetName, map[string]string{"unban": "封禁", "unmute": "禁言"}[action], newCount, MaxAppealCount, remaining)
	successMsg := tgbotapi.NewMessage(chatID, successTxt)
	successMsg.ParseMode = "Markdown"
	tgapi.SafeSend(bot, successMsg)

	// 群内公告（自动删除）
	notifyTxt := fmt.Sprintf(
		"🔈 %s 已%s，请大家监督其发言。",
		task.userDisplay, map[string]string{"unban": "解封", "unmute": "解除禁言"}[action],
	)
	notifyMsg := tgbotapi.NewMessage(targetCID, notifyTxt)
	notifyMsg.ParseMode = "Markdown"
	tgapi.SendWithAutoDelete(bot, notifyMsg, common.DeleteDelay)

	log.Printf("[申诉] %s: %s(%d) in %s(%d)", actionLabel, task.userDisplay, userID, targetName, targetCID)
}

// friendlyError 返回友好的中文错误信息
func friendlyError(err error, action string, groupName string) string {
	errStr := strings.ToLower(err.Error())

	actionLabel := "解封"
	if action == "unmute" {
		actionLabel = "解除禁言"
	}

	switch {
	case strings.Contains(errStr, "user not found") || strings.Contains(errStr, "user not participant"):
		return fmt.Sprintf("❌ %s失败：您在「%s」中未被限制，或不在该群中。", actionLabel, groupName)
	case strings.Contains(errStr, "user is an administrator"):
		return fmt.Sprintf("❌ %s失败：您是「%s」的管理员，无法限制管理员。", actionLabel, groupName)
	case strings.Contains(errStr, "can't remove chat owner"):
		return fmt.Sprintf("❌ %s失败：您是「%s」的群主，无法限制群主。", actionLabel, groupName)
	case strings.Contains(errStr, "not enough rights") || strings.Contains(errStr, "need administrator rights"):
		return fmt.Sprintf("❌ %s失败：机器人在「%s」权限不足，请联系群管理员。", actionLabel, groupName)
	case strings.Contains(errStr, "chat not found"):
		return fmt.Sprintf("❌ %s失败：无法找到群组「%s」，请确认机器人已在群中。", actionLabel, groupName)
	case strings.Contains(errStr, "too many requests"):
		return "❌ 操作过于频繁，请稍后再试。"
	default:
		return fmt.Sprintf("❌ %s失败: %s", actionLabel, err)
	}
}
