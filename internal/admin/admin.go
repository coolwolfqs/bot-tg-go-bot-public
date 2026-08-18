package admin

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/moderation"
	"tg-go-bot/internal/tgapi"
)

// sendThenDel 发送消息并在 30 秒后自动删除
func sendThenDel(bot *tgbotapi.BotAPI, chatID int64, text string) {
	tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID, text), common.DeleteDelay)
}

// ── bot 准入控制 ──────────────────────────────────────────
//
// Telegram 可能先推送 bot 入群，再推送管理员提升事件。这里保留一个短暂
// 的待确认状态：消息立即删除，成员状态在 10 秒后重新查询；如果已经是
// 管理员则放行，否则进入持久化封禁队列。
var botAdminRecheckDelay = 10 * time.Second

var (
	botGateMu    sync.Mutex
	botGateState = map[botGateKey]*botGateEntry{}
)

type botGateKey struct {
	chatID int64
	userID int64
}

type botGateEntry struct {
	bot        *tgbotapi.BotAPI
	user       tgbotapi.User
	status     string
	generation uint64
	timer      *time.Timer
}

func isSelfBot(bot *tgbotapi.BotAPI, id int64) bool {
	return bot != nil && bot.Self.ID != 0 && id == bot.Self.ID
}

func botName(user *tgbotapi.User) string {
	if user == nil {
		return "未知 bot"
	}
	name := user.FirstName
	if user.UserName != "" {
		name = "@" + user.UserName
	}
	if name == "" {
		name = fmt.Sprintf("%d", user.ID)
	}
	return name
}

func botIsAdministrator(chatID, userID int64) bool {
	key := botGateKey{chatID: chatID, userID: userID}
	botGateMu.Lock()
	entry := botGateState[key]
	known, allowed := entry != nil, entry != nil && (entry.status == "administrator" || entry.status == "creator")
	botGateMu.Unlock()
	if known {
		return allowed
	}
	// The moderation cache is persisted across restarts and is updated by the
	// ChatMember route. Unknown remains deny-by-default for bot messages.
	if cached, ok := moderation.IsChatAdminCached(chatID, userID); ok {
		return cached
	}
	return false
}

func rememberBotStatus(bot *tgbotapi.BotAPI, chatID int64, user *tgbotapi.User, status string) {
	if bot == nil || user == nil || !user.IsBot || isSelfBot(bot, user.ID) || !common.IsManagedGroup(chatID) {
		return
	}
	key := botGateKey{chatID: chatID, userID: user.ID}
	botGateMu.Lock()
	entry := botGateState[key]
	if entry == nil {
		entry = &botGateEntry{bot: bot, user: *user}
		botGateState[key] = entry
	}
	entry.bot = bot
	entry.user = *user
	entry.status = status
	entry.generation++
	if entry.timer != nil {
		entry.timer.Stop()
		entry.timer = nil
	}
	if status == "left" || status == "kicked" || status == "administrator" || status == "creator" {
		if status == "left" || status == "kicked" {
			delete(botGateState, key)
		}
		botGateMu.Unlock()
		return
	}
	generation := entry.generation
	entry.timer = time.AfterFunc(botAdminRecheckDelay, func() {
		recheckBotMembership(key, generation)
	})
	botGateMu.Unlock()
	log.Printf("[防bot] %s(%d) 在 %s(%d) 非管理员，10 秒后复查", botName(user), user.ID, common.GetGroupName(chatID), chatID)
}

