package moderation

// 投票回调的控制面与执行面拆开：
//   - callback handler 只做校验、幂等 claim 和入队，立即返回 Telegram update loop；
//   - ack lane 用短超时接口关闭按钮 loading；
//   - action lane 承担管理员查询、学习回灌、封禁/解禁等慢副作用；
//   - send lane 发送投票卡片，不再阻塞触发审核的群消息。
// 每个 callback_query_id 只在入队时应答一次；动作结果通过投票卡片和群消息反馈，
// 不在 action lane 再次调用 answerCallbackQuery。
// 这样 Telegram 网络抖动只会消耗有界 worker，不会把普通消息和投票点击一起拖死。

import (
	"fmt"
	"html"
	"log"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

const (
	voteActionWorkerCount   = 4
	voteActionQueueSize     = 256
	voteSendWorkerCount     = 2
	voteSendQueueSize       = 128
	voteAckWorkerCount      = 2
	voteAckQueueSize        = 256
	voteActionQueueCapacity = voteActionQueueSize
	voteSendQueueCapacity   = voteSendQueueSize
)

type voteSendTask struct {
	bot     *tgbotapi.BotAPI
	key     string
	state   *common.VoteState
	bioHint string
	policy  common.PunishmentSettings
}

type voteActionTask struct {
	bot    *tgbotapi.BotAPI
	key    string
	data   string
	chatID int64
	msgID  int
	userID int64
	name   string
}

type voteAckTask struct {
	bot  *tgbotapi.BotAPI
	cbID string
	text string
}

var (
	voteWorkerOnce sync.Once
	voteActionCh   chan *voteActionTask
	voteSendCh     chan *voteSendTask
	voteAckCh      chan *voteAckTask

	voteClaimMu sync.Mutex
	// votesMu protects the map value; this map only protects the short interval
	// between callback receipt and action worker commit.
	voteClaims   = map[string]map[int64]bool{}
	voteMsgIndex = map[string]string{} // "chat:message" -> vote key
)

func startVoteWorkers() {
	voteWorkerOnce.Do(func() {
		voteActionCh = make(chan *voteActionTask, voteActionQueueSize)
		voteSendCh = make(chan *voteSendTask, voteSendQueueSize)
		voteAckCh = make(chan *voteAckTask, voteAckQueueSize)
		for i := 0; i < voteActionWorkerCount; i++ {
			go voteActionLoop()
		}
		for i := 0; i < voteSendWorkerCount; i++ {
			go voteSendLoop()
		}
		for i := 0; i < voteAckWorkerCount; i++ {
			go voteAckLoop()
		}
		log.Printf("[投票] 异步队列已启动: action=%d/%d send=%d/%d ack=%d/%d",
			voteActionWorkerCount, voteActionQueueSize, voteSendWorkerCount, voteSendQueueSize,
			voteAckWorkerCount, voteAckQueueSize)
	})
}

func voteActionQueueDepth() int {
	if voteActionCh == nil {
		return 0
	}
	return len(voteActionCh)
}

func voteSendQueueDepth() int {
	if voteSendCh == nil {
		return 0
	}
	return len(voteSendCh)
}

// denyVote 记录并应答一次被拒绝的投票点击（R137：非管理员点击此前无日志）。
func denyVote(bot *tgbotapi.BotAPI, cq *tgbotapi.CallbackQuery, reason string) {
	if cq != nil && cq.From != nil {
		chatID := int64(0)
		if cq.Message != nil && cq.Message.Chat != nil {
			chatID = cq.Message.Chat.ID
		}
		log.Printf("[投票] 拒绝 %s(%d) chat=%d data=%s: %s", cq.From.FirstName, cq.From.ID, chatID, cq.Data, reason)
	}
	enqueueVoteAck(bot, cq.ID, reason)
}

func enqueueVoteAck(bot *tgbotapi.BotAPI, callbackID, text string) {
	if strings.TrimSpace(callbackID) == "" {
		return
	}
	startVoteWorkers()
	task := &voteAckTask{bot: bot, cbID: callbackID, text: text}
	select {
	case voteAckCh <- task:
	default:
		// 不创建无界 goroutine；队列满时在当前 callback worker 内用短超时
		// 短超时完成一次兜底应答。
		if err := tgapi.AnswerCallback(bot, callbackID, text); err != nil {
			log.Printf("[投票回调] 兜底应答失败: %s", tgapi.SanitizeError(err))
		}
	}
}

func voteAckLoop() {
	for task := range voteAckCh {
		tgapi.SafeAnswerCallback(task.bot, task.cbID, task.text)
	}
}

func voteSendLoop() {
	for task := range voteSendCh {
		sendVoteMessage(task)
	}
}

func sendVoteMessage(task *voteSendTask) {
	if task == nil || task.bot == nil || task.state == nil {
		return
	}
	votesMu.RLock()
	current, ok := votes[task.key]
	votesMu.RUnlock()
	if !ok || current != task.state || current.IsClosed {
		return
	}
	hint := ""
	if task.bioHint != "" {
		hint = task.bioHint + "\n"
	}
	review := ""
	if task.state.ReviewSource != "" {
		review = fmt.Sprintf("预审来源：<b>%s</b>\n", html.EscapeString(task.state.ReviewSource))
		if task.state.ReviewReason != "" {
			review += fmt.Sprintf("预审依据：%s\n", html.EscapeString(task.state.ReviewReason))
		}
	}
	txt := fmt.Sprintf(
		"⚠️ <b>内容审核投票</b>\n\n"+
			"用户 %s 的消息可能需要审核：\n%s\n"+
			"%s%s"+
			"请群友投票决定：\n"+
			"🚫 垃圾信息 — %d 票封禁\n"+
			"✅ 正常内容 — %d 票解除禁言\n\n"+
			"⏰ 投票 %d 分钟后自动过期",
		html.EscapeString(task.state.UserName), renderVoteMessageText(task.state.MsgText), review, html.EscapeString(hint),
		task.policy.VoteLimit, task.policy.VoteLimit, task.policy.VoteTimeoutMinutes,
	)
	msg := tgbotapi.NewMessage(task.state.ChatID, txt)
	msg.ParseMode = "HTML"
	msg.ReplyMarkup = common.VoteKeyboard()
	sent, err := tgapi.Send(task.bot, msg)
	if err != nil {
		log.Printf("[投票] 发送投票消息失败: %s", tgapi.SanitizeError(err))
		votesMu.Lock()
		if current, ok := votes[task.key]; ok && current == task.state {
			current.IsClosed = true
			close(current.TickerStopCh)
			delete(votes, task.key)
			removeVoteMessageIndexLocked(task.key, current.MessageID)
		}
		votesMu.Unlock()
		return
	}
	votesMu.Lock()
	if current, ok := votes[task.key]; ok && current == task.state && !current.IsClosed {
		current.MessageID = sent.MessageID
		voteMsgIndex[voteMessageKey(current.ChatID, sent.MessageID)] = task.key
		votesMu.Unlock()
		notifyVoteBackfillForTest()
		// 过期/裁决时会提前把 dueAt 改为 now；正常情况下保留到投票
		// 超时后再清理，避免控制台/群友还没看到卡片就消失。
		tgapi.TrackBotMessage(task.bot, current.ChatID, sent.MessageID,
			time.Duration(task.policy.VoteTimeoutMinutes)*time.Minute+common.DeleteDelay, tgapi.DeleteReasonVote)
		return
	}
	votesMu.Unlock()
	// 状态在发送期间已被裁决/替换，卡片不能残留。
	tgapi.EnqueueDelete(task.bot, task.state.ChatID, sent.MessageID, tgapi.DeleteReasonVote)
}

func voteActionLoop() {
	for task := range voteActionCh {
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[投票] action worker panic 已恢复: %v", r)
				}
			}()
			processVoteAction(task)
		}()
	}
}

