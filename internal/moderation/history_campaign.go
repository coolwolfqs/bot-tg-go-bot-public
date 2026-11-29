package moderation

import (
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

// ── 消息历史 ──────────────────────────────────────────────

var (
	historyMu sync.RWMutex
	// key: {chatID, userID}（08-09 P7：结构体 key 替代 fmt.Sprintf 字符串，热点路径零分配）
	history = make(map[[2]int64]*histEntry)
)

// histEntry 用户消息历史（08-09 P3：带最后写入时间戳，支持惰性过期 + 定时清扫）
// 旧实现是 map[string][]string 无任何清理——bot 常驻 13 群长期运行，进过群的每个用户
// 永久占一条（含早已退群/被 ban 的垃圾号），垃圾号海量涌入时无界增长。
type histEntry struct {
	texts []string
	ts    int64 // 最后写入时间（unix 秒）
}

const (
	// historyLazyTTL 惰性过期（08-09 复查修正 4h→24h）：超过该时长 getHistory 视为无历史。
	// 修正原因：群内历史只代表机器人观测窗口，不代表 Telegram 注册年龄；过短会使正常用户
	// 被重新当作“孤立首条”。24h 覆盖跨夜归来的用户，48h 清扫仍限制内存上界。
	historyLazyTTL  = 24 * time.Hour // 惰性过期：超过该时长 getHistory 视为无历史
	historySweepAge = 48 * time.Hour // 定时清扫：删除超过该时长的 key
)

func historyKey(chatID int64, userID int64) [2]int64 {
	return [2]int64{chatID, userID}
}

func addToHistory(chatID int64, userID int64, text string) {
	key := historyKey(chatID, userID)
	historyMu.Lock()
	defer historyMu.Unlock()
	e := history[key]
	if e == nil {
		e = &histEntry{}
		history[key] = e
	}
	e.texts = append(e.texts, text)
	if len(e.texts) > common.HistoryMax {
		e.texts = e.texts[len(e.texts)-common.HistoryMax:]
	}
	e.ts = time.Now().Unix()
}

func getHistory(chatID int64, userID int64) []string {
	key := historyKey(chatID, userID)
	historyMu.RLock()
	defer historyMu.RUnlock()
	if e, ok := history[key]; ok && e != nil {
		// 惰性过期：只视为无历史，不删除（RLock 下删除会与并发写构成 map 竞态）；清扫交给 CleanExpiredHistory
		if time.Now().Unix()-e.ts < int64(historyLazyTTL/time.Second) {
			// Never expose the backing slice outside the lock.  The message
			// handler iterates this value while addToHistory may append and reuse
			// the same backing array, which otherwise creates a race under load
			// and can corrupt the context sent to the AI worker.
			return append([]string(nil), e.texts...)
		}
	}
	return nil
}

// CleanExpiredHistory 定时清扫过期历史（08-09 P3：由 main 的 1 分钟 ticker 调用，防内存无界增长）
func CleanExpiredHistory() {
	historyMu.Lock()
	defer historyMu.Unlock()
	cutoff := time.Now().Unix() - int64(historySweepAge/time.Second)
	for k, e := range history {
		if e == nil || e.ts < cutoff {
			delete(history, k)
		}
	}
}

// truncate 截断文本（日志用）
func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}

// ── 引用回复/转发评论合并（08-06） ──
// 垃圾号常引用广告内容再评论短词（如「好嫩」），单看评论会被 AI 判 normal 放行——
// 把被引用消息的正文/说明并入判定文本，本地规则与 AI 都能看到完整上下文，
// 命中即删除整条消息（含被引用的广告内容）。
func mergeReplyText(text string, reply *tgbotapi.Message) string {
	if text == "" || reply == nil {
		return text
	}
	// 新版引用字段（Bot API 8.0+，本地补丁）：quote 直接携带被引用文本片段
	if q := reply.Quote; q != nil {
		if qt := strings.TrimSpace(q.Text); qt != "" {
			return qt + "\n[评论] " + text
		}
	}
	if qt := strings.TrimSpace(reply.Text); qt != "" {
		return qt + "\n[评论] " + text
	}
	if qc := strings.TrimSpace(reply.Caption); qc != "" {
		return qc + "\n[评论] " + text
	}
	return text
}

// mergeQuotedText 把「外部引用」的被引用片段并入判定文本（R95，10-07 实锤）。
// Telegram 的 external_reply（回复频道/其他群的消息）不填 ReplyToMessage，只在 msg.Quote
// 里给被引用片段：广告主体全在 quote（频道原文含 @资源经理 / 批发 / 收购），正文往往只有
// 一句干净短句（「渠道已开，能量资源快速对接！」）。旧实现只读正文，关键词/结构/AI 三层
// 全盲 → localClearlyNormal 静默放行。内部引用（ReplyToMessage != nil）已由 mergeReplyText
// 处理，这里只补外部引用，避免重复合并。
func mergeQuotedText(text string, reply *tgbotapi.Message, quote *tgbotapi.TextQuote) string {
	if reply != nil || quote == nil {
		return text
	}
	qt := strings.TrimSpace(quote.Text)
	if qt == "" || strings.Contains(text, qt) {
		return text
	}
	if text == "" {
		return qt
	}
	return qt + "\n[引用] " + text
}