func recheckBotMembership(key botGateKey, generation uint64) {
	botGateMu.Lock()
	entry := botGateState[key]
	if entry == nil || entry.generation != generation {
		botGateMu.Unlock()
		return
	}
	bot := entry.bot
	user := entry.user
	botGateMu.Unlock()

	member, err := bot.GetChatMember(tgbotapi.GetChatMemberConfig{
		ChatConfigWithUser: tgbotapi.ChatConfigWithUser{ChatID: key.chatID, UserID: key.userID},
	})
	if err != nil {
		log.Printf("[防bot] 复查 %s(%d) 失败，10 秒后重试: %s", botName(&user), key.userID, tgapi.SanitizeError(err))
		botGateMu.Lock()
		if current := botGateState[key]; current != nil && current.generation == generation {
			current.timer = time.AfterFunc(botAdminRecheckDelay, func() {
				recheckBotMembership(key, generation)
			})
		}
		botGateMu.Unlock()
		return
	}

	status := getMemberStatus(member)
	botGateMu.Lock()
	current := botGateState[key]
	if current == nil || current.generation != generation {
		botGateMu.Unlock()
		return
	}
	current.timer = nil
	current.status = status
	if status == "administrator" || status == "creator" {
		current.generation++
		botGateMu.Unlock()
		log.Printf("[防bot] %s(%d) 复查通过：已是管理员，允许留群", botName(&user), key.userID)
		return
	}
	if status == "left" || status == "kicked" {
		delete(botGateState, key)
		botGateMu.Unlock()
		return
	}
	current.generation++
	botGateMu.Unlock()

	// Use the durable action queue: Telegram network failures are retried
	// without blocking the update worker, and a successful ban keeps the bot
	// from immediately rejoining.
	tgapi.EnqueueBan(bot, key.chatID, key.userID, "non-admin-bot")
	log.Printf("[防bot] 复查确认 %s(%d) 仍为 %s，已加入永久封禁队列 in %s(%d)", botName(&user), key.userID, status, common.GetGroupName(key.chatID), key.chatID)
}

// HandleChatMember 处理成员状态变更（进群/退群）
func HandleChatMember(bot *tgbotapi.BotAPI, cm *tgbotapi.ChatMemberUpdated) {
	if cm == nil || cm.NewChatMember.User == nil {
		return
	}
	chatID := cm.Chat.ID
	user := cm.NewChatMember.User

	// 跳过机器人自己（自己的加入是 MyChatMember 事件，走 platform 模块）
	if user.IsBot && isSelfBot(bot, user.ID) {
		return
	}

	newStatus := getMemberStatus(cm.NewChatMember)
	if user.IsBot {
		rememberBotStatus(bot, chatID, user, newStatus)
		return
	}

	oldStatus := getMemberStatus(cm.OldChatMember)

	// 有人加入
	if (oldStatus == "left" || oldStatus == "kicked") && (newStatus == "member" || newStatus == "administrator" || newStatus == "restricted") {
		onMemberJoin(bot, chatID, user)
		return
	}

	// 有人离开
	if (newStatus == "left" || newStatus == "kicked") && oldStatus != "left" && oldStatus != "kicked" {
		onMemberLeave(bot, chatID, user)
		return
	}
}

// HandleNewChatMembers is the service-message fallback for installations or
// update windows where Telegram delivers the join notice as Message rather
// than ChatMemberUpdated. It schedules the same authoritative 10-second
// membership check and never welcomes a bot.
func HandleNewChatMembers(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	if msg == nil || msg.Chat == nil || !common.IsManagedGroup(msg.Chat.ID) {
		return
	}
	for i := range msg.NewChatMembers {
		user := &msg.NewChatMembers[i]
		if user.IsBot && !isSelfBot(bot, user.ID) {
			rememberBotStatus(bot, msg.Chat.ID, user, "member")
		}
	}
}

