package moderation

import (
	"fmt"
	"html"
	"log"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
	"tg-go-bot/internal/telemetry"
	"tg-go-bot/internal/tgapi"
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
	// 修正原因：isolatedBare（R19 孤立白名单短词→投票）依赖 histLen==1 判定「账号首条」——
	// 4h 过短会让「半天后回来的正常用户」首条白名单短词（在呢/我在）被误判为孤立试探。
	// 24h 覆盖跨夜归来的正常用户，且不影响清扫（48h 清扫仍限制内存上界）。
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
	users  map[int64]bool // 窗口内发送过该文案的用户集合
	lastTs int64
}

const crossDupMinLen = 8        // 最短计入长度
const crossDupLimit = 3         // 达到该人数视为刷屏
const crossDupWindow = 3600     // 时间窗口：1 小时内同文案多人发送才算刷屏
const crossDupMaxEntries = 5000 // 防泄漏上限：超出清空最旧一半

// markCrossUserDup 记录文案（按用户去重），返回是否已达刷屏阈值（≥3 个不同用户）。
func markCrossUserDup(chatID int64, userID int64, text string) bool {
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
	if e == nil || now-e.lastTs > crossDupWindow {
		e = &crossDupEntry{users: map[int64]bool{}} // 超出窗口重置（新窗口从当前用户重新计数）
	}
	e.users[userID] = true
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
	users  map[int64]bool // 窗口内发过该文案的不同账号
	chats  map[int64]bool // 涉及的不同群
	lastTs int64
}

const campaignMinRunes = 5 // 最短计入长度（跨群重复比单群强，允许比 crossDup 短）
const campaignWindow = 3600
const campaignVoteUsers = 2 // ≥2 账号 + ≥2 群 → 删+禁言+投票
const campaignBanUsers = 3  // ≥3 账号 + ≥2 群 → 直接封禁（跨群同步）
const campaignMaxEntries = 2000

// markCrossGroupCampaign 记录归一化同文案（按账号去重，跨群聚合），
// 返回 (tier, users, chats)：tier 0=未达阈值 1=删+投票 2=直接封禁。
func markCrossGroupCampaign(userID, chatID int64, text string) (int, int, int) {
	runes := utf8.RuneCountInString(text)
	if runes < campaignMinRunes || shortWhitelist[text] || isAllDigits(text) {
		return 0, 0, 0
	}
	now := time.Now().Unix()
	campaignMu.Lock()
	defer campaignMu.Unlock()

	e := campaignTexts[text]
	if e == nil || now-e.lastTs > campaignWindow {
		e = &campaignEntry{users: map[int64]bool{}, chats: map[int64]bool{}}
	}
	e.users[userID] = true
	e.chats[chatID] = true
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

	users, chats := len(e.users), len(e.chats)
	if users >= common.GetEffectivePolicy(chatID).Behavior.CrossUserBanCount && chats >= 2 {
		return 2, users, chats
	}
	if users >= campaignVoteUsers && chats >= 2 {
		return 1, users, chats
	}
	return 0, users, chats
}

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

// isSelfBot 判断消息是否来自机器人自己（缓存 ID，避免每条消息都调 GetMe）
var (
	selfIDMu  sync.Mutex
	selfID    int64
	selfIDSet bool
)

func isSelfBot(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) bool {
	if msg.From == nil || !msg.From.IsBot {
		return false
	}
	selfIDMu.Lock()
	defer selfIDMu.Unlock()
	if !selfIDSet {
		if me, err := bot.GetMe(); err == nil {
			selfID = me.ID
			selfIDSet = true
		}
	}
	return selfIDSet && msg.From.ID == selfID
}

// ── 处理群消息 ────────────────────────────────────────────

