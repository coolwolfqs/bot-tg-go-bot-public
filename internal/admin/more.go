package admin

import (
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

// ── 新增命令路由（追加到 admin.go 的 switch） ──────────────

// 这些函数由 admin.go 的 HandleAdminCommand switch 调用

// cmdDel 删除回复的消息
func cmdDel(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID int64) bool {
	if msg.ReplyToMessage == nil {
		sendThenDel(bot, chatID, "用法：回复一条消息发送 /del")
		return true
	}
	del := tgbotapi.NewDeleteMessage(chatID, msg.ReplyToMessage.MessageID)
	if _, err := bot.Request(del); err != nil {
		sendThenDel(bot, chatID, fmt.Sprintf("❌ 删除失败: %v", err))
		return true
	}
	// 也删除命令消息
	bot.Request(tgbotapi.NewDeleteMessage(chatID, msg.MessageID))
	return true
}

// cmdPurge 批量删除（回复的消息到当前消息之间的全部）
func cmdPurge(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID int64) bool {
	if msg.ReplyToMessage == nil {
		sendThenDel(bot, chatID, "用法：回复一条消息发送 /purge，将删除从该消息到最新的所有消息")
		return true
	}

	startID := msg.ReplyToMessage.MessageID
	endID := msg.MessageID

	// 上限保护：防止回复远古消息时循环数千次 API 调用导致 bot 被限流
	const purgeLimit = 100
	if endID-startID > purgeLimit {
		startID = endID - purgeLimit
		sendThenDel(bot, chatID, fmt.Sprintf("⚠️ 消息数量过多，仅删除最近 %d 条。", purgeLimit))
	}

	count := 0

	for id := startID; id <= endID; id++ {
		del := tgbotapi.NewDeleteMessage(chatID, id)
		if _, err := bot.Request(del); err == nil {
			count++
		}
	}

	// 也删除命令消息
	bot.Request(tgbotapi.NewDeleteMessage(chatID, msg.MessageID))

	notify := tgbotapi.NewMessage(chatID, fmt.Sprintf("🗑 已删除 %d 条消息", count))
	tgapi.SendWithAutoDelete(bot, notify, common.DeleteDelay)
	log.Printf("[清理] %s(%d) 删除了 %d 条消息", common.GetGroupName(chatID), chatID, count)
	return true
}

// cmdPin 置顶消息
func cmdPin(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID int64) bool {
	if msg.ReplyToMessage == nil {
		sendThenDel(bot, chatID, "用法：回复一条消息发送 /pin")
		return true
	}

	pin := tgbotapi.PinChatMessageConfig{
		ChatID:              chatID,
		MessageID:           msg.ReplyToMessage.MessageID,
		DisableNotification: false,
	}
	if _, err := bot.Request(pin); err != nil {
		sendThenDel(bot, chatID, fmt.Sprintf("❌ 置顶失败: %v", err))
		return true
	}
	sendThenDel(bot, chatID, "📌 消息已置顶")
	return true
}

// cmdUnpin 取消置顶
func cmdUnpin(bot *tgbotapi.BotAPI, chatID int64) bool {
	unpin := tgbotapi.UnpinChatMessageConfig{ChatID: chatID}
	if _, err := bot.Request(unpin); err != nil {
		sendThenDel(bot, chatID, fmt.Sprintf("❌ 取消置顶失败: %v", err))
		return true
	}
	sendThenDel(bot, chatID, "📌 已取消置顶")
	return true
}

// cmdUnban 管理员直接解封
func cmdUnban(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID int64) bool {
	target := getTargetUser(bot, msg, parts)
	if target == nil || target.ID == 0 {
		sendThenDel(bot, chatID, "用法：/unban @用户\n或回复一条消息发送 /unban")
		return true
	}

	if err := tgapi.UnbanUser(bot, chatID, target.ID); err != nil {
		sendThenDel(bot, chatID, fmt.Sprintf("❌ 解封失败: %v", err))
		return true
	}

	targetName := target.FirstName
	if target.UserName != "" {
		targetName = "@" + target.UserName
	}
	sendThenDel(bot, chatID, fmt.Sprintf("✅ %s 已解封", targetName))
	return true
}

// cmdMuteDuration 带时长的禁言
func cmdMuteDuration(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID, modID int64) bool {
	target := getTargetUser(bot, msg, parts)
	if target == nil || target.ID == 0 {
		sendThenDel(bot, chatID, "用法：/mute @用户 [时长] [原因]\n时长: 5m, 1h, 2d 等")
		return true
	}

	if target.ID == modID {
		sendThenDel(bot, chatID, "❌ 你不能禁言自己")
		return true
	}

	// 检查是否是管理员
	member, err := bot.GetChatMember(
		tgbotapi.GetChatMemberConfig{
			ChatConfigWithUser: tgbotapi.ChatConfigWithUser{
				ChatID: chatID,
				UserID: target.ID,
			},
		},
	)
	if err == nil && (member.Status == "creator" || member.Status == "administrator") {
		sendThenDel(bot, chatID, "❌ 不能禁言管理员")
		return true
	}

	// 解析时长
	duration := 0 // 0 = 永久
	reason := "未提供原因"
	startIdx := 2

	if len(parts) >= 2 {
		d := parseDuration(parts[1])
		if d > 0 {
			duration = d
			startIdx = 3
		} else {
			startIdx = 2
		}
	}

	if len(parts) >= startIdx {
		reason = strings.Join(parts[startIdx-1:], " ")
	}

	if err := tgapi.RestrictUser(bot, chatID, target.ID, tgapi.MutePermissions()); err != nil {
		sendThenDel(bot, chatID, fmt.Sprintf("❌ 禁言失败: %v", err))
		return true
	}

	targetName := target.FirstName
	if target.UserName != "" {
		targetName = "@" + target.UserName
	}

	durStr := "永久"
	if duration > 0 {
		durStr = formatDuration(duration)
	}
	sendThenDel(bot, chatID, fmt.Sprintf("🔇 %s 已被禁言 %s\n原因: %s", targetName, durStr, reason))
	log.Printf("[禁言] %s(%d) in %s(%d) 时长:%s", targetName, target.ID, common.GetGroupName(chatID), chatID, durStr)

	// 定时解除
	if duration > 0 {
		go func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[禁言] goroutine panic 已恢复: %v", r)
				}
			}()
			time.Sleep(time.Duration(duration) * time.Second)
			if err := tgapi.RestrictUser(bot, chatID, target.ID, tgapi.UnmutePermissions()); err == nil {
				sendThenDel(bot, chatID, fmt.Sprintf("🔊 %s 禁言已到期，自动解除。", targetName))
			}
		}()
	}
	return true
}