// HandleBotMessage deletes messages from bots that are not currently known as
// administrators. It runs before commands, locks, flood control and AI review
// so bot spam cannot enter any downstream path.
func HandleBotMessage(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) bool {
	if msg == nil || msg.Chat == nil || !isGroup(msg.Chat) || !common.IsManagedGroup(msg.Chat.ID) ||
		msg.From == nil || !msg.From.IsBot || isSelfBot(bot, msg.From.ID) {
		return false
	}
	if len(msg.NewChatMembers) > 0 {
		// A bot can be the actor that adds another bot. Preserve the join
		// fallback even though this service message is itself guarded below.
		HandleNewChatMembers(bot, msg)
	}
	if botIsAdministrator(msg.Chat.ID, msg.From.ID) {
		return false
	}

	tgapi.EnqueueDelete(bot, msg.Chat.ID, msg.MessageID, tgapi.DeleteReasonModeration)
	if !botGateTracked(msg.Chat.ID, msg.From.ID) {
		// A missed/replayed member event should still converge to a ban after the
		// message is removed. The first message is denied immediately; status is
		// rechecked asynchronously and admin bots are then admitted.
		rememberBotStatus(bot, msg.Chat.ID, msg.From, "member")
	}
	log.Printf("[防bot] 已直接删除非管理员 bot %s(%d) 的消息 %d in %s(%d)", botName(msg.From), msg.From.ID, msg.MessageID, common.GetGroupName(msg.Chat.ID), msg.Chat.ID)
	return true
}

func botGateTracked(chatID, userID int64) bool {
	botGateMu.Lock()
	_, ok := botGateState[botGateKey{chatID: chatID, userID: userID}]
	botGateMu.Unlock()
	return ok
}

// ResetBotGateForTest stops pending timers and restores process-local state.
func ResetBotGateForTest() {
	botGateMu.Lock()
	for key, entry := range botGateState {
		if entry.timer != nil {
			entry.timer.Stop()
		}
		delete(botGateState, key)
	}
	botGateMu.Unlock()
}

func getMemberStatus(m tgbotapi.ChatMember) string {
	switch m.Status {
	case "creator":
		return "creator"
	case "administrator":
		return "administrator"
	case "restricted":
		return "restricted"
	case "member":
		return "member"
	default:
		return "left"
	}
}

func onMemberJoin(bot *tgbotapi.BotAPI, chatID int64, user *tgbotapi.User) {
	cfg := GetWelcome(chatID)
	if !cfg.Enabled {
		return
	}

	name := userDisplayName(user)

	// 验证开启时先只发验证码；欢迎内容在验证码回调通过后由
	// HandleCaptchaCallback 发送。关闭验证时保持原有的立即欢迎行为。
	if GetCaptcha(chatID).Enabled {
		startCaptcha(bot, chatID, user.ID, name)
		return
	}
	sendWelcome(bot, chatID, user.ID, name)
}

func userDisplayName(user *tgbotapi.User) string {
	if user == nil {
		return ""
	}
	if user.UserName != "" {
		return "@" + user.UserName
	}
	return user.FirstName
}

func sendWelcome(bot *tgbotapi.BotAPI, chatID, userID int64, name string) {
	cfg := GetWelcome(chatID)
	if !cfg.Enabled {
		return
	}
	text := strings.ReplaceAll(cfg.Text, "{name}", name)
	text = strings.ReplaceAll(text, "{id}", fmt.Sprintf("%d", userID))
	// {groups} 占位符：渲染为城市群跳转按钮（文字提示 + InlineKeyboard）
	text = strings.ReplaceAll(text, "{groups}", "点击下方按钮加入其他城市群 👇")

	msg := tgbotapi.NewMessage(chatID, text)
	msg.ParseMode = "Markdown"
	msg.ReplyMarkup = cityGroupKeyboard()
	tgapi.SendWithAutoDelete(bot, msg, common.DeleteDelay)

	log.Printf("[欢迎] %s(%d) -> %s(%d)", name, userID, common.GetGroupName(chatID), chatID)
}

func onMemberLeave(bot *tgbotapi.BotAPI, chatID int64, user *tgbotapi.User) {
	// 欢送消息
	sendGoodbye(bot, chatID, user)
}

