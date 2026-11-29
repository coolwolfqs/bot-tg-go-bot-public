package moderation

import (
	"fmt"
	"log"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

// ── 转发刷屏检测 ─────────────────────────────────────────
//
// 08-03 用户反馈：垃圾号换号大量转发其他群的消息（内容多为图片/视频，文本无敏感词），
// 文本关键词/AI 检测天然失效——转发内容有敏感信息，但转发动作本身是信号。
//
// 行为维度：
//   - 单群：短时间窗口内同群转发过多 / 多个账号轮换转发 / 单账号连续转发
//   - 全群（08-03 二次实锤）：垃圾号把转发量分散到多个群，单群都低于阈值 →
//     必须统计全托管群的转发总量；同一广告文本被不同账号转发（跨群）→ 直接封禁
//   - 空文本转发（纯图片/视频无文字）：文本检测完全盲区，只能靠行为——同账号
//     10 分钟内 ≥2 条空文本转发 → 删+警告（正常用户偶尔转 1 条图片不受影响）
//
// 误伤防护：阈值宽松（正常用户偶尔转发 1-2 条不受影响）；
// 首次触发删+警告，同一窗口内该账号再次触发 → 封禁（跨群同步）。

const (
	fwdWindowSec       = 600 // 10 分钟滑动窗口（单群 + 全局总量）
	fwdUsersWarn       = 5   // 单群窗口内 ≥5 个不同账号转发 → 多号轮换刷屏
	fwdTotalWarn       = 12  // 单群窗口内 ≥12 条转发 → 转发洪流
	fwdUserWarn        = 4   // 单账号单群窗口内 ≥4 条 → 单号刷屏
	fwdGlobalTotalWarn = 8   // 全托管群 10 分钟 ≥8 条转发（跨群分散绕单群阈值）

	fwdGlobalSameTextWindow = 3600 // 同文本多账号转发的窗口：1 小时（轮换间隔 15-20 分钟）
	fwdGlobalSameTextBan    = 3    // 同一文本被 ≥3 个不同账号转发（跨群）→ 直接封禁
	fwdGlobalTextMaxEntries = 800  // 同文本表防泄漏上限

	// 同源多账号转发（08-07 用户规则：他可能用多个账号转发消息——转发的来源相同就是协调垃圾圈）
	// 同文本规则要求文本一致，但垃圾号转发自己频道的**不同帖子**时文本各不相同——
	// 只要转发来源（ForwardFromChat/ForwardOrigin）相同即可判定：正常用户不会在短时间内
	// 多个账号转发同一来源（同文本规则的误伤面更小，两者风险同档）。
	fwdGlobalSameSourceWindow = 3600 // 同源多账号转发窗口：1 小时
	fwdGlobalSameSourceBan    = 3    // 同一来源被 ≥3 个不同账号转发（跨群）→ 直接封禁
	fwdGlobalSourceMaxEntries = 200  // 同源表防泄漏上限

	emptyFwdWarn          = 3     // 同账号 10 分钟 ≥3 条空文本转发（纯图片/视频）→ 删+警告（08-05 上调：正常转发 2 张无字图片不应被警告）
	emptyFwdDailyWindow   = 86400 // R146：24 小时滚动窗口，拦截低频每小时转发空媒体/纯emoji的机器人（如 Richard Cyrille 24h 转发 18 次）
	emptyFwdDailyWarn     = 4     // 24 小时内 ≥4 次空媒体/纯emoji转发 → 删除+警告（正常用户偶尔转 1-3 次不触发）
	emptyFwdDailyMaxUsers = 2000  // 防泄漏上限
)

// 动作：0=放行 1=删除+警告 2=封禁（跨群同步）
const (
	fwdActPass = iota
	fwdActWarn
	fwdActBan
)

type fwdUserState struct {
	count  int
	warned bool // 窗口内已触发过（再触发 → 封禁）
}

type fwdState struct {
	windowStart int64
	total       int
	users       map[int64]*fwdUserState
}

var (
	fwdMu     sync.Mutex
	fwdStates = map[int64]*fwdState{} // chatID -> 状态
)

// 全局（跨群）转发状态：垃圾号把转发量分散到多群绕单群阈值
type fwdGlobalUser struct {
	count int
	empty int // 空文本转发（纯媒体）条数
}

type fwdGlobal struct {
	windowStart int64
	total       int
	chats       map[int64]bool // 涉及的不同群数：跨群分散转发才是全局阈值要抓的模式
	users       map[int64]*fwdGlobalUser
}

var fwdGlobalState *fwdGlobal

// 同文本多账号转发表：text -> {windowStart, users}
type fwdTextState struct {
	windowStart int64
	users       map[int64]bool
}

var (
	gTextMu sync.Mutex
	gTexts  = map[string]*fwdTextState{}
)

// fwdSrcState 同一转发来源被多个账号转发的状态
// key: 来源 chat ID（频道/群）→ {windowStart, users}
type fwdSrcState struct {
	windowStart int64
	users       map[int64]bool
}

var (
	gSrcMu sync.Mutex
	gSrcs  = map[int64]*fwdSrcState{} // sourceChatID -> 状态

	// R146：24h 空媒体/纯emoji转发频次跟踪（低频持续转发机器人防绕过 10 分钟窗口）
	dailyEmptyFwdMu    sync.Mutex
	dailyEmptyFwdTimes = map[int64][]int64{} // userID -> 24h 内触发时间戳列表
)

// recordDailyEmptyForward 记录该用户一次空文本/纯 emoji 转发，返回 24h 窗口内的累计次数。
func recordDailyEmptyForward(userID int64) int {
	now := time.Now().Unix()
	cutoff := now - emptyFwdDailyWindow
	dailyEmptyFwdMu.Lock()
	defer dailyEmptyFwdMu.Unlock()
	kept := dailyEmptyFwdTimes[userID][:0]
	for _, ts := range dailyEmptyFwdTimes[userID] {
		if ts >= cutoff {
			kept = append(kept, ts)
		}
	}
	kept = append(kept, now)
	dailyEmptyFwdTimes[userID] = kept
	if len(dailyEmptyFwdTimes) > emptyFwdDailyMaxUsers {
		for uid, list := range dailyEmptyFwdTimes {
			if len(list) == 0 || list[len(list)-1] < cutoff {
				delete(dailyEmptyFwdTimes, uid)
			}
		}
	}
	return len(kept)
}

// forwardSourceID 提取转发来源 chat ID（频道/群）：优先旧字段（ForwardFromChat），
// 回退新版 forward_origin（channel→Chat，chat→SenderChat）。0 表示未知来源
// （隐私模式仅名字 / 用户转发无 chat 来源）——不参与同源判定。
func forwardSourceID(msg *tgbotapi.Message) int64 {
	if msg == nil {
		return 0
	}
	if msg.ForwardFromChat != nil {
		return msg.ForwardFromChat.ID
	}
	if msg.ForwardOrigin != nil {
		if msg.ForwardOrigin.Chat != nil {
			return msg.ForwardOrigin.Chat.ID
		}
		if msg.ForwardOrigin.SenderChat != nil {
			return msg.ForwardOrigin.SenderChat.ID
		}
	}
	return 0
}

// recordSameSourceForward 记录同源转发：同一来源被 ≥3 个不同账号转发 → 协调垃圾圈。
// 纯逻辑（锁内完成），便于单测。sourceID=0（未知来源）不参与。
func recordSameSourceForward(sourceID int64, userID int64) bool {
	if sourceID == 0 {
		return false
	}
	now := time.Now().Unix()
	gSrcMu.Lock()
	defer gSrcMu.Unlock()
	ts := gSrcs[sourceID]
	if ts == nil || now-ts.windowStart > fwdGlobalSameSourceWindow {
		ts = &fwdSrcState{windowStart: now, users: map[int64]bool{}}
		gSrcs[sourceID] = ts
	}
	ts.users[userID] = true
	// 防泄漏：超出上限清掉过期项
	if len(gSrcs) > fwdGlobalSourceMaxEntries {
		for k, v := range gSrcs {
			if now-v.windowStart > fwdGlobalSameSourceWindow {
				delete(gSrcs, k)
			}
		}
	}
	return len(ts.users) >= fwdGlobalSameSourceBan
}

// isForwarded 判断消息是否为转发（用户/频道/私聊来源，含隐私模式仅名字的情况）
// 08-06：补上 Bot API 7.0+ 的 forward_origin（本地补丁字段）——旧字段在新版 API 的
// 部分转发场景（隐藏用户/部分频道）缺失，导致转发消息被当成普通文本放行。
func isForwarded(msg *tgbotapi.Message) bool {
	return msg.ForwardFrom != nil || msg.ForwardFromChat != nil || msg.ForwardSenderName != "" || msg.ForwardOrigin != nil
}

// emptyForwardCount 该用户 10 分钟窗口内的空文本转发条数（纯图片/视频无文字）。
// 供 handler 空文本分支判断批量转发媒体。
func emptyForwardCount(userID int64) int {
	now := time.Now().Unix()
	fwdMu.Lock()
	defer fwdMu.Unlock()
	g := fwdGlobalState
	if g == nil || now-g.windowStart > fwdWindowSec {
		return 0
	}
	u := g.users[userID]
	if u == nil {
		return 0
	}
	return u.empty
}

// recordForward 记录一次转发事件，返回动作（放行/删+警告/封禁）与窗口统计。
// 纯逻辑（锁内完成），便于单测。
// sourceID：转发来源 chat ID（0=未知，不参与同源判定）。
func recordForward(chatID, userID, sourceID int64, text string) (action, total, users, self int) {
	now := time.Now().Unix()
	fwdMu.Lock()
	defer fwdMu.Unlock()

	// ── 单群窗口 ──
	st := fwdStates[chatID]
	if st == nil || now-st.windowStart > fwdWindowSec {
		st = &fwdState{windowStart: now, users: map[int64]*fwdUserState{}}
		fwdStates[chatID] = st
	}
	u := st.users[userID]
	if u == nil {
		u = &fwdUserState{}
		st.users[userID] = u
	}
	u.count++
	st.total++

	// ── 全局（跨群）窗口 ──
	g := fwdGlobalState
	if g == nil || now-g.windowStart > fwdWindowSec {
		g = &fwdGlobal{windowStart: now, chats: map[int64]bool{}, users: map[int64]*fwdGlobalUser{}}
		fwdGlobalState = g
	}
	g.chats[chatID] = true
	gu := g.users[userID]
	if gu == nil {
		gu = &fwdGlobalUser{}
		g.users[userID] = gu
	}
	gu.count++
	if text == "" {
		gu.empty++
	}
	g.total++

	total = st.total
	users = len(st.users)
	self = u.count

	// ── 触发判定 ──
	triggered := total >= fwdTotalWarn || users >= fwdUsersWarn || self >= fwdUserWarn
	// 跨群分散转发总量超标（≥3 个群，10 分钟 ≥8 条）——垃圾号把转发量分到多群绕单群阈值
	if g.total >= fwdGlobalTotalWarn && len(g.chats) >= 3 {
		triggered = true
	}

	// ── 同源多账号转发（08-07 用户规则）：垃圾号用多个账号转发自己频道/群的内容，
	// 文本各不相同（同文本规则失效），但来源相同——协调转发垃圾圈 → 直接封禁 ──
	if recordSameSourceForward(sourceID, userID) {
		return fwdActBan, total, users, self
	}

	// ── 同文本多账号转发（跨群，1 小时窗口）：轮换转发的铁证 → 直接封禁 ──
	// 广告号用不同账号把同一广告转发到不同群，单群统计永远到不了阈值；
	// 正常用户不会在短时间内把同一段文字转给多个群（管理员被 handler 排除不审核）。
	if text != "" {
		gTextMu.Lock()
		ts := gTexts[text]
		if ts == nil || now-ts.windowStart > fwdGlobalSameTextWindow {
			ts = &fwdTextState{windowStart: now, users: map[int64]bool{}}
			gTexts[text] = ts
		}
		ts.users[userID] = true
		ban := len(ts.users) >= fwdGlobalSameTextBan
		// 防泄漏：清掉最旧一半
		if len(gTexts) > fwdGlobalTextMaxEntries {
			for k, v := range gTexts {
				if now-v.windowStart > fwdGlobalSameTextWindow {
					delete(gTexts, k)
				}
			}
		}
		gTextMu.Unlock()
		if ban {
			return fwdActBan, total, users, self
		}
	}

	if !triggered {
		return fwdActPass, total, users, self
	}

	// 窗口内已警告过一次 → 升级封禁
	if u.warned {
		return fwdActBan, total, users, self
	}
	u.warned = true
	return fwdActWarn, total, users, self
}

// ── 转发 + 无意义短词（08-05 用户规则）────────────────────
//
// 垃圾号转发其他群消息时，转发文本本身是无意义短词（洗咪/好做/在岗 实测）——
// 转发动作 + 超短无意义文本组合 = 强垃圾签名：
//   - 命中已知试探词表（fwdProbeWords）→ 哪怕只发一条也直接封禁（用户：一条也要封）
//   - 转发 + 其他超短非白名单词（边界拿不准）→ 禁言 + 群友投票（用户：拿不准就投票）
//
// 正常用户转发（新闻/段子/长文/白名单短词）不受影响：白名单词与长文本均不命中。
// 此前这类消息只记一条 probe 后交 AI，AI 常判 normal → 单条转发试探全漏。

const (
	fwdProbeActPass = iota
	fwdProbeActBan
	fwdProbeActVote
)

// fwdProbeWords 转发垃圾的已知试探词（用户 08-05 转发实锤「好 做」；历史 洗咪/在岗；
// 08-06 实锤「兼职」：裸词 AI 判 normal 0.95 放行残留群里，同号再发才被短词计数拦下。
// 08-06 R20 实锤「洗饯」（洗钱暗语，钱→饯 换字）：Sahil 深圳连发 4 次全被 AI 判
// normal 1.00 放行（旧版本无白名单上下文规则），Dheeraj 北京首发靠轮换才拦下。
// 新变体词不穷举——由白名单外的超短词兜底走投票。
var fwdProbeWords = map[string]bool{
	"洗咪": true, "洗米": true, "洗咪咪": true,
	"好做": true, "好做做": true,
	"好干": true, // 08-07 实锤：Vishal 转发「好 干」（好X 家族：好做/好干/好 干），单条即封
	"在岗": true, "在岗中": true,
	"兼职": true,
	"洗饯": true,
}

// forwardedProbeAction 转发+无意义短词判定（纯逻辑，便于单测）：
// 0=放行 1=封禁 2=投票。
// 08-05 避免误杀：投票（禁言）只作用于有明确试探信号的场景——
//   - 已知试探词 → 哪怕只发一条也直接封禁（用户规则，无条件）
//   - 无意义 ASCII 短串（y/drs）→ 投票
//   - 超短非白名单词（可能的新变体）→ 仅当 账号已有试探记录 / 昵称含真实广告信号 /
//     群内轮换活跃 才投票，否则交 AI 链路（AI 提示词已带「转发+无意义短词→判ad」），
//     避免正常用户转发短 caption（笑死/绝了/6 等）被禁言
//   - 纯数字（"1"/"6"/"666"…）→ 放行：常见正常手势，不投票
func forwardedProbeAction(text string, isFwd bool, probeN int, uReasons []string, rotationActive bool) int {
	if !isFwd || text == "" {
		return fwdProbeActPass
	}
	// 已知试探词：转发 + 无意义词 = 单条实锤 → 直接封禁（词表外置热加载，08-09）
	if currentWordlists().fwdProbe[text] {
		return fwdProbeActBan
	}
	// 纯数字转发 caption：常见正常手势（"1"/"6"/"666"…），不投票
	if isAllDigits(text) {
		return fwdProbeActPass
	}
	// 无意义 ASCII 短串（"y"/"drs"…）：明确垃圾试探特征 → 投票
	if isMeaninglessShort(text) {
		return fwdProbeActVote
	}
	// 超短非白名单词（可能的新试探词变体）：转发+超短无意义词 = 强垃圾签名（R15），
	// **无条件禁言+投票，不静默放行**（08-07 用户重点强调：好干/好 干 转发多次漏判——
	// 此前要求 probeN/轮换/昵称信号，Vishal 新号+昵称干净 → 全信号为零 → 放行 → AI normal 1.00）。
	// 白名单/数字/长文本 仍放行（误伤防护）；投票有二次升级（第 2 次转发试探 → 封禁）。
	if isShortProbeText(text) {
		return fwdProbeActVote
	}
	return fwdProbeActPass
}

// checkForwardedProbe 转发+无意义短词检测：命中返回 true（已处理）。
// 放在 handleSpecialWord 之后：特殊词（导航/签到/在 等）保持原有策略不受影响。
// 08-05 强化：投票/封禁均计入持久化试探计数——同一账号多次转发新变体短词（72h 内）
// 自动升级封禁（vote 第二次 → ban），换词续犯越封越紧。
func checkForwardedProbe(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID, userID int64, userName, text string) bool {
	// 08-05 性能优化：非转发消息直接放行，不再白算 probeCount/usernameScore/rotationStatus
	// （非转发消息是绝大多数，三个查询此前每条都执行）
	if !isForwarded(msg) {
		return false
	}
	probeN := probeCount(userID)
	_, uReasons := usernameScore(userName)
	_, _, rotActive := rotationStatus(chatID)
	action := forwardedProbeAction(text, isForwarded(msg), probeN, uReasons, rotActive)
	switch action {
	case fwdProbeActBan:
		bumpProbe(userID) // 实锤也计入账号试探累计（续犯加速升级）
		log.Printf("[转发试探] %s(%d) in %s 转发+已知试探词 -> 封禁(单条实锤) | %s",
			userName, userID, common.GetGroupName(chatID), truncate(text, 20))
		handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", 0,
			ruleEvidence("转发试探规则", "转发内容命中已知试探词，属于单条实锤"))
		return true
	case fwdProbeActVote:
		// 不封禁群（中国 China）：降级为删除+警告，不投票不禁言
		if noBanGroup(chatID) {
			handleWarn(bot, msg, chatID, userID, userName, text, "消息疑似垃圾试探内容，已删除并提醒。")
			return true
		}
		// 计入持久化试探计数：同一账号 72h 内第 2 次转发试探（换新变体词）→ 升级直接封禁
		threshold := common.GetEffectivePolicy(chatID).Behavior.ProbeBanCount
		if bumpProbe(userID) >= threshold {
			log.Printf("[转发试探] %s(%d) in %s 转发试探累计%d次 -> 封禁 | %s",
				userName, userID, common.GetGroupName(chatID), threshold, truncate(text, 20))
			handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", 0,
				ruleEvidence("转发试探规则", fmt.Sprintf("转发试探累计达到 %d 次", threshold)))
			return true
		}
		// 08-09 5.1：新账号 + 转发试探（超短非白名单词）→ 直接封禁——
		// 转发+超短无意义词已是强垃圾签名（R15），新号叠加 = 实锤（垃圾号全为新注册号）
		if isNewcomerOrYoungInChat(bot, chatID, userID) {
			log.Printf("[转发试探·新号] %s(%d) in %s 新账号转发试探词 -> 封禁 | %s",
				userName, userID, common.GetGroupName(chatID), truncate(text, 20))
			handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", 0,
				ruleEvidence("转发试探规则", "新账号发送转发试探词，达到直接处置条件"))
			return true
		}
		// 08-07 三线整理：统一走 startVoteFlow（noBan 降级 + 禁言 + 拉简介亮证据）
		startVoteFlow(bot, msg, chatID, userID, userName, "[转发] "+text, text, 0, 0, 0, true, "转发试探")
		return true
	}
	return false
}