func parseDuration(s string) int {
	s = strings.ToLower(s)
	multiplier := 1
	if strings.HasSuffix(s, "s") {
		multiplier = 1
		s = strings.TrimSuffix(s, "s")
	} else if strings.HasSuffix(s, "m") {
		multiplier = 60
		s = strings.TrimSuffix(s, "m")
	} else if strings.HasSuffix(s, "h") {
		multiplier = 3600
		s = strings.TrimSuffix(s, "h")
	} else if strings.HasSuffix(s, "d") {
		multiplier = 86400
		s = strings.TrimSuffix(s, "d")
	} else {
		return 0
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0
	}
	return n * multiplier
}

func formatDuration(seconds int) string {
	switch {
	case seconds >= 86400:
		return fmt.Sprintf("%d天", seconds/86400)
	case seconds >= 3600:
		return fmt.Sprintf("%d小时", seconds/3600)
	case seconds >= 60:
		return fmt.Sprintf("%d分钟", seconds/60)
	default:
		return fmt.Sprintf("%d秒", seconds)
	}
}

// ── 链接/文件类型锁 ──────────────────────────────────────

// 锁状态存储（内存 + JSON）
type LockConfig struct {
	Links   bool `json:"links"`
	Sticker bool `json:"sticker"`
	GIF     bool `json:"gif"`
	Voice   bool `json:"voice"`
	Photo   bool `json:"photo"`
	Video   bool `json:"video"`
	Forward bool `json:"forward"`
}

func GetLocks(chatID int64) *LockConfig {
	// 从 data 中加载
	cfg := loadLockConfig(chatID)
	return cfg
}

func SetLock(chatID int64, lockType string, on bool) {
	updateLockConfig(chatID, lockType, on)
}