func voteClaimed(key string, userID int64) bool {
	voteClaimMu.Lock()
	defer voteClaimMu.Unlock()
	return voteClaims[key] != nil && voteClaims[key][userID]
}

func claimVote(key string, userID int64) bool {
	voteClaimMu.Lock()
	defer voteClaimMu.Unlock()
	if voteClaims[key] == nil {
		voteClaims[key] = map[int64]bool{}
	}
	if voteClaims[key][userID] {
		return false
	}
	voteClaims[key][userID] = true
	return true
}

func releaseVoteClaim(key string, userID int64) {
	voteClaimMu.Lock()
	if users := voteClaims[key]; users != nil {
		delete(users, userID)
		if len(users) == 0 {
			delete(voteClaims, key)
		}
	}
	voteClaimMu.Unlock()
}

func clearVoteClaims(key string) {
	voteClaimMu.Lock()
	delete(voteClaims, key)
	voteClaimMu.Unlock()
}

// markAdminVoter 记录参与裁决的管理员（跨群扇出所需的管理员确认数）。
func markAdminVoter(key string, userID int64) {
	votesMu.Lock()
	if v, ok := votes[key]; ok && v.AdminVoters != nil {
		v.AdminVoters[userID] = true
	}
	votesMu.Unlock()
}

func voteMessageKey(chatID int64, messageID int) string {
	return fmt.Sprintf("%d:%d", chatID, messageID)
}