// ResetForwardStateForTest 清空转发状态（黑盒测试隔离用；fwdGlobalState 是进程级
// 共享累计器，跨测试会累计触发全局洪流条件——生产代码不调用）
func ResetForwardStateForTest() {
	fwdMu.Lock()
	fwdStates = map[int64]*fwdState{}
	fwdGlobalState = nil
	fwdMu.Unlock()
	gTextMu.Lock()
	gTexts = map[string]*fwdTextState{}
	gTextMu.Unlock()
	gSrcMu.Lock()
	gSrcs = map[int64]*fwdSrcState{}
	gSrcMu.Unlock()
	dailyEmptyFwdMu.Lock()
	dailyEmptyFwdTimes = map[int64][]int64{}
	dailyEmptyFwdMu.Unlock()
}

// checkForwardFlood 转发刷屏检测：已处理（删/警告/封禁）返回 true。
// 未触发返回 false，消息继续走文本审核链路（空文本转发由调用方照常处理）。
func checkForwardFlood(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID, userID int64, text string) bool {
	if !isForwarded(msg) {
		return false
	}

	// Keep behavior-path audit/notice identities aligned with the main
	// moderation pipeline: moderationUserName includes LastName, where Telegram
	// users may put risk-bearing display text.
	userName := moderationUserName(msg.From.FirstName, msg.From.LastName, msg.From.UserName)

	action, total, users, self := recordForward(chatID, userID, forwardSourceID(msg), text)

	switch action {
	case fwdActBan:
		log.Printf("[转发刷屏] %s(%d) in %s 触发 -> 封禁 (total=%d users=%d self=%d) | %s",
			userName, userID, common.GetGroupName(chatID), total, users, self, truncate(text, 30))
		handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", 0,
			ruleEvidence("转发刷屏规则", fmt.Sprintf("短时间内转发刷屏（总计%d条、涉及%d个用户、自发%d条）", total, users, self)))
	case fwdActWarn:
		log.Printf("[转发刷屏] %s(%d) in %s 触发 -> 删除+警告 (total=%d users=%d self=%d) | %s",
			userName, userID, common.GetGroupName(chatID), total, users, self, truncate(text, 30))
		handleWarn(bot, msg, chatID, userID, userName, text, "检测到大量转发刷屏，已删除。请勿批量转发广告/垃圾内容。")
	default:
		// R150 现网实锤防绕过：外挂/黑产广告昵称（uScore >= 30）专门转发纯 Emoji 或空文本
		// （如「✨✨✨✨✨✨✨✨」）蹭曝光引流，绕过关键词和 10min 频次阈值。
		// 正常群友昵称 uScore 远低于 30，不触发，零误杀；首次删+警告，累计达 ProbeBanCount 直接封禁。
		if isAdProfileEmptyOrEmojiForward(userName, text) {
			threshold := common.GetEffectivePolicy(chatID).Behavior.ProbeBanCount
			if threshold <= 0 {
				threshold = 2
			}
			n := bumpProbe(userID)
			if n >= threshold && !noBanGroup(chatID) {
				log.Printf("[转发引流] %s(%d) in %s 广告昵称转发纯表情/空媒体累计%d次 -> 封禁 | %s",
					userName, userID, common.GetGroupName(chatID), n, truncate(text, 20))
				handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", 0,
					ruleEvidence("广告昵称纯表情转发规则", fmt.Sprintf("高风险广告昵称重复转发纯表情/空文本达到 %d 次", n)))
			} else {
				log.Printf("[转发引流] %s(%d) in %s 广告昵称转发纯表情/空媒体(%d/%d) -> 删除+警告 | %s",
					userName, userID, common.GetGroupName(chatID), n, threshold, truncate(text, 20))
				handleWarn(bot, msg, chatID, userID, userName, text, "检测到疑似昵称引流转发，已删除并提醒。")
			}
			return true
		}
		log.Printf("[转发] %s(%d) in %s 放行 | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 30))
		return false
	}
	return true
}

// isAdProfileEmptyOrEmojiForward 判断是否为「高风险广告昵称 + 空文本/纯 Emoji 符号转发」引流模式（R150）。
func isAdProfileEmptyOrEmojiForward(userName, text string) bool {
	if !isEmptyOrPureEmojiForward(text) {
		return false
	}
	uScore, _ := usernameScore(userName)
	return uScore >= 30
}

// isEmptyOrPureEmojiForward 判断转发文本是否为空或仅由 Emoji/标点/空白构成（无任何汉字、字母或数字）。
func isEmptyOrPureEmojiForward(text string) bool {
	for _, r := range text {
		if isCJK(r) || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}