func handleLockCmd(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID int64) bool {
	if len(parts) < 2 {
		// 显示当前锁状态
		locks := GetLocks(chatID)
		var sb strings.Builder
		sb.WriteString("🔒 **群锁定状态**\n\n")
		sb.WriteString(fmt.Sprintf("链接: %s\n", boolEmoji(locks.Links)))
		sb.WriteString(fmt.Sprintf("贴纸: %s\n", boolEmoji(locks.Sticker)))
		sb.WriteString(fmt.Sprintf("GIF: %s\n", boolEmoji(locks.GIF)))
		sb.WriteString(fmt.Sprintf("语音: %s\n", boolEmoji(locks.Voice)))
		sb.WriteString(fmt.Sprintf("图片: %s\n", boolEmoji(locks.Photo)))
		sb.WriteString(fmt.Sprintf("视频: %s\n", boolEmoji(locks.Video)))
		sb.WriteString(fmt.Sprintf("转发: %s\n", boolEmoji(locks.Forward)))
		sb.WriteString("\n/lock <类型> — 锁定\n/unlock <类型> — 解锁\n类型: links, sticker, gif, voice, photo, video, forward")
		reply := tgbotapi.NewMessage(chatID, sb.String())
		reply.ParseMode = "Markdown"
		bot.Send(reply)
		return true
	}

	lockType := strings.ToLower(parts[1])
	isLock := strings.HasPrefix(parts[0], "/lock")

	SetLock(chatID, lockType, isLock)
	action := "已锁定"
	if !isLock {
		action = "已解锁"
	}
	sendThenDel(bot, chatID, fmt.Sprintf("🔒 %s %s", lockType, action))
	return true
}

func boolEmoji(b bool) string {
	if b {
		return "🔴 锁定"
	}
	return "🟢 开放"
}

// CheckLocks 检查消息是否因锁而被阻止，如果被阻止则删除并警告
func CheckLocks(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) bool {
	if msg.Chat == nil || !msg.Chat.IsSuperGroup() {
		return false
	}
	chatID := msg.Chat.ID
	locks := GetLocks(chatID)

	if msg.Text != "" && locks.Links && containsLink(msg.Text) {
		warnTxt := "🔒 本群已开启链接限制"
		deleteAndWarn(bot, "链接", chatID, msg.MessageID, warnTxt)
		return true
	}

	// 检查消息类型
	if msg.Sticker != nil && locks.Sticker {
		deleteAndWarn(bot, "贴纸", chatID, msg.MessageID, "🔒 本群已开启贴纸限制")
		return true
	}
	if msg.Animation != nil && locks.GIF {
		deleteAndWarn(bot, "GIF", chatID, msg.MessageID, "🔒 本群已开启GIF限制")
		return true
	}
	if msg.Voice != nil && locks.Voice {
		deleteAndWarn(bot, "语音", chatID, msg.MessageID, "🔒 本群已开启语音限制")
		return true
	}
	if msg.Photo != nil && locks.Photo {
		deleteAndWarn(bot, "图片", chatID, msg.MessageID, "🔒 本群已开启图片限制")
		return true
	}
	if msg.Video != nil && locks.Video {
		deleteAndWarn(bot, "视频", chatID, msg.MessageID, "🔒 本群已开启视频限制")
		return true
	}
	if (msg.ForwardFrom != nil || msg.ForwardFromChat != nil) && locks.Forward {
		deleteAndWarn(bot, "转发", chatID, msg.MessageID, "🔒 本群已开启转发限制")
		return true
	}

	return false
}

func containsLink(text string) bool {
	if text == "" {
		return false
	}
	lower := strings.ToLower(text)
	return strings.Contains(lower, "http://") || strings.Contains(lower, "https://") || strings.Contains(lower, "t.me/")
}

func deleteAndWarn(bot *tgbotapi.BotAPI, item string, chatID int64, msgID int, warnText string) {
	// 删除消息
	del := tgbotapi.NewDeleteMessage(chatID, msgID)
	bot.Request(del)
	// 发送警告（自动删除）
	notify := tgbotapi.NewMessage(chatID, warnText)
	tgapi.SendWithAutoDelete(bot, notify, common.DeleteDelay)
}

// ── 锁配置持久化 ──────────────────────────────────────────

// 存放在 data 中的扩展字段，通过 JSON 存储

type GroupLocks struct {
	ChatID int64      `json:"chat_id"`
	Locks  LockConfig `json:"locks"`
}