// HandleAdminCommand 处理管理员群管理命令
// 返回 true 表示已处理
func HandleAdminCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) bool {
	if !msg.Chat.IsGroup() && !msg.Chat.IsSuperGroup() {
		return false
	}

	text := strings.TrimSpace(msg.Text)
	if text == "" || text[0] != '/' {
		return false
	}

	parts := strings.Fields(text)
	cmd := strings.ToLower(parts[0])
	cmd = strings.Split(cmd, "@")[0]

	chatID := msg.Chat.ID
	userID := msg.From.ID

	// 检查是否为管理员
	isAdmin := isUserAdmin(bot, chatID, userID)

	if !isAdmin {
		// 白名单：无需管理员权限的公开命令
		// 其余所有命令默认要求管理员，防止新增命令漏配权限
		publicCmds := map[string]bool{
			"/report":      true, // 举报（任何成员）
			"/chat":        true, // Agent 对话（由独立 Agent 模块继续处理）
			"/ask":         true,
			"/agent":       true,
			"/new":         true,
			"/rules":       true, // 查看群规
			"/listfilters": true, // 查看过滤词
			"/info":        true, // 查看成员信息
			"/whois":       true, // 查看成员信息
			"/stats":       true, // 查看统计
			"/config":      true, // 查看群配置
			"/help":        true, // 帮助
			"/id":          true, // 查看 ID
			"/modstatus":   true, // 查看审核状态
			"/note":        true, // 给成员备注（只读/记录，无破坏性）
		}
		if !publicCmds[cmd] {
			sendThenDel(bot, chatID, "❌ 仅管理员可使用此命令")
			return true
		}
	}

	switch cmd {
	case "/ban":
		return cmdBan(bot, msg, parts, chatID, userID)
	case "/kick":
		return cmdKick(bot, msg, parts, chatID, userID)
	case "/mute":
		return cmdMuteDuration(bot, msg, parts, chatID, userID)
	case "/unmute":
		return cmdUnmute(bot, msg, chatID)
	case "/unban":
		return cmdUnban(bot, msg, parts, chatID)
	case "/del":
		return cmdDel(bot, msg, chatID)
	case "/purge":
		return cmdPurge(bot, msg, parts, chatID)
	case "/pin":
		return cmdPin(bot, msg, chatID)
	case "/unpin":
		return cmdUnpin(bot, chatID)
	case "/warn":
		return cmdWarn(bot, msg, parts, chatID, userID)
	case "/warns":
		return cmdWarns(bot, msg, chatID)
	case "/delwarn":
		return cmdDelWarn(bot, msg, parts, chatID)
	case "/clearwarns":
		return cmdClearWarns(bot, msg, parts, chatID, userID)
	case "/welcome":
		return cmdWelcomeStatus(bot, chatID)
	case "/welcomeon":
		return cmdWelcomeOnOff(bot, chatID, true)
	case "/welcomeoff":
		return cmdWelcomeOnOff(bot, chatID, false)
	case "/setwelcome":
		return cmdSetWelcome(bot, msg, parts, chatID)
	case "/goodbye":
		return cmdGoodbyeStatus(bot, chatID)
	case "/goodbyeon":
		return cmdGoodbyeOnOff(bot, chatID, true)
	case "/goodbyeoff":
		return cmdGoodbyeOnOff(bot, chatID, false)
	case "/setgoodbye":
		return cmdSetGoodbye(bot, msg, parts, chatID)
	case "/lock", "/unlock":
		return handleLockCmd(bot, msg, parts, chatID)
	case "/addfilter":
		return cmdAddFilter(bot, msg, parts, chatID)
	case "/delfilter":
		return cmdDelFilter(bot, msg, parts, chatID)
	case "/listfilters":
		return cmdListFilters(bot, chatID)
	case "/rules":
		return cmdRules(bot, chatID)
	case "/setrules":
		return cmdSetRules(bot, msg, parts, chatID)
	case "/info", "/whois":
		return cmdInfo(bot, msg, chatID)
	case "/antiflood":
		return cmdAntiflood(bot, msg, parts, chatID)
	case "/captcha":
		return cmdCaptcha(bot, msg, parts, chatID)
	case "/stats":
		return cmdStats(bot, chatID)
	case "/config":
		return cmdConfig(bot, chatID)
	case "/report":
		return cmdReport(bot, msg, chatID)
	case "/settitle":
		return cmdSetTitle(bot, msg, parts, chatID)
	case "/invite":
		return cmdInvite(bot, chatID)
	case "/note":
		return cmdNote(bot, msg, parts, chatID)
	}

	return false
}