// isExternalReplyFromChannel 判断消息是否引用了其他会话（典型=频道广告贴）的内容。
// 用户规则（R96 10-07）：「他转发的是广告、评论词正常」——广告本体在被引用内容里，
// 不能因为评论干净就本地放行。外部引用（reply 到其他 chat）带 Quote 但不带 ReplyToMessage；
// 新字段 external_reply.origin 能精确区分「引用频道」与普通讨论（后者是内部引用）。
func isExternalReplyFromChannel(msg *tgbotapi.Message) bool {
	if msg == nil {
		return false
	}
	if msg.ExternalReply != nil {
		return msg.ExternalReply.Origin.Type == "channel"
	}
	// 兼容：旧客户端/旧字段缺失时，Quote 有值而 ReplyToMessage 为空 = 外部引用。
	return msg.Quote != nil && msg.ReplyToMessage == nil
}

// ── 重复消息检测 ──────────────────────────────────────────

func countRepeats(chatID int64, userID int64, text string) int {
	key := historyKey(chatID, userID)
	historyMu.RLock()
	defer historyMu.RUnlock()

	if e, ok := history[key]; ok && e != nil {
		count := 0
		for i := len(e.texts) - 1; i >= 0; i-- {
			if e.texts[i] == text {
				count++
			} else {
				break
			}
		}
		return count
	}
	return 0
}

// ── 审核开关 ──────────────────────────────────────────────

// 跨用户重复文案检测：同一文本短时间内被多个**不同用户**发送 → 群刷屏垃圾。
// key: chatID → text → {users, lastTs}（时间窗口内防误伤 + 定期清理防泄漏）
// 08-09 P2 修复：旧实现是纯计数器（同文案 1 小时内任意第 3 次发送即触发，不分用户）——
// 单个正常用户 1 小时内重发同一段内容 3 次（重发公告/网络抖动）会无投票直接封禁+跨群同步。
// 现改为按用户去重：同一文案由 ≥3 个**不同用户**在窗口内发送才算刷屏（与规则 R8 语义一致）。
var (
	crossDupMu    sync.Mutex
	crossDupCount = map[int64]map[string]*crossDupEntry{}
)

type crossDupEntry struct {
	users  map[int64]int64 // userID -> 最近一次发送时间；只统计滚动窗口内的不同用户
	lastTs int64
}

const crossDupMinLen = 8        // 最短计入长度
const crossDupLimit = 3         // 达到该人数视为刷屏
const crossDupWindow = 3600     // 时间窗口：1 小时内同文案多人发送才算刷屏
const crossDupMaxEntries = 5000 // 防泄漏上限：超出清空最旧一半

// markCrossUserDup 记录文案（按用户去重），返回是否已达刷屏阈值（≥3 个不同用户）。
func markCrossUserDup(chatID int64, userID int64, text string) bool {
	return markCrossUserDupWithKey(chatID, userID, canonicalDupKey(text))
}

func markCrossUserDupWithKey(chatID int64, userID int64, text string) bool {
	if utf8.RuneCountInString(text) < crossDupMinLen {
		return false
	}
	now := time.Now().Unix()
	crossDupMu.Lock()
	defer crossDupMu.Unlock()

	if crossDupCount[chatID] == nil {
		crossDupCount[chatID] = map[string]*crossDupEntry{}
	}

	e := crossDupCount[chatID][text]
	if e == nil {
		e = &crossDupEntry{users: map[int64]int64{}}
	}
	cutoff := now - crossDupWindow
	for uid, seenAt := range e.users {
		if seenAt < cutoff {
			delete(e.users, uid)
		}
	}
	e.users[userID] = now
	e.lastTs = now
	crossDupCount[chatID][text] = e

	// 防泄漏：条目超上限时清空过期项
	if len(crossDupCount[chatID]) > crossDupMaxEntries {
		for k, v := range crossDupCount[chatID] {
			if now-v.lastTs > crossDupWindow {
				delete(crossDupCount[chatID], k)
			}
		}
	}

	return len(e.users) >= common.GetEffectivePolicy(chatID).Behavior.CrossUserBanCount
}