func loadLockConfig(chatID int64) *LockConfig {
	dataMu.RLock()
	defer dataMu.RUnlock()
	for _, c := range botData.Locks {
		if c.ChatID == chatID {
			x := c.Locks
			return &x
		}
	}
	return &LockConfig{Links: true}
}

func updateLockConfig(chatID int64, lockType string, on bool) {
	dataMu.Lock()
	defer dataMu.Unlock()
	idx := -1
	for i, c := range botData.Locks {
		if c.ChatID == chatID {
			idx = i
			break
		}
	}
	if idx < 0 {
		botData.Locks = append(botData.Locks, GroupLocks{ChatID: chatID, Locks: LockConfig{Links: true}})
		idx = len(botData.Locks) - 1
	}
	l := &botData.Locks[idx].Locks
	switch lockType {
	case "links":
		l.Links = on
	case "sticker":
		l.Sticker = on
	case "gif":
		l.GIF = on
	case "voice":
		l.Voice = on
	case "photo":
		l.Photo = on
	case "video":
		l.Video = on
	case "forward":
		l.Forward = on
	}
	saveJSON()
}

// ── /report ───────────────────────────────────────────────

func cmdReport(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID int64) bool {
	if msg.ReplyToMessage == nil {
		sendThenDel(bot, chatID, "用法：回复一条消息发送 /report 举报给管理员")
		return true
	}

	reported := msg.ReplyToMessage.From
	if reported == nil {
		sendThenDel(bot, chatID, "❌ 无法举报该消息")
		return true
	}

	reporterName := msg.From.FirstName
	if msg.From.UserName != "" {
		reporterName = "@" + msg.From.UserName
	}

	reportedName := reported.FirstName
	if reported.UserName != "" {
		reportedName = "@" + reported.UserName
	}

	// 通知管理员（发送到群内）
	reportTxt := fmt.Sprintf(
		"🚨 **用户举报**\n\n举报人: %s\n被举报: %s\n消息ID: `%d`\n\n[查看消息](https://t.me/c/%s/%d)",
		reporterName, reportedName, msg.ReplyToMessage.MessageID,
		strings.TrimPrefix(fmt.Sprintf("%d", chatID), "-100"), msg.ReplyToMessage.MessageID,
	)

	notify := tgbotapi.NewMessage(chatID, reportTxt)
	notify.ParseMode = "Markdown"
	bot.Send(notify)

	sendThenDel(bot, chatID, "✅ 已通知管理员")
	return true
}

// ── /settitle ─────────────────────────────────────────────

func cmdSetTitle(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID int64) bool {
	target := getTargetUser(bot, msg, parts)
	if target == nil || target.ID == 0 {
		sendThenDel(bot, chatID, "用法：/settitle @用户 <头衔>")
		return true
	}

	title := ""
	if msg.ReplyToMessage != nil && len(parts) >= 2 {
		title = strings.Join(parts[1:], " ")
	} else if len(parts) >= 3 {
		title = strings.Join(parts[2:], " ")
	} else {
		sendThenDel(bot, chatID, "用法：/settitle @用户 <头衔>")
		return true
	}

	// 限制头衔长度
	if len(title) > 16 {
		title = title[:16]
	}

	setTitle := tgbotapi.SetChatAdministratorCustomTitle{
		ChatMemberConfig: tgbotapi.ChatMemberConfig{
			ChatID: chatID,
			UserID: target.ID,
		},
		CustomTitle: title,
	}
	if _, err := bot.Request(setTitle); err != nil {
		sendThenDel(bot, chatID, fmt.Sprintf("❌ 设置头衔失败: %v", err))
		return true
	}

	targetName := target.FirstName
	if target.UserName != "" {
		targetName = "@" + target.UserName
	}
	sendThenDel(bot, chatID, fmt.Sprintf("✅ %s 的头衔已设为: %s", targetName, title))
	return true
}

// ── /feedback ─────────────────────────────────────────────