func isUserAdmin(bot *tgbotapi.BotAPI, chatID, userID int64) bool {
	member, err := bot.GetChatMember(
		tgbotapi.GetChatMemberConfig{
			ChatConfigWithUser: tgbotapi.ChatConfigWithUser{
				ChatID: chatID,
				UserID: userID,
			},
		},
	)
	if err != nil {
		return false
	}
	return member.Status == "creator" || member.Status == "administrator"
}

// getTargetUser 从命令参数或回复消息中提取目标用户
func getTargetUser(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string) *tgbotapi.User {
	// 优先取回复消息
	if msg.ReplyToMessage != nil && msg.ReplyToMessage.From != nil {
		return msg.ReplyToMessage.From
	}

	// 从 @mention 或 ID 解析
	if len(parts) >= 2 {
		mention := strings.TrimPrefix(parts[1], "@")
		// Try to find user from entities
		if msg.Entities != nil {
			for _, e := range msg.Entities {
				if e.Type == "mention" || e.Type == "text_mention" {
					offset := e.Offset
					length := e.Length
					if offset < len(msg.Text) && offset+length <= len(msg.Text) {
						entityText := msg.Text[offset : offset+length]
						entityText = strings.TrimPrefix(entityText, "@")
						if entityText == mention {
							if e.User != nil {
								return e.User
							}
						}
					}
				}
			}
		}
		// Fallback: return minimal user placeholder
		return &tgbotapi.User{ID: 0, FirstName: mention}
	}

	return nil
}

func getReason(parts []string, skip int) string {
	if len(parts) > skip {
		return strings.Join(parts[skip:], " ")
	}
	return "未提供原因"
}

// 提取命令参数中的理由（从第二个参数开始都是理由，或者从第3个开始）
func getArgsAndReason(parts []string, minArgs int) (target, reason string, ok bool) {
	if len(parts) < minArgs+1 {
		return "", "", false
	}
	target = parts[1]
	if len(parts) > minArgs {
		reason = strings.Join(parts[minArgs:], " ")
	} else {
		reason = "未提供原因"
	}
	return target, reason, true
}

// cityGroupKeyboard 城市群跳转按钮键盘（第一行 2 个：搜索索引+中国；其余每行 4 列）
func cityGroupKeyboard() *tgbotapi.InlineKeyboardMarkup {
	groups := common.CityGroups
	var rows [][]tgbotapi.InlineKeyboardButton

	btn := func(g common.CityGroup) tgbotapi.InlineKeyboardButton {
		return tgbotapi.NewInlineKeyboardButtonURL(g.Icon+" "+g.City, "https://t.me/"+g.Username)
	}

	// 第一行：搜索索引 + 中国
	if len(groups) >= 2 {
		rows = append(rows, []tgbotapi.InlineKeyboardButton{btn(groups[0]), btn(groups[1])})
		groups = groups[2:]
	}

	// 其余：每行 4 列
	for i := 0; i < len(groups); i += 4 {
		var row []tgbotapi.InlineKeyboardButton
		for j := 0; j < 4 && i+j < len(groups); j++ {
			row = append(row, btn(groups[i+j]))
		}
		rows = append(rows, row)
	}
	return &tgbotapi.InlineKeyboardMarkup{InlineKeyboard: rows}
}