// HandleGroupMessage 处理群消息审核
func HandleGroupMessage(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) bool {
	chatID := msg.Chat.ID
	if msg.From == nil {
		// channel post / 匿名管理员，跳过
		return false
	}
	userID := msg.From.ID
	// 已知管理员是审核链的硬边界：任何归一化、特殊词、学习缓存和删除动作之前先豁免。
	// 管理员名单由低频全量扫描 + ChatMember 事件维护；身份未命中时不再逐条访问 Telegram，
	// 按普通成员继续审核，避免网络抖动把整条审核链 fail-open。用户明确接受“身份未确认可删除”。
	isAdmin, adminKnown := isChatAdmin(bot, chatID, userID)
	if adminKnown && isAdmin {
		// A safe administrator message may still explicitly mention Agent.
		return false
	}
	if !adminKnown {
		incStats(&statsAdminUnknown)
	}
	// 08-09 5.1：记录机器人首次见到该用户的时间（账号年龄信号，新号+试探=实锤）
	ensureProbeStateLoaded()
	recordFirstSeenInChat(chatID, userID)
	// 媒体消息（图片/视频等）的正文在 caption 里，必须一并纳入审核——大量广告把正文放图片 caption（如「🔥TG号：+1美国0.2…」），只读 Text 会整个漏掉
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		text = strings.TrimSpace(msg.Caption)
	}
	// 转发/引用评论（08-06）：把被引用内容并入判定（垃圾号引用广告再评论短词，单看评论漏检）
	text = mergeReplyText(text, msg.ReplyToMessage)
	rawText := text // 归一化前原文：生僻字试探规则必须在变体字被替换前判断（偭復仩→偭复上）
	// 混淆归一化（R1）：剥离 CJK 间分隔符（./·/空格/emoji/零宽），
	// 后续 关键词/贝叶斯/重复检测/跨用户重复/联合评分/AI 全部用归一化文本（免.税→免税）
	text = normalizeForDetection(text)
	// 08-06 R22：插字变体兜底（用户转发实锤「兼 职」；但 兼+职/兼1职/兼¥职/兼①职 等
	// 数字/符号/货币/序号 插字属 Symbol 类，normalizeForDetection 剥不掉（只剥标点/空白/
	// 零宽/emoji）→ 3 字以上进不了短词试探分支 → 静默交 AI 判 normal（老病重演）。
	// 兜底：剥离 CJK 间一切非 CJK 后命中已知试探词族且 ≤2 字 → 直接用剥离后文本走短词试探。
	// 3 字以上剥离结果（深圳1号→深圳号）不满足 <3 条件，不影响正常文本判定。
	if pt := collapseCJKText(text); pt != text && utf8.RuneCountInString(pt) < 3 && isProbeCandidate(pt) {
		text = pt
	}

	// 懒初始化贝叶斯分类器（首次审核时加载内置样本）
	BayesInit()

	// 检查审核是否开启（R38：开关归一到 common.GroupPrefs，/modoff 持久化）
	if !common.IsModerationEnabled(chatID) {
		return false
	}
	settings := common.GetEffectivePolicy(chatID)
	incStats(&statsMessages)
	startedAt := time.Now()
	defer func() { observeHandlerDuration(time.Since(startedAt)) }()

	// 获取用户显示名（昵称 FirstName + @用户名）——垃圾号昵称常就是引流广告本体（如「糖果罐ペ 口暴 69 蛇纹」），必须一起分析
	displayName := msg.From.FirstName
	userName := displayName
	if msg.From.UserName != "" {
		userName = displayName + " (@" + msg.From.UserName + ")"
	}

	// ── 特殊短词策略（导航→回复 / 签到·在·箜闲→删除+警告+昵称/简介审核） ──
	// 08-08 用户实测：管理员/群主消息被整体跳过导致「导航/签到」零响应——
	// 特殊词处理是非惩罚性的（回复 / 删除+警告），提前到管理员检查之前，
	// 管理员（含群主自测）也能看到效果；其余审核链对管理员保持豁免。
	if handleSpecialWord(bot, msg, chatID, userID, userName, text) {
		return true
	}

	// 管理员检查已经在入口完成；此后所有分支均可安全执行删除或处罚。

	// 解封、解禁、申诉等产品帮助问句不是垃圾信号。事故复盘：机器人曾把“机器人首次
	// 见到”误当成 Telegram 注册时间，再由 3-6 字孤立首条规则删除“怎么解封”，并把
	// 误判写回 spam_model。帮助意图在任何学习缓存和新人规则前放行，阻断再次污染。
	if isModerationHelpQuery(text) {
		log.Printf("[帮助意图] %s(%d) in %s -> 放行 | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 40))
		return false
	}

	// ── 投票/社区裁决回灌（08-09 R50 用户指令：投完票裁决结果要更新规则）──
	// 投票（管理员一票或群友 3 票）确认垃圾/正常后，裁决结果直接沉淀为规则：
	//   判垃圾 → 文案入 VoteSpamWords、账号入 VoteSpamUsers（持久化），
	//             同文案/同账号后续消息直接封禁，不再重复投票（这是「减少投票」
	//             的关键——每个投票裁决都在训练规则，垃圾号家族同文案/同账号复用被直封）；
	//   判正常 → 文案入 VoteNormalWords，同文案后续直接放行，不再打扰。
	// 优先级：管理员判定长期记忆（handleAdminVerdict，人工权威）> 本函数（社区裁决回灌）
	// > 其余判定链。放在变体先删之前：确认垃圾账号发任何消息（含变体）都直接封禁。
	if handleVoteConfirmed(bot, msg, chatID, userID, userName, text) {
		return true
	}

	// ── 变体消息先删后判（08-09 R49 用户规则：变体=规避意图信号，消息不留群）──
	// 变体信号：零宽字符 / 圈号数字 / 罕见异体谐音字（不含正常繁体——台湾群繁体正常）。
	// 08-10 R51 扩展：数字混淆（财务大写数字 壹贰叁/字母 o 代 0：壹日2oo0）同属规避意图信号。
	// 删除非惩罚（可重发），管理员豁免（放管理员检查之后）；删除后继续走完整判定链
	// （关键词/联合评分/贝叶斯/R48 账号签名/AI），封禁与否由判定链决定——
	// 即使 AI 判 normal 变体消息也不残留群内（此前 面附/可任意姿势/气质少妇一③⑧⑧ 等
	// 变体文案被 AI normal 1.00 放行留群，正是本规则要消除的）。
	if isVariantEvasion(rawText) || hasNumeralEvasion(rawText) {
		log.Printf("[变体先删] %s(%d) in %s 变体消息已删除（判定中） | %s",
			userName, userID, common.GetGroupName(chatID), truncate(rawText, 30))
		deleteMessageWithRetry(bot, chatID, msg.MessageID)
	}

	// ── 招嫖账号签名直封（08-09 R48 用户规则：总结规律/提取共性——词汇会变，账号不会）──
	// 规律总结（R40-R47 全部漏判的共同点）：招嫖号 = 新注册号（7 天轮换）+ 简介含联系方式
	// （联系/私聊+@或t.me，bScore≥20）+ 昵称含人设/服务/联系词（学妹/少妇/兼职/单亲妈妈/
	// 点简介/可约/上门/网课…）+ 发无上下文孤立广播消息（首条即广告）。内容词汇无限翻新
	// （大一外出/无定不催/可任意姿势/风里雨里崽崽等你/不催钟…），逐词补漏不可持续；
	// 账号签名（新号+昵称+简介）才是稳定特征，能判定一切新词汇。
	// 判定分级（拿不准的走投票，防正常新用户误伤）：
	//   uScore≥50（昵称含 服务/联系 组合特征，如 点简介联系/崽崽兼职学妹）  → 直封
	//   bScore≥35（简介 联系+t.me+@ 组合实锤）                             → 直封
	//   bScore≥20 && uScore≥20（昵称人设 + 简介引流）                      → 直封
	//   bScore≥20（仅简介引流信号）                                        → 直封（R50 升级：原投票）
	uScore, uReasons := usernameScore(userName)
	// 当前消息尚未入历史：len==0 为首条、==1 为次条（允许 首条正常/次条广告 的漏斗）
	preHistLen := len(getHistory(chatID, userID))
	repeatCount := countRepeats(chatID, userID, text)
	if isNewcomerOrYoungInChat(bot, chatID, userID) && msg.ReplyToMessage == nil && preHistLen <= 1 {
		_, bScore, _ := resolveBioForUncertain(bot, userID, text, preHistLen, uScore, repeatCount, isForwarded(msg))
		switch {
		case uScore >= 50:
			log.Printf("[招嫖账号签名] %s(%d) in %s 新号+昵称实锤(U%d) -> 封禁 | %s",
				userName, userID, common.GetGroupName(chatID), uScore, truncate(text, 30))
			handleSpam(bot, msg, chatID, userID, userName, text, "ad", repeatCount)
			return true
		case bScore >= 35:
			log.Printf("[招嫖账号签名] %s(%d) in %s 新号+简介实锤(B%d) -> 封禁 | %s",
				userName, userID, common.GetGroupName(chatID), bScore, truncate(text, 30))
			handleSpam(bot, msg, chatID, userID, userName, text, "ad", repeatCount)
			return true
		case bScore >= 20 && uScore >= 20:
			log.Printf("[招嫖账号签名] %s(%d) in %s 新号+昵称人设(U%d)+简介(B%d) -> 封禁 | %s",
				userName, userID, common.GetGroupName(chatID), uScore, bScore, truncate(text, 30))
			handleSpam(bot, msg, chatID, userID, userName, text, "ad", repeatCount)
			return true
		case bScore >= 20:
			// 08-09 R50 升级：新号+简介引流信号 直封，不再投票。
			// 依据（用户指令「投票那些基本上都是要封禁的」）：日志实锤——08-08 以来
			// 简介引流投票路径 100% 封禁（宋初雪/辣/萱/杏儿/樱岛/苏丽丽 等全部被确认封禁，
			// 无一次判正常），投票只是走过场；简介含联系方式（联系/私聊+@/t.me，B20-34）
			// 已是稳定引流信号，叠加 新号+非回复+首条/次条孤立广播 三重上下文，正常新用户
			// 误判概率极低。误伤兜底：申诉系统 + 管理员解封。
			log.Printf("[招嫖账号签名] %s(%d) in %s 新号+简介信号(B%d) -> 直封(R50) | %s",
				userName, userID, common.GetGroupName(chatID), bScore, truncate(text, 30))
			handleSpam(bot, msg, chatID, userID, userName, text, "ad", repeatCount)
			return true
		}
	}

	// ── 转发消息回复者监测（08-08 用户规则：对回复转发消息的人重点监测昵称/简介，发现问题封禁）──
	// 放管理员检查之后：封禁属惩罚性动作，管理员豁免（TG 也无法封禁管理员）。
	// 无违规 → 返回 false 继续走正常审核链。
	if auditReplyToForward(bot, msg, chatID, userID, userName, text) {
		return true
	}

	// 只跳过机器人自己；其他 bot 消息正常审核（大量广告 bot 在群里发垃圾）
	if isSelfBot(bot, msg) {
		return true
	}

	// ── 联系人名片检测 ──
	if msg.Contact != nil {
		contactName := msg.Contact.FirstName + msg.Contact.LastName
		phone := msg.Contact.PhoneNumber
		log.Printf("[审核] 联系人分享 %s(%d) 在 %s -> 直接拦截 | %s %s",
			msg.From.FirstName, userID, common.GetGroupName(chatID), contactName, phone)

		userName := msg.From.FirstName
		if msg.From.UserName != "" {
			userName = "@" + msg.From.UserName
		}
		handleSpam(bot, msg, chatID, userID, userName, "[联系人名片] "+contactName+" "+phone, "ad", 0)
		return true
	}

	// ── 转发刷屏检测（08-03 用户反馈：垃圾号换号大量转发其他群消息，文本无敏感词）──
	// 转发动作本身是行为信号：短时间窗口内转发过多 / 多账号轮换转发 → 删+警告，二次触发封禁。
	// 放在空文本检查之前：转发图片/视频（无 Text/Caption）也必须过行为检测。
	if checkForwardFlood(bot, msg, chatID, userID, text) {
		return true
	}

	// 只处理文本消息
	if text == "" {
		// 空文本（纯图片/视频/文件）转发：广告号换账号批量转发其他群媒体无文字时，
		// 文本/关键词/AI 检测天然盲区，转发行为是唯一信号——
		// 同账号 10 分钟窗口内 ≥2 条空文本转发 → 删+警告（正常用户偶尔转 1 条图片不受影响）
		if isForwarded(msg) && emptyForwardCount(userID) >= emptyFwdWarn {
			userName := msg.From.FirstName
			if msg.From.UserName != "" {
				userName = userName + " (@" + msg.From.UserName + ")"
			}
			log.Printf("[转发媒体] %s(%d) in %s 批量转发空文本媒体(%d条) -> 删除+警告 | %s",
				userName, userID, common.GetGroupName(chatID), emptyForwardCount(userID), truncate(msg.From.FirstName, 20))
			handleWarn(bot, msg, chatID, userID, userName, "[转发媒体]", "检测到批量转发媒体消息，已删除。请勿转发广告/垃圾内容。")
		}
		return true
	}

	// 消息是否包含发送者本人昵称/用户名（自我引流：广告文案里带自己名字 = 自卖实锤）
	nameInText := containsOwnName(text, msg.From.FirstName, msg.From.UserName)

	// ── 转发 + 无意义短词实锤（08-05 用户规则）──
	// 垃圾号转发其他群消息、转发文本是无意义短词（洗咪/好做/在岗 实测）——
	// 转发动作 + 超短无意义文本 = 强垃圾签名：已知试探词哪怕只发一条也直接封禁；
	// 其他超短非白名单词（拿不准）→ 禁言 + 群友投票，不静默放行。
	if checkForwardedProbe(bot, msg, chatID, userID, userName, text) {
		return true
	}

	// ── 管理员判定长期记忆（人工权威最优先，R26/R28）──
	if handleAdminVerdict(bot, msg, chatID, userID, userName, text, 0) {
		return true
	}

	// ── 跨用户重复文案检测：≥3 个不同用户发送同文案 → 刷屏垃圾，直接封禁 ──
	// 08-09 顺序修正：置于 AI 判定缓存之前——跨用户重复是「多人协调」信号（R8），
	// 与单条内容判定无关；此前 AI normal 判定被缓存后，第 2/3 个同文案用户直接命中
	// 缓存放行，跨用户层永远不触发（黑盒测试实锤：需 AI uncertain 才绕过缓存）。
	if markCrossUserDup(chatID, userID, text) {
		log.Printf("[跨用户重复] %s(%d) in %s 文案已刷屏 -> 封禁 | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 40))
		handleSpam(bot, msg, chatID, userID, userName, text, "ad", 0)
		return true
	}

	// ── 跨群同文案协同封禁（08-11 R56 实锤：有号做演员涞 5 账号 4 群 25 分钟轮发）──
	// 同文案在 ≥2 个不同群被 ≥2 个不同账号 1h 内发出 = 分群行动的协调信号（用户规则：
	// 这么多群里重复出现这种话直接封禁）。置于 AI 判定缓存之前（同 R8 跨用户重复教训：
	// 缓存命中会绕过协调信号）。归一化文本匹配（涞→来/叚→假/2ooo→2000 变体互通）。
	// 消息先删（不留群，用户规则「不要他妈的再出现了」），再按阈值投票或封禁。
	campaignRisk := campaignRiskText(text)
	if tier, users, chats := markCrossGroupCampaign(userID, chatID, text); tier > 0 {
		log.Printf("[跨群同文案] %s(%d) in %s 协同刷屏(账号%d/群%d) -> %s | %s",
			userName, userID, common.GetGroupName(chatID), users, chats,
			map[int]string{1: "删+禁言+投票", 2: "封禁"}[tier], truncate(text, 40))
		if tier >= 2 {
			handleSpam(bot, msg, chatID, userID, userName, text, "ad", 0)
		} else {
			// 删除后再投票：投票确认正常自动解禁言（禁言+投票由 startVoteFlow 完成，
			// 但它不删消息——先删，避免垃圾文案在投票期间残留群内）
			deleteMessageWithRetry(bot, chatID, msg.MessageID)
			startVoteFlow(bot, msg, chatID, userID, userName, text, text, len(getHistory(chatID, userID)), 0, 0, isForwarded(msg), "跨群同文案")
		}
		return true
	}

	// ── AI 判定缓存：同文案已被检测过 → O(1) 直接按缓存判定（不重复调 AI） ──
	if handleCachedVerdict(bot, msg, chatID, userID, userName, text, 0) {
		return true
	}

	// ── SimHash 近似重复：与已知垃圾文案指纹相似（改字/加 emoji 变体）→ 拦截 ──
	if isSimilarToKnownSpam(text) {
		log.Printf("[SimHash] %s(%d) in %s 近似垃圾变体 -> 拦截 | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 40))
		handleSpam(bot, msg, chatID, userID, userName, text, "ad", 0)
		return true
	}

	// 记录消息历史
	addToHistory(chatID, userID, text)

	// 重复消息检测（repeatCount 已在 R48 账号签名处按当前消息前历史计算，此处重算含本条）
	repeatCount = countRepeats(chatID, userID, text)

	// 获取历史消息（含本条）
	hist := getHistory(chatID, userID)

	// ── 超短消息多账号轮换统计（试探模式信号，08-03 实锤 Dv/Salma/Tukaram/Piyush 轮发）──
	rotUsers, rotTexts, rotActive := recordShortRotation(chatID, userID, text)
	// 08-09 5.2：跨群行为聚合——同一账号 30 分钟内在 ≥2 个不同群发超短非白名单词
	// （垃圾号分群轮换，per-chat 全是孤立首条；本群 + 其他群叠加 = 全局轮换信号）
	crossGroupActive := false
	if isShortProbeText(text) {
		crossGroupActive = recordCrossGroupShort(userID, chatID)
	}
	shortCount := countShortMessages(chatID, userID)

	// ── 本地关键词快判（AC 自动机，O(文本长度)，同步不阻塞） ──
	var kwResult *common.AnalysisResult
	if settings.Moderation.Keywords {
		kwResult = localKeywordMatch(text)
	}

	// ── 数字混淆日入金额直封（08-10 R51 实锤：壹日2oo0 北京 Basir×3/Kalvn AI normal 1.00 放行）──
	// 招嫖/刷单/博彩引流的「日入X元」话术用财务大写数字+字母 o 代 0 规避检测：
	//   壹日2oo0=一日2000、1天壹OoO=一天1000、壹OoO=1000（壹 充当首位 1）
	// 数字混淆（壹/贰/兲/o代0）= 规避意图铁证——正常用户写金额绝不会用财务大写或字母 o，
	// 叠加归一化后的日入金额结构（一日/一天/每日/每天/N天 + 3 位以上数字或 X万/千）→ 实锤直封。
	// 同族 充电宝投放每日壹万看竹叶（竹叶=主页）/充电宝招人一兲壹萬看蒹介（蒹介=简介）由关键词
	// 看竹叶/看蒹介/充电宝投放/充电宝招人 覆盖（normalize 電→电/萬→万 后简繁统一命中）。
	// 规则卫生：无混淆的「一天2000」（正常工资/报价询问）不在此直封——交 AI/简介链路，
	// 防误伤；obfuscatedIncomeRe 仅在本层使用（已要求混淆信号），不进词表/短词/试探表。
	if hasNumeralEvasion(rawText) && obfuscatedIncomeRe.MatchString(text) {
		if kwResult == nil || kwResult.Confidence < 0.90 {
			kwResult = &common.AnalysisResult{Category: "ad", Confidence: 0.90}
		}
	}
	// 转发消息内容重点检测（08-07 用户规则：垃圾号用多个账号转发自己频道的内容，
	// 转发的内容本身就是违规本体——重点检测转发的消息，他就是靠转发规避直接发送被拦）：
	//   ≥0.85 → 直接封禁（与普通消息一致）；0.5-0.85 中置信 → 禁言+投票，
	//   不静默交 AI（AI 对转发偏宽松「正常用户转发则放行」正是漏检主因）
	if kwResult != nil && isForwarded(msg) {
		if kwResult.Confidence >= 0.85 {
			log.Printf("[转发关键词] hit: %s (%.2f) | %s", kwResult.Category, kwResult.Confidence, truncate(text, 40))
			handleSpam(bot, msg, chatID, userID, userName, text, kwResult.Category, repeatCount)
			return true
		}
		if kwResult.Confidence >= 0.5 {
			// uScore 在此分支尚未计算（联合评分在下方），传 0：isForward=true 已足够触发简介拉取
			startVoteFlow(bot, msg, chatID, userID, userName, "[转发] "+text, text, len(hist), 0, repeatCount, true, "转发关键词")
			return true
		}
	}
	if kwResult != nil && kwResult.Confidence >= 0.85 {
		log.Printf("[关键词快速] hit: %s (%.2f) | %s", kwResult.Category, kwResult.Confidence, truncate(text, 40))
		handleSpam(bot, msg, chatID, userID, userName, text, kwResult.Category, repeatCount)
		return true
	}
	// 08-12 R60：中置信关键词（0.50-0.85，暧昧约人暗语 微醺/合得来/处对象 等难定罪类）
	// + 可疑上下文（新号/孤立首条/重复/昵称可疑）→ 禁言+投票，不静默交 AI 也不直封。
	// 用户规则：这类消息标准处理是发起投票等结果，处理不好容易误伤——投票档天然防误伤
	// （确认正常自动解禁言）；转发路径已在上面单独处理（转发本身即强信号）。
	if kwResult != nil && kwResult.Confidence >= 0.5 &&
		(isNewcomerOrYoungInChat(bot, chatID, userID) || len(hist) <= 1 || repeatCount >= 2 || uScore >= 35) {
		log.Printf("[中置信关键词] %s(%d) in %s hit %s %.2f + 可疑上下文(新号%v/孤立%v/重复%d/U%d) -> 禁言+投票 | %s",
			userName, userID, common.GetGroupName(chatID), kwResult.Category, kwResult.Confidence,
			isNewcomerOrYoungInChat(bot, chatID, userID), len(hist) <= 1, repeatCount, uScore, truncate(text, 30))
		startVoteFlow(bot, msg, chatID, userID, userName, text, text, len(hist), uScore, repeatCount, isForwarded(msg), "中置信关键词+可疑上下文")
		return true
	}

	// 太短的消息跳过 AI（本地规则已检查过）
	// ── 联合评分（用户名 + 内容，本地算法，不耗 AI）──
	// uScore 已在 R48 账号签名处提前计算（同一变量），此处直接复用。
	cScore, cReasons, persona := contentScore(text, kwResult, repeatCount, nameInText)

	// 个人简介不在本处拉取（08-07 用户规则：能直接判断的直接处理，不用拉简介）——
	// 简介只在「拿不准」的路径（交 AI 前 / 发起投票前）经 resolveBioForUncertain 懒拉取。

	// ── 生僻字试探通用规则（L2 字符频率机制，1-4 字）──
	// 全生僻字超短（轲抈/偭复/仩復/偭復仩…）→ 试探；白名单合法生僻词（邂逅/璀璨）不误伤。
	// 换词试探：同账号累计 ≥2 次（probe_state 持久化，跨重启）→ 封禁（R9 首次仅警告）
	if level, ok := rareProbeLevel(rawText); ok {
		probeN := bumpProbe(userID)
		if probeN >= settings.Behavior.ProbeBanCount || uScore >= 60 || repeatCount >= 2 {
			log.Printf("[生僻试探] %s(%d) in %s -> 封禁(L%d 累计%d) | %s", userName, userID, common.GetGroupName(chatID), level, probeN, truncate(text, 20))
			handleSpam(bot, msg, chatID, userID, userName, text, "ad", repeatCount)
		} else {
			handleWarn(bot, msg, chatID, userID, userName, text, "消息疑似垃圾试探内容（生僻字组合），已删除并提醒。")
		}
		return true
	}

	// 太短的消息：命中敏感短词 → 按用户名联动处理；无意义超短（试探）→ 重复/可疑则删+警告
	if utf8.RuneCountInString(text) < 3 {
		if isShortSensitive(text) {
			if uScore >= 60 || repeatCount >= 2 {
				// 短敏感词 + 昵称/用户名高度可疑，或重复发送（第3次起）→ 封禁
				log.Printf("[短词敏感] %s(%d) -> 封禁 | %s | U=%d repeat=%d", userName, userID, truncate(text, 20), uScore, repeatCount)
				handleSpam(bot, msg, chatID, userID, userName, text, "ad", repeatCount)
			} else {
				// 短敏感词 + 一般可疑/正常 → 删除 + 警告提醒（防误伤）
				handleWarn(bot, msg, chatID, userID, userName, text, "消息疑似敏感内容")
			}
			return true
		}
		// 含规避用罕见字的超短消息（偭复/個朲 类，无需知道含义）→ 删+警告；重复/可疑账号封禁
		if containsVariantChar(text) {
			probeN := bumpProbe(userID)
			if uScore >= 60 || repeatCount >= 2 || probeN >= settings.Behavior.ProbeBanCount {
				log.Printf("[短词试探] %s(%d) in %s -> 封禁(罕见变体字 累计%d) | %s", userName, userID, common.GetGroupName(chatID), probeN, truncate(text, 20))
				handleSpam(bot, msg, chatID, userID, userName, text, "ad", repeatCount)
			} else {
				handleWarn(bot, msg, chatID, userID, userName, text, "消息疑似垃圾试探内容，已删除并提醒。")
			}
			return true
		}
		// 无意义超短消息（y/n/！ 等垃圾号试探，R7）：换字符规避按"同文案"计数会漏，
		// 改为按用户维度统计无意义短消息数——首次删+警告，第 2 条起封禁（试探刷屏）
		if isMeaninglessShort(text) {
			meaninglessCount := countMeaninglessShort(chatID, userID)
			probeN := bumpProbe(userID)
			if meaninglessCount >= 2 || probeN >= settings.Behavior.ProbeBanCount {
				log.Printf("[短词试探] %s(%d) in %s -> 封禁(无意义试探%d条 累计%d) | %s", userName, userID, common.GetGroupName(chatID), meaninglessCount, probeN, truncate(text, 20))
				handleSpam(bot, msg, chatID, userID, userName, text, "ad", repeatCount)
			} else {
				handleWarn(bot, msg, chatID, userID, userName, text, "消息疑似垃圾试探内容，已删除并提醒。")
			}
			return true
		}
		// 高度可疑账号（零宽/随机串/bot 昵称，U≥50）发任意超短消息 → 删+警告（垃圾号试探兜底）
		if uScore >= 50 {
			handleWarn(bot, msg, chatID, userID, userName, text, "消息疑似垃圾试探内容，已删除并提醒。")
			return true
		}
		// 超短试探词判定（08-03 实锤 Piyush/Dv/Salma/Tukaram 分群轮发「洗咪/好做」——
		// per-chat 轮换统计因分群行动失效，以用户级累计为主）：
		// 同一账号 72h 跨重启累计 ≥2 次试探短词，或群内多账号轮换活跃 → 封禁；
		// 首次试探只记入持久化计数，交给 AI 判定（正常短词 AI 放行不打扰）。
		// 08-05 避免误杀：仅「明确试探特征」的词（洗咪/好做/变体/无意义/敏感）计入计数，
		// 普通口语短词（去哪/笑死/谁啊）不再累计——此前正常用户说两次「去哪」就被封禁。
		// 08-07 上下文守卫：试探词（如 稳定）带回复上下文/有聊天历史 → 正常回应，交 AI；
		// 孤立首条+非回复 → 试探签名（垃圾号新号裸发无关联短词实锤：稳定/在嘟）。
		if isProbeCandidate(text) && isShortProbeText(text) && !probeContextGuard(text, len(hist), msg.ReplyToMessage != nil) {
			probeN := bumpProbe(userID)
			// 08-09 5.1：新账号（机器人首次见到 ≤7 天）+ 试探词 = 实锤，直接封禁——
			// 垃圾家族全是新注册号（栗子 6 马甲/广州签到 20+ 号），首条试探即封不留投票窗口；
			// 老账号不受影响（isNewcomerOrYoung=false），维持原「首次投票/累计封禁」节奏。
			newcomer := isNewcomerOrYoungInChat(bot, chatID, userID)
			if probeN >= settings.Behavior.ProbeBanCount || rotActive || newcomer || crossGroupActive {
				log.Printf("[短词试探] %s(%d) in %s 超短试探(累计%d/轮换%v/新号%v/跨群%v) -> 封禁 | %s",
					userName, userID, common.GetGroupName(chatID), probeN, rotActive, newcomer, crossGroupActive, truncate(text, 20))
				handleSpam(bot, msg, chatID, userID, userName, text, "ad", repeatCount)
				return true
			}
			// 08-06 用户规则：试探词首次出现（洗咪/好做/在岗 等色情/引流倾向词），
			// 不能确定 → 禁言 + 群友投票，不静默放行——此前「在🤝岗」首次被 AI 判 normal 0.85 直接放行（漏检实锤）。
			// 投票是社区裁决：确认则封禁，否认则解除禁言；试探词 2 次累计仍会封禁（上方逻辑）。
			startVoteFlow(bot, msg, chatID, userID, userName, text, text, len(hist), uScore, repeatCount, isForwarded(msg), "短词试探(试探词首次)")
			return true
		}
		// 08-06 用户规则：白名单短词 + 可疑群上下文 → 投票（「在呢」案例实锤）——
		// 「在呢」是正常回应词（白名单），单看无辜；但垃圾号在正常群轮发孤立短词是试探模式
		// （历史实锤：倩倩开课中/兔兔兼职开课/御姐💓 均发过「在呢有空」并被拦）。
		// 结合群上下文：群内多账号轮换（rotActive）/ 该账号有短词试探历史（shortCount/probeCount）/
		// 昵称可疑（uScore≥35）→ 发起群友投票，不静默交 AI（AI 判 normal 0.95 放行过）。
		// 08-06 R19 补丁：白名单短词 + 账号零历史孤立首条（非回复）同样走投票——
		// 垃圾号家族（酱宝儿🎀/清纯/丫头/妍妍酱）裸发「在呢/我在/在的」试探引流，本地规则与
		// AI 全放（AI 判 normal 0.95-1.00 实锤 3 次）。正常用户首条消息多为自我介绍或带上下文
		// 回复（回复正文会并入 text 变长），裸短词 + 零历史 + 非回复 = 试探签名。
		// 投票是社区裁决：确认则封禁，否认则解除禁言。
		// 08-06 R20 补丁：同账号连续重复同一短词 ≥3 次（AI 会无视重复信号，Sahil 洗饯×4
		// 实锤 normal 1.00）→ 也走投票，不静默放行。
		isolatedBare := isIsolatedBareWhitelist(text, len(hist), msg.ReplyToMessage != nil)
		// 08-06 R22：单字拆分试探——垃圾号把「兼 职」拆成 兼、职 两条单字发（单字不在
		// 任何词表/白名单，本地规则与 AI 全盲）。单 CJK 字 + 零历史 + 非回复 + 非白名单
		// + 非日常单字 = 试探签名：记试探 + 禁言投票（拿不准就投票，用户规则）。
		// 后续拆分单字（histLen≥2 不满足孤立条件）靠 probeCount>=1 / shortCount>=2 兜住。
		isolatedSingle := isIsolatedBareSingleCJK(text, len(hist), msg.ReplyToMessage != nil)
		if isolatedSingle {
			bumpProbe(userID)
			startVoteFlow(bot, msg, chatID, userID, userName, text, text, len(hist), uScore, repeatCount, isForwarded(msg), "单字拆分试探")
			return true
		}
		// 08-11 R55：新号 + 孤立首条 + 非白名单超短词 → 禁言+投票（不静默交 AI）。
		// 实锤：ExampleProbeUser(900000103) 北京新号首条「来人」全层漏 + AI(mimo挂→备胎) normal 1.00
		// 放行留群，11 分钟后发试探词「洗米」才被新号+试探封禁——词汇会变（点点/相符交流/
		// 来人/洗米 换着发），账号签名稳定（新号+孤立广播首条）；R48 简介/昵称干净时抓不到，
		// 需要内容无关的账号级兜底。已知试探词走上方直封；此处仅新号+孤立首条才投票
		// （老账号单条短词仍交 AI 放行，防「新人/报道」等正常首条误伤；拿不准就投票，
		// 用户规则——投票确认正常自动解禁言，累计 2 次升封禁）。
		if isNewcomerOrYoungInChat(bot, chatID, userID) && len(hist) == 1 && msg.ReplyToMessage == nil &&
			isShortProbeText(text) && utf8.RuneCountInString(text) >= 2 && !isAllDigits(text) {
			probeN := bumpProbe(userID)
			if probeN >= settings.Behavior.ProbeBanCount {
				log.Printf("[新号短词] %s(%d) in %s 新号孤立短词累计%d次 -> 封禁 | %s",
					userName, userID, common.GetGroupName(chatID), probeN, truncate(text, 20))
				handleSpam(bot, msg, chatID, userID, userName, text, "ad", repeatCount)
				return true
			}
			log.Printf("[新号短词] %s(%d) in %s 新号孤立首条短词 -> 禁言+投票 | %s",
				userName, userID, common.GetGroupName(chatID), truncate(text, 20))
			startVoteFlow(bot, msg, chatID, userID, userName, text, text, len(hist), uScore, repeatCount, isForwarded(msg), "新号孤立首条短词")
			return true
		}
		if rotActive || shortCount >= 2 || uScore >= 35 || probeCount(userID) >= 1 || isolatedBare || repeatCount >= 3 || crossGroupActive {
			startVoteFlow(bot, msg, chatID, userID, userName, text, text, len(hist), uScore, repeatCount, isForwarded(msg),
				fmt.Sprintf("短词+可疑上下文(轮换%v/短词%d/U%d/试探%d/孤立首条%v/重复%d/跨群%v)", rotActive, shortCount, uScore, probeCount(userID), isolatedBare, repeatCount, crossGroupActive))
			return true
		}
		// 过短不再盲目放行（08-03 实锤：Sumit/Ibran 轮换发「洗咪/好做」试探数小时全部漏网，
		// 生僻字/敏感词/无意义ASCII 本地规则全不命中）：交给 AI 凭直觉判定——
		// AI 能看到昵称+历史+评分（昵称×内容联合判定、无意义短词试探），正常短消息照常放行。
		// 拿不准 → 懒拉简介辅助（简介实锤则直接投票，否则 bio 随任务喂 AI）
		var bio string
		var bScore int
		var bReasons []string
		handled := false
		if settings.Moderation.Bio {
			bio, bScore, bReasons, handled = applyBioTier(bot, msg, chatID, userID, userName, text, len(hist), uScore, repeatCount, isForwarded(msg))
		}
		if handled {
			return true
		}
		if !settings.Moderation.AI {
			return false
		}
		submitAITask(&aiTask{
			bot:            bot,
			msg:            msg,
			chatID:         chatID,
			userID:         userID,
			userName:       userName,
			text:           text,
			history:        hist,
			kwHint:         kwResult,
			repeatCount:    repeatCount,
			uScore:         uScore,
			cScore:         cScore,
			uReasons:       uReasons,
			cReasons:       cReasons,
			rotationActive: rotActive,
			rotationUsers:  rotUsers,
			rotationTexts:  rotTexts,
			shortCount:     shortCount,
			isForward:      isForwarded(msg),
			nameInText:     nameInText,
			crossGroup:     crossGroupActive,
			campaignRisk:   campaignRisk,
			bioText:        bio,
			bioScore:       bScore,
			bioReasons:     bReasons,
			isNewcomer:     isNewcomerOrYoungInChat(bot, chatID, userID),
		})
		return true
	}

	// ── R56（已降级）：机器人“首次见到”不是 Telegram 注册时间，不能单独触发处罚。──
	// 08-11 实锤家族（有号做演员涞/睡后收太香了/真后悔没早到/进群演个二十）全是 6 字文案，
	// 而 R55 短词链嵌在 <3 字块内只覆盖 2 字——6 字文案整个跳过短词链 → 静默交 AI
	// （qwen3.6-35b-a3b 403→备胎 deepseek 判 normal 1.00）→ 放行留群（Ronny 郑州实锤）。
	// 与 R55 同构：新号+首条+非回复+3-6 字+非白名单+非数字 → 禁言+投票（拿不准就投票，
	// 用户规则；投票确认正常自动解禁言，累计 2 次升封禁）。已知试探词/关键词已在更上层
	// 直封；老账号/有历史/带回复/白名单/数字/7 字+ 不受影响。
	// 3-6 字消息继续进入本地规则/AI 状态机，不再因首次见到而直接处罚。

	// ── 乱码/无意义短消息检测（无法判定内容 → 删除 + 警告） ──
	if settings.Moderation.Garbage && isGarbageText(text) {
		handleGarbage(bot, msg, chatID, userID, userName, text)
		return true
	}

	if category, confidence, action := jointDecide(uScore, cScore, persona); action != "" {
		log.Printf("[联合评分] %s(%d) -> %s %.0f%% (%s) | U=%d C=%d | %s", userName, userID, category, confidence*100, action, uScore, cScore, truncate(text, 40))
		switch action {
		case "ban":
			// 双实锤：直接封禁
			handleSpam(bot, msg, chatID, userID, userName, text, category, repeatCount)
		case "vote":
			// 低置信：临时禁言 + 投票（不封禁群 → 降级为删除+警告）
			startVoteFlow(bot, msg, chatID, userID, userName, text, text, len(hist), uScore, repeatCount, isForwarded(msg), "联合评分vote")
		case "warn":
			// 风险中等：删除 + 警告提醒（不封禁，防误伤）
			handleWarn(bot, msg, chatID, userID, userName, text, "消息疑似违规，请核实后发送")
		}
		return true
	}

	// ── 朴素贝叶斯（概率统计）：语义级垃圾判定，命中已知垃圾特征模式 ──
	// 08-09 R41 精准修复：Score 是 bigram log-odds 求和，单个常用字 bigram（如 风口）被
	// 垃圾文本训练后即抬高正常句分数（实测「站在风口浪尖上的人」1.8 会误封禁）。
	// 增加最小证据量门槛（垃圾主导 bigram 数 ≥3）：真垃圾变体共享 3-8 个，
	// 正常文本只共享 0-2 个（分离度实测）。
	bayesScore, bayesEvidence := 0.0, 0
	if settings.Moderation.Bayes {
		bayesScore, bayesEvidence = BayesEvaluate(text)
	}
	if bayesScore > settings.Moderation.BayesBanScore && bayesEvidence >= settings.Moderation.BayesMinEvidence {
		log.Printf("[贝叶斯] %s(%d) -> 拦截 score=%.1f ev=%d | %s", userName, userID, bayesScore, bayesEvidence, truncate(text, 40))
		handleSpam(bot, msg, chatID, userID, userName, text, "ad", repeatCount)
		return true
	}
	if bayesScore > settings.Moderation.BayesWarnScore && bayesEvidence >= settings.Moderation.BayesMinEvidence {
		// 中嫌疑：删除 + 警告提醒（不封禁）
		log.Printf("[贝叶斯] %s(%d) -> 警告 score=%.1f ev=%d | %s", userName, userID, bayesScore, bayesEvidence, truncate(text, 40))
		handleWarn(bot, msg, chatID, userID, userName, text, "消息疑似敏感内容，已删除并提醒。")
		return true
	}

	// ── AI 识别异步化：提交到 worker 池，不阻塞消息处理 ──
	// 3-4 字试探短词（如「洗咪咪」「在岗中」）也计入账号试探计数（持久化，跨重启）
	// 08-05 避免误杀：仅明确试探特征词计入，普通口语短词（周末去哪/笑死）不累计
	if isProbeCandidate(text) {
		bumpProbe(userID)
	}

	// ── 导航问句宽匹配（08-08 用户规则：有问导航 → 机器人回复指向搜索索引 @example_search_index）──
	// 走到这里 = 本地规则全部放行（消息干净）；含「导航」的短问句 → 回复导航链接，不再交 AI。
	// 广告内容若含「导航」已被上方垃圾检测链拦截，到不了这里。
	if isNavQuery(text) {
		replyNav(bot, chatID, userName, userID, common.GetGroupName(chatID))
		return true
	}

	// 本地明确正常直接放行；AI 只接收“存在疑点但本地无法定案”的消息。
	// 这一步既避免把所有普通聊天送入 AI 后删除，也显著降低模型并发和网络开销。
	if localClearlyNormal(msg, text, kwResult, uScore, cScore, persona, repeatCount, rotActive, crossGroupActive, campaignRisk) {
		log.Printf("[本地放行] %s(%d) in %s -> 明确正常 | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 40))
		return false
	}

	// 走到这里 = 本地规则全部无法直接判定（拿不准）→ 懒拉简介辅助：
	// 简介实锤（≥75）直接禁言+投票；中信号（≥50）+其他可疑 → 删+警告；
	// 其余 bio 随任务喂 AI（昵称×简介×内容 三源合一）。直接判定的路径不经过这里。
	var bio string
	var bScore int
	var bReasons []string
	handled := false
	if settings.Moderation.Bio {
		bio, bScore, bReasons, handled = applyBioTier(bot, msg, chatID, userID, userName, text, len(hist), uScore, repeatCount, isForwarded(msg))
	}
	if handled {
		return true
	}

	if !settings.Moderation.AI {
		return false
	}
	submitAITask(&aiTask{
		bot:            bot,
		msg:            msg,
		chatID:         chatID,
		userID:         userID,
		userName:       userName,
		text:           text,
		history:        hist,
		kwHint:         kwResult,
		repeatCount:    repeatCount,
		uScore:         uScore,
		cScore:         cScore,
		uReasons:       uReasons,
		cReasons:       cReasons,
		rotationActive: rotActive,
		rotationUsers:  rotUsers,
		rotationTexts:  rotTexts,
		shortCount:     shortCount,
		isForward:      isForwarded(msg),
		nameInText:     nameInText,
		persona:        persona,
		crossGroup:     crossGroupActive,
		campaignRisk:   campaignRisk,
		bioText:        bio,
		bioScore:       bScore,
		bioReasons:     bReasons,
		isNewcomer:     isNewcomerOrYoungInChat(bot, chatID, userID),
	})
	return true
}

func localClearlyNormal(msg *tgbotapi.Message, text string, kw *common.AnalysisResult, uScore, cScore int, persona bool, repeatCount int, rotation, crossGroup, campaignRisk bool) bool {
	return kw == nil && uScore < 20 && cScore < 20 && !persona && repeatCount <= 1 && !rotation && !crossGroup && !campaignRisk &&
		!isForwarded(msg) && !containsZeroWidth(text) && !isProbeCandidate(text) && countLinks(text) == 0
}

// campaignRiskText 识别经济/招募/色情引流文案的结构风险。
// 该层不直接封禁，只阻止本地放行：交 AI 前先删除，AI 无论结果如何都不会把原文放回群里。
// 重点是识别“广告代发…欢迎老板带量”“来做代收日赚8千”“找我有惊喜”“佺套”等
// 词汇会持续变化的组合结构，而不是再堆一张只追单词的黑名单；同时不把“怎么解封”
// 等帮助问句误判为垃圾。
func campaignRiskText(text string) bool {
	n := strings.ToLower(strings.TrimSpace(text))
	if n == "" {
		return false
	}
	hasAny := func(terms ...string) bool {
		for _, term := range terms {
			if strings.Contains(n, term) {
				return true
			}
		}
		return false
	}
	hasContact := strings.Contains(n, "@") || strings.Contains(n, "t.me") ||
		hasAny("私聊", "联系我", "找我", "加我", "看主页", "看简介")
	hasMoney := strings.ContainsAny(n, "0123456789千万元亿") ||
		hasAny("日入", "日赚", "月入", "高薪", "收入", "佣金", "一单一结")
	highRisk := hasAny("洗钱", "跑分", "刷单", "博彩", "返利")
	recruitment := hasAny("来做", "招人", "兼职", "项目", "接单", "代收", "收款", "收钱", "地推", "代发", "带量", "赚钱", "挣钱", "日入", "日赚", "月入", "高薪")

	// 现网已出现的广告代发/地推模板：即使没有金额或固定联系方式，
	// “代发 + 带量/老板/什么都能发”和“地推 + 来几个/能吃苦”仍是明确的招募结构。
	if hasAny("广告代发") ||
		(strings.Contains(n, "代发") && hasAny("带量", "老板", "什么都能发", "欢迎", "正规稳定")) ||
		(strings.Contains(n, "地推") && hasAny("来几个", "能吃苦", "兄弟", "招人")) {
		return true
	}
	// 高风险灰产词需要经济、招募或联系方式上下文，避免把正常的风险教育讨论拦掉。
	if highRisk && (hasMoney || hasContact || recruitment) {
		return true
	}
	// “来做代收日赚8千”这类无 @ 文案同样拦截；纯粹的“兼职/项目”讨论仍交本地
	// 其他层判断，不在这里扩大范围。
	if recruitment && (hasMoney || hasContact || hasAny("来做", "招人", "代收", "地推", "高薪")) {
		return true
	}
	// 色情引流的新文案经常只保留“找我/宝贝/惊喜/全套”这种广播式结构。
	if hasAny("找我", "联系我", "私聊") && hasAny("惊喜", "宝贝", "全套", "马子", "姐姐") {
		return true
	}
	if strings.Contains(n, "马子") && strings.Contains(n, "收") {
		return true
	}
	if hasAny("入裙演", "进群演") && hasAny("六张", "一会", "照片", "张") {
		return true
	}
	// 全套本身可能是教材/资料；叠加人设、价格或谐音规避才进入审核。
	if (hasAny("全套", "佺套", "诠套")) && hasAny("姐姐", "少妇", "妹妹", "妹", "马子") {
		return true
	}
	return false
}

// deleteMessageWithRetry 保留原调用契约，但实现改为持久化异步删除。
// 旧实现把 3 次 Telegram 请求和退避 sleep 放在审核 worker 内：一次代理 EOF
// 就能串行阻塞整个群的后续消息，而且最终失败会直接丢弃。队列会在进程重启后
// 重放任务，并将网络重试与审核并发彻底隔离。
func deleteMessageWithRetry(bot *tgbotapi.BotAPI, chatID int64, messageID int) {
	tgapi.EnqueueDelete(bot, chatID, messageID, tgapi.DeleteReasonModeration)
}

// isAlreadyDeleted 判断删除失败是否因消息已不存在（幂等结果，无需重试）
func isAlreadyDeleted(err error) bool {
	return err != nil && strings.Contains(err.Error(), "message to delete not found")
}

// noBanGroup 是否不封禁群（中国 China：只删除+警告，不封禁不禁言不投票不同步）
func noBanGroup(chatID int64) bool {
	return common.NoBanGroups[chatID]
}

// handleVoteConfirmed 社区投票裁决回灌的规则直接执行（命中返回 true 已处理）。
// 08-09 R50：投票（管理员一票或群友 3 票）确认的裁决沉淀为持久化规则：
//
//	VoteNormalWords 命中 → 放行（判正常的文案不再重新审核）
//	VoteSpamWords   命中 → 直封（判垃圾的文案，轮换账号复用同文案也直接封禁）
//	VoteSpamUsers   命中 → 直封（判垃圾的账号，换任何新文案都直接封禁——
//	                          「词汇会变，账号不会」R48 在裁决层的落地）
//
// 放行优先：同一文案先被判垃圾后又被判正常（改判），正常侧生效。
func handleVoteConfirmed(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID, userID int64, userName, text string) bool {
	if isVoteNormalWord(text) {
		log.Printf("[裁决回灌] %s(%d) in %s 命中投票判正常文案 -> 放行 | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 30))
		return true
	}
	if isVoteSpamWord(text) {
		log.Printf("[裁决回灌] %s(%d) in %s 命中投票判垃圾文案 -> 直接封禁 | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 30))
		handleSpam(bot, msg, chatID, userID, userName, text, "ad", 0)
		return true
	}
	if isVoteSpamUser(userID) {
		log.Printf("[裁决回灌] %s(%d) in %s 命中投票确认垃圾账号 -> 直接封禁 | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 30))
		handleSpam(bot, msg, chatID, userID, userName, text, "ad", 0)
		return true
	}
	return false
}

// handleSpam 处理垃圾消息
func handleSpam(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID int64, userID int64, userName string, text string, category string, repeatCount int) {
	started := time.Now()
	// 不封禁群（中国 China）：降级为只删除+警告，不封禁不禁言不同步
	noBan := noBanGroup(chatID)
	if !noBan {
		// 统计“进入封禁处置”的次数，而不是把网络成功与否混入审核计数。
		// 禁言失败会单独记录，避免控制台显示“封禁0”掩盖真实命中。
		incStats(&statsBans)
	}
	// 自动规则/AI 处置仅写进程内加速缓存，且不封禁群连缓存也不写。持久化贝叶斯、
	// few-shot 和正式规则只接受人工最终裁决，防止一次误判形成自我强化污染。
	if !noBan {
		addSpamFingerprint(text)
		verdictCacheInst.put(text, category, 0.95)
	}

	// 1. 删除消息（瞬断自动重试，广告不能残留群内）
	deleteMessageWithRetry(bot, chatID, msg.MessageID)

	// 2. 禁言用户（不封禁群跳过）
	if !noBan {
		tgapi.EnqueueRestrict(bot, chatID, userID, "moderation")
		// 08-06 防滥用：记录封禁时间，冷却期内不允许机器人自解封
		punish.RecordBan(userID)
	}

	// 3. 发送警告通知
	categoryLabel := "违规内容"
	switch category {
	case "ad":
		categoryLabel = "广告推广"
	case "porn":
		categoryLabel = "色情内容"
	}

	reason := fmt.Sprintf("AI 检测到%s", categoryLabel)
	if repeatCount >= 3 {
		reason = fmt.Sprintf("发送重复广告消息（第%d次）", repeatCount+1)
	}

	var warnTxt string
	if noBan {
		warnTxt = fmt.Sprintf(
			"⚠️ <b>AI 自动审核</b>\n\n"+
				"用户 %s 因发送 %s，消息已删除。\n"+
				"（本群不封禁用户，仅删除违规内容，请自觉遵守群规）",
			html.EscapeString(userName), reason,
		)
	} else {
		warnTxt = fmt.Sprintf(
			"⚠️ <b>AI 自动审核</b>\n\n"+
				"用户 %s 因发送 %s 已被禁言。\n"+
				"请群友共同监督，如有异议请联系管理员。",
			html.EscapeString(userName), reason,
		)
	}
	// 通知与审核动作分离，发送失败不会阻塞审核 worker。
	tgapi.EnqueueText(bot, chatID, warnTxt, "HTML", common.DeleteDelay, tgapi.DeleteReasonBotMessage)

	// 4. 跨群同步封禁（不封禁群跳过——从该群触发的违规不向其他群同步封禁）
	if !noBan && common.GetEffectivePolicy(chatID).Punishment.CrossGroupBan && (category == "ad" || category == "porn") {
		go punish.SyncBan(bot, userID, chatID, reason)
	}

	log.Printf(
		"[审核] %s(%d) in %s -> %s(%.2f, repeat=%d) | %s",
		userName, userID, common.GetGroupName(chatID),
		category, 0.0, repeatCount, text,
	)
	decisionAction := "ban"
	if noBan {
		decisionAction = "warn"
	}
	telemetry.RecordEvent(telemetry.Event{Type: "decision", ChatID: chatID, UserID: userID, Action: decisionAction, Outcome: "queued", Duration: time.Since(started).Milliseconds(), Detail: category})
}