func removeVoteMessageIndexLocked(key string, messageID int) {
	if messageID > 0 {
		idx := voteMessageKey(0, messageID)
		// The map key contains chat ID; remove by value to support old states
		// whose chat ID was not indexed during a test or process upgrade.
		for k, v := range voteMsgIndex {
			if v == key && (messageID == 0 || k == idx || strings.HasSuffix(k, fmt.Sprintf(":%d", messageID))) {
				delete(voteMsgIndex, k)
			}
		}
	}
}

// HandleVote 只做轻量校验和入队，返回时间不再依赖管理员查询或处罚 API。
func HandleVote(bot *tgbotapi.BotAPI, cq *tgbotapi.CallbackQuery) bool {
	if cq == nil || !strings.HasPrefix(cq.Data, "vote_") || cq.Message == nil || cq.Message.Chat == nil || cq.From == nil {
		return false
	}
	if cq.Data != "vote_spam" && cq.Data != "vote_clean" {
		denyVote(bot, cq, "无效投票操作")
		return true
	}
	startVoteWorkers()
	chatID, msgID, userID := cq.Message.Chat.ID, cq.Message.MessageID, cq.From.ID
	key := findVoteKeyByMsg(chatID, msgID)
	if key == "" {
		denyVote(bot, cq, "该投票已过期")
		return true
	}
	votesMu.Lock()
	v, ok := votes[key]
	if !ok || v.IsClosed {
		votesMu.Unlock()
		denyVote(bot, cq, "该投票已结束")
		return true
	}
	if deny, allowed := canVote(v, userID); !allowed {
		votesMu.Unlock()
		denyVote(bot, cq, deny)
		return true
	}
	votesMu.Unlock()

	// R114 §1 投票护栏：资格（管理员始终可投；普通成员需已验证 + 入群满 N 天）
	// 与速率（用户冷却 / 群级突发）。全部是内存判定，不产生 Telegram 请求；
	// 被拒绝的点击不消耗额度、不改投票进度（fail-closed）。
	policy := common.GetEffectivePolicy(chatID).Punishment
	isAdmin, adminKnown := IsChatAdminCached(chatID, userID)
	isAdminVoter := adminKnown && isAdmin
	if !isAdminVoter {
		if deny, eligible := voteEligibilityForChat(chatID, userID, policy.VoteMinMemberDays); !eligible {
			denyVote(bot, cq, deny)
			return true
		}
	}
	if deny, allowed := voteRate.allow(chatID, userID, policy, isAdminVoter); !allowed {
		denyVote(bot, cq, deny)
		return true
	}
	if !claimVote(key, userID) {
		denyVote(bot, cq, "该投票正在处理，请稍候")
		return true
	}
	task := &voteActionTask{bot: bot, key: key, data: cq.Data, chatID: chatID, msgID: msgID, userID: userID, name: cq.From.FirstName}
	select {
	case voteActionCh <- task:
		enqueueVoteAck(bot, cq.ID, "已收到，正在处理")
	default:
		releaseVoteClaim(key, userID)
		enqueueVoteAck(bot, cq.ID, "审核队列繁忙，请稍后再试")
	}
	return true
}