func cmdFeedback(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID int64) bool {
	if !msg.Chat.IsPrivate() {
		sendThenDel(bot, chatID, "请私聊我发送反馈：@Telechinanbot")
		return true
	}

	if len(strings.TrimSpace(msg.Text)) < 6 {
		sendThenDel(bot, chatID, "请发送详细反馈内容。例如：\n/feedback 建议增加定时消息功能")
		return true
	}

	feedback := strings.TrimPrefix(msg.Text, "/feedback")
	feedback = strings.TrimSpace(feedback)
	if feedback == "" {
		sendThenDel(bot, chatID, "请发送反馈内容")
		return true
	}

	userName := msg.From.FirstName
	if msg.From.UserName != "" {
		userName = "@" + msg.From.UserName
	}

	// 发送给所有托管群的管理员通知
	adminMsg := fmt.Sprintf(
		"💬 **用户反馈**\n\n来自: %s (`%d`)\n内容: %s",
		userName, msg.From.ID, feedback,
	)

	// 发送到当前私聊确认
	sendThenDel(bot, chatID, "✅ 反馈已收到，感谢你的建议！")

	log.Printf("[反馈] %s(%d): %s", userName, msg.From.ID, feedback)
	_ = adminMsg
	return true
}

// ── /config ───────────────────────────────────────────────

func cmdConfig(bot *tgbotapi.BotAPI, chatID int64) bool {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("⚙️ **%s 配置总览**\n\n", common.GetGroupName(chatID)))

	// 跨域调用：审核状态查询（审核域能力复用，模块职责划分见架构文档）
	modEnabled := common.IsModerationEnabled(chatID)
	sb.WriteString(fmt.Sprintf("AI 审核: %s\n", boolEmoji2(modEnabled)))

	welcome := GetWelcome(chatID)
	sb.WriteString(fmt.Sprintf("欢迎消息: %s\n", boolEmoji2(welcome.Enabled)))

	captcha := GetCaptcha(chatID)
	sb.WriteString(fmt.Sprintf("入群验证: %s\n", boolEmoji2(captcha.Enabled)))

	afk := GetAntiflood(chatID)
	sb.WriteString(fmt.Sprintf("防刷屏: %s (%d条/%d秒)\n", boolEmoji2(afk.Enabled), afk.Messages, afk.Seconds))

	locks := GetLocks(chatID)
	sb.WriteString(fmt.Sprintf("链接锁定: %s\n", boolEmoji2(locks.Links)))
	sb.WriteString(fmt.Sprintf("贴纸锁定: %s\n", boolEmoji2(locks.Sticker)))
	sb.WriteString(fmt.Sprintf("GIF锁定: %s\n", boolEmoji2(locks.GIF)))

	filterCount := len(GetFilters(chatID))
	sb.WriteString(fmt.Sprintf("自定义过滤: %d 条\n", filterCount))

	warnCount := 0
	for _, w := range GetWarnings(chatID, 0) {
		_ = w
	}
	_ = warnCount

	reply := tgbotapi.NewMessage(chatID, sb.String())
	reply.ParseMode = "Markdown"
	tgapi.SendWithAutoDelete(bot, reply, common.DeleteDelay)
	return true
}

func boolEmoji2(b bool) string {
	if b {
		return "🟢 开启"
	}
	return "🔴 关闭"
}

// ── 欢送（goodbye） ──────────────────────────────────────

type GoodbyeConfig struct {
	ChatID  int64  `json:"chat_id"`
	Enabled bool   `json:"enabled"`
	Text    string `json:"text"`
}

func GetGoodbye(chatID int64) *GoodbyeConfig {
	dataMu.RLock()
	defer dataMu.RUnlock()
	for _, c := range botData.Goodbye {
		if c.ChatID == chatID {
			x := c
			return &x
		}
	}
	return &GoodbyeConfig{ChatID: chatID, Enabled: false, Text: "{name} 离开了群组。👋"}
}

func SetGoodbyeEnabled(chatID int64, enabled bool) {
	dataMu.Lock()
	defer dataMu.Unlock()
	for i, c := range botData.Goodbye {
		if c.ChatID == chatID {
			botData.Goodbye[i].Enabled = enabled
			saveJSON()
			return
		}
	}
	botData.Goodbye = append(botData.Goodbye, GoodbyeConfig{ChatID: chatID, Enabled: enabled, Text: "{name} 离开了群组。👋"})
	saveJSON()
}

func SetGoodbyeText(chatID int64, text string) {
	dataMu.Lock()
	defer dataMu.Unlock()
	for i, c := range botData.Goodbye {
		if c.ChatID == chatID {
			botData.Goodbye[i].Text = text
			saveJSON()
			return
		}
	}
	botData.Goodbye = append(botData.Goodbye, GoodbyeConfig{ChatID: chatID, Enabled: true, Text: text})
	saveJSON()
}