// ── 跨群同文案协同检测（08-11 R56 实锤：有号做演员涞 5 账号 4 群 25 分钟轮发）──
//
// 背景：垃圾号分群行动时，同文案在**多个不同群**由**多个不同账号**重复发送——
// 这是协调行动的钢铁信号（用户原话：「这么多群里重复出现这种话就不奇怪吗」）。
// 既有层的盲区：
//   - markCrossUserDup（crossDup）按 chatID 分桶 + minLen=8——单群统计且 6 字文案
//     直接不计入（08-11 有号做演员涞=6字，广州/上海×2/北京/郑州 全漏）；
//   - recordCrossGroupShort 只统计超短词（≤4 字），6 字文案不进；
//   - fwdGlobalSameTextBan 只覆盖**转发**场景（本家族是直接发送，非转发）；
//   - R55 新号短词投票只到 4 字，6 字文案（有号做演员涞/睡后收太香了/真后悔没早到/
//     进群演个二十 全是 6 字）直接跳过短词链 → 静默交 AI（qwen 403 挂掉→备胎
//     deepseek 判 normal 1.00）→ 放行留群（实锤 5 条）。
//
// 规则：归一化文本在 1h 窗口内被 ≥2 个**不同群**的 ≥2 个**不同账号**发送 →
//   - ≥3 个不同账号 → 直接封禁+跨群同步（与 crossDup/fwdGlobalSameTextBan 的
//     3 人阈值一致；本家族 5 账号 4 群，第 3 个账号即触发，后发账号全拦）；
//   - 恰好 2 个账号 → 删消息+禁言+投票（拿不准就投票，用户规则；消息不留群）。
//
// 防误伤：<5 字 / 短词白名单 / 纯数字 不计入（防「早安/收到」等正常跨群闲聊）；
// 与 crossDup 互补：单群多人刷屏走 crossDup（≥3 人直封），跨群多人同文案走本层。
var (
	campaignMu    sync.Mutex
	campaignTexts = map[string]*campaignEntry{}
)

type campaignEntry struct {
	// participants keeps per-user/per-group timestamps so each observation can
	// expire independently inside the rolling campaign window.
	participants map[int64]map[int64]int64 // userID -> chatID -> lastSeen
	lastTs       int64
}

const campaignMinRunes = 5 // 最短计入长度（跨群重复比单群强，允许比 crossDup 短）
const campaignWindow = 3600
const campaignVoteUsers = 2 // ≥2 账号 + ≥2 群 → 删+禁言+投票
const campaignBanUsers = 3  // ≥3 账号 + ≥2 群 → 直接封禁（跨群同步）
const campaignMaxEntries = 2000

// markCrossGroupCampaign 记录归一化同文案（按账号去重，跨群聚合），
// 返回 (tier, users, chats)：tier 0=未达阈值 1=删+投票 2=直接封禁。
func markCrossGroupCampaign(userID, chatID int64, text string) (int, int, int) {
	return markCrossGroupCampaignWithKey(userID, chatID, canonicalDupKey(text))
}

func markCrossGroupCampaignWithKey(userID, chatID int64, text string) (int, int, int) {
	runes := utf8.RuneCountInString(text)
	if runes < campaignMinRunes || shortWhitelist[text] || isAllDigits(text) {
		return 0, 0, 0
	}
	now := time.Now().Unix()
	campaignMu.Lock()
	defer campaignMu.Unlock()

	e := campaignTexts[text]
	if e == nil {
		e = &campaignEntry{participants: map[int64]map[int64]int64{}}
	}
	cutoff := now - campaignWindow
	for uid, chats := range e.participants {
		for cid, seenAt := range chats {
			if seenAt < cutoff {
				delete(chats, cid)
			}
		}
		if len(chats) == 0 {
			delete(e.participants, uid)
		}
	}
	if e.participants[userID] == nil {
		e.participants[userID] = map[int64]int64{}
	}
	e.participants[userID][chatID] = now
	e.lastTs = now
	campaignTexts[text] = e

	// 防泄漏：条目超上限时清空过期项
	if len(campaignTexts) > campaignMaxEntries {
		for k, v := range campaignTexts {
			if now-v.lastTs > campaignWindow {
				delete(campaignTexts, k)
			}
		}
	}

	users, chats := campaignParticipantCounts(e.participants)
	if users >= common.GetEffectivePolicy(chatID).Behavior.CrossUserBanCount && chats >= 2 {
		return 2, users, chats
	}
	if users >= campaignVoteUsers && chats >= 2 {
		return 1, users, chats
	}
	return 0, users, chats
}

func campaignParticipantCounts(participants map[int64]map[int64]int64) (int, int) {
	chats := make(map[int64]struct{})
	for _, userChats := range participants {
		for chatID := range userChats {
			chats[chatID] = struct{}{}
		}
	}
	return len(participants), len(chats)
}

// ResetCrossGroupCampaignForTest 清空跨群同文案状态（跨包测试夹具可用；生产勿用）。
func ResetCrossGroupCampaignForTest() { resetCrossGroupCampaign() }

// resetCrossGroupCampaign 清空跨群同文案状态（仅测试用）
func resetCrossGroupCampaign() {
	campaignMu.Lock()
	defer campaignMu.Unlock()
	campaignTexts = map[string]*campaignEntry{}
}

// countMeaninglessShort 统计该用户最近历史中的无意义超短消息数
// （y/n/！ 等，换字符试探也累计，防换字规避）
func countMeaninglessShort(chatID int64, userID int64) int {
	h := getHistory(chatID, userID)
	n := 0
	for _, t := range h {
		if isMeaninglessShort(t) {
			n++
		}
	}
	return n
}