func processVoteAction(task *voteActionTask) {
	if task == nil {
		return
	}
	// 缓存命中时 O(1)；未命中才访问 Telegram，且只占 action worker。
	isAdmin, adminOK := isChatAdminForVote(task.bot, task.chatID, task.userID)
	action := adminVoteAction(isAdmin, adminOK, task.data)
	votesMu.RLock()
	v := votes[task.key]
	msgText := ""
	closed := v == nil
	if v != nil {
		msgText = v.MsgText
		closed = v.IsClosed
	}
	votesMu.RUnlock()
	if closed || !voteClaimed(task.key, task.userID) {
		releaseVoteClaim(task.key, task.userID)
		return
	}
	if action == adminVoteActSpam {
		// R114 §1：先登记管理员投票者（跨群扇出所需的管理员确认数），再执行裁决。
		markAdminVoter(task.key, task.userID)
		voteRate.record(task.chatID, task.userID, common.GetEffectivePolicy(task.chatID).Punishment)
		log.Printf("[投票] 管理员 %s(%d) 点击 %s -> 立即封禁 | %s", task.name, task.userID, task.data, truncate(msgText, 30))
		handleVoteSpamWin(task.bot, task.key)
		return
	}
	if action == adminVoteActClean {
		markAdminVoter(task.key, task.userID)
		voteRate.record(task.chatID, task.userID, common.GetEffectivePolicy(task.chatID).Punishment)
		log.Printf("[投票] 管理员 %s(%d) 点击 %s -> 立即解除禁言 | %s", task.name, task.userID, task.data, truncate(msgText, 30))
		handleVoteCleanWin(task.bot, task.key)
		return
	}

	votesMu.Lock()
	v = votes[task.key]
	if v == nil || v.IsClosed {
		votesMu.Unlock()
		releaseVoteClaim(task.key, task.userID)
		return
	}
	if _, allowed := canVote(v, task.userID); !allowed {
		votesMu.Unlock()
		releaseVoteClaim(task.key, task.userID)
		return
	}
	if task.data == "vote_spam" {
		v.SpamVotes[task.userID] = true
	} else {
		v.CleanVotes[task.userID] = true
	}
	spamCount, cleanCount, chatID := len(v.SpamVotes), len(v.CleanVotes), v.ChatID
	votesMu.Unlock()
	log.Printf("[投票] 计入 %s(%d) chat=%d %s -> 垃圾%d/正常%d", task.name, task.userID, chatID, task.data, spamCount, cleanCount)
	// R114 §1：只有"已计入"的投票才消耗速率额度（被拒绝的点击不记录）。
	voteRate.record(chatID, task.userID, common.GetEffectivePolicy(chatID).Punishment)
	releaseVoteClaim(task.key, task.userID)
	decision := voteThresholdActionForChat(chatID, spamCount, cleanCount)
	if decision == "" {
		if err := tgapi.EditMessageReplyMarkup(task.bot, chatID, task.msgID, common.VoteKeyboardWithCounts(spamCount, cleanCount)); err != nil {
			log.Printf("[投票] 更新票数显示失败: %s", tgapi.SanitizeError(err))
		}
	}
	switch decision {
	case "spam":
		handleVoteSpamWin(task.bot, task.key)
	case "clean":
		handleVoteCleanWin(task.bot, task.key)
	}
}