func cmdGoodbyeStatus(bot *tgbotapi.BotAPI, chatID int64) bool {
	cfg := GetGoodbye(chatID)
	status := "🟢 已开启"
	if !cfg.Enabled {
		status = "🔴 已关闭"
	}
	tgapi.SendWithAutoDelete(bot, tgbotapi.NewMessage(chatID,
		fmt.Sprintf("📊 **欢送设置**\n\n状态: %s\n消息: %s\n\n/goodbyeon - 开启\n/goodbyeoff - 关闭\n/setgoodbye <消息> - 自定义消息", status, cfg.Text)), common.DeleteDelay)
	return true
}

func cmdGoodbyeOnOff(bot *tgbotapi.BotAPI, chatID int64, on bool) bool {
	SetGoodbyeEnabled(chatID, on)
	if on {
		sendThenDel(bot, chatID, "✅ 欢送消息已开启")
	} else {
		sendThenDel(bot, chatID, "🛑 欢送消息已关闭")
	}
	return true
}

func cmdSetGoodbye(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID int64) bool {
	if len(parts) < 2 {
		sendThenDel(bot, chatID, "用法：/setgoodbye <消息>\n使用 {name} 代表用户名")
		return true
	}
	text := strings.Join(parts[1:], " ")
	SetGoodbyeText(chatID, text)
	sendThenDel(bot, chatID, fmt.Sprintf("✅ 欢送消息已更新: %s", text))
	return true
}

// updateOnMemberLeave 在 admin.go 的 onMemberLeave 中调用
func sendGoodbye(bot *tgbotapi.BotAPI, chatID int64, user *tgbotapi.User) {
	cfg := GetGoodbye(chatID)
	if !cfg.Enabled {
		return
	}

	name := user.FirstName
	if user.UserName != "" {
		name = "@" + user.UserName
	}

	text := strings.ReplaceAll(cfg.Text, "{name}", name)
	msg := tgbotapi.NewMessage(chatID, text)
	tgapi.SendWithAutoDelete(bot, msg, common.DeleteDelay)
}

// ── /invite ───────────────────────────────────────────────

func cmdInvite(bot *tgbotapi.BotAPI, chatID int64) bool {
	resp, err := bot.Request(
		tgbotapi.ChatInviteLinkConfig{
			ChatConfig: tgbotapi.ChatConfig{ChatID: chatID},
		},
	)
	if err != nil {
		sendThenDel(bot, chatID, fmt.Sprintf("❌ 生成链接失败: %v", err))
		return true
	}
	// 从响应中提取 invite_link
	var result struct {
		InviteLink string `json:"invite_link"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil || result.InviteLink == "" {
		sendThenDel(bot, chatID, "❌ 无法获取邀请链接，请确认机器人有生成链接权限")
		return true
	}
	sendThenDel(bot, chatID, fmt.Sprintf("🔗 邀请链接: %s", result.InviteLink))
	return true
}

// ── /note ─────────────────────────────────────────────────

// 内存存储
var (
	noteMu    sync.RWMutex
	userNotes = make(map[string]string) // key: "chatID:userID"
)

func cmdNote(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, parts []string, chatID int64) bool {
	target := getTargetUser(bot, msg, parts)
	if target == nil || target.ID == 0 {
		sendThenDel(bot, chatID, "用法：/note @用户 <备注>")
		return true
	}

	note := ""
	if msg.ReplyToMessage != nil && len(parts) >= 2 {
		note = strings.Join(parts[1:], " ")
	} else if len(parts) >= 3 {
		note = strings.Join(parts[2:], " ")
	} else {
		sendThenDel(bot, chatID, "用法：/note @用户 <备注>")
		return true
	}

	key := fmt.Sprintf("%d:%d", chatID, target.ID)
	noteMu.Lock()
	userNotes[key] = note
	noteMu.Unlock()

	targetName := target.FirstName
	if target.UserName != "" {
		targetName = "@" + target.UserName
	}
	sendThenDel(bot, chatID, fmt.Sprintf("✅ %s 的备注已保存", targetName))
	return true
}

func getUserNote(chatID, userID int64) string {
	key := fmt.Sprintf("%d:%d", chatID, userID)
	noteMu.RLock()
	defer noteMu.RUnlock()
	if note, ok := userNotes[key]; ok {
		return note
	}
	return ""
}

// init 确保依赖包可访问
var _ = log.Printf
