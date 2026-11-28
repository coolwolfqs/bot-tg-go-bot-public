package moderation

import (
	"log"
	"strings"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

// ── 乱码/无意义短消息检测 ────────────────────────────────
//
// 有些垃圾消息是无法判定内容的乱码短串（如 "drs"、"xhj"），
// 本地关键词不命中、AI 也难判断。策略：删除消息 + 警告提示。

// commonAsciiWords 常见英文词/缩写白名单（正常短消息放行）
var commonAsciiWords = map[string]bool{
	"hello": true, "hi": true, "ok": true, "okay": true, "thanks": true,
	"thank": true, "yes": true, "no": true, "bye": true, "good": true,
	"great": true, "nice": true, "lol": true, "wtf": true, "help": true,
	"sorry": true, "test": true, "admin": true, "info": true, "news": true,
	"love": true, "cool": true, "fine": true, "sure": true, "okkk": true,
	"kk": true, "good morning": false, // 长短语不适用
}

// isGarbageText 判断是否为乱码/无意义短消息：
// 纯 ASCII、长度 2-12、非常见英文词、非纯数字、无链接
func isGarbageText(text string) bool {
	t := strings.TrimSpace(text)
	n := utf8Len(t)
	if n < 2 || n > 12 {
		return false
	}
	// 必须纯 ASCII（无中文/emoji/特殊符号）
	for _, r := range t {
		if r > 127 {
			return false
		}
	}
	// 纯数字放行（可能是编号/验证码/金额）
	if isAllDigits(t) {
		return false
	}
	// 含链接放行
	if countLinks(t) > 0 {
		return false
	}
	// 常见英文词/缩写放行
	if commonAsciiWords[strings.ToLower(t)] {
		return false
	}
	return true
}

func utf8Len(s string) int {
	n := 0
	for range s {
		n++
	}
	return n
}

// isMeaninglessShort 无意义超短消息（1-3 字符非 CJK）：垃圾号试探词（y/n/！/l/drs 等）
// 排除：纯数字（编号）、常见英文词（ok/yes）、纯 emoji（正常反应 👍）
// 08-05 放宽到 3 字符：转发乱码短串实测「drs」也是试探特征（y/drs → 投票）
func isMeaninglessShort(text string) bool {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) == 0 || len(runes) > 3 {
		return false
	}
	allEmoji := true
	for _, r := range runes {
		if isCJK(r) {
			return false // 含中文不算无意义（可能是暗语，走 shortSensitive）
		}
		if !isEmojiRune(r) {
			allEmoji = false
		}
	}
	if allEmoji {
		return false // 单个/两个 emoji：可能是正常反应
	}
	if isAllDigits(text) {
		if len(runes) > 1 {
			return false // 多位数字：可能是编号/验证码/金额
		}
		// 单个数字（"1"/"2"…）：无意义试探信号（08-03 用户要求重点盯防英文 1 等试探）
	}
	if commonAsciiWords[strings.ToLower(strings.TrimSpace(text))] {
		return false
	}
	return true
}

// handleGarbage 处理乱码消息：删除 + 警告提示（不禁言，30 秒后自动删警告）
func handleGarbage(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID, userID int64, userName, text string) {
	// 1. 删除消息（瞬断自动重试）
	deleteMessageWithRetry(bot, chatID, msg.MessageID)

	// 2. 警告提示（自动删除）
	warnTxt := "⚠️ 消息疑似乱码/无意义内容，已删除。请勿发送无意义消息。"
	tgapi.EnqueueText(bot, chatID, warnTxt, "", common.DeleteDelay, tgapi.DeleteReasonBotMessage)

	log.Printf("[乱码] %s(%d) in %s 已删除 | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 30))
}

// ── 敏感短词检测（2-3 字符） ─────────────────────────────
//
// 垃圾号常发 1-2 字试探性短词（学生/在开/约吗 等），因过短放行逻辑漏网。
// 命中敏感短词 → 用户名可疑则封禁，否则删除+警告。

var shortSensitiveWords = []string{
	"学生", "在开", "约吗", "上门", "私聊", "空降", "同城", "面付",
	// 面附 = 面付 同音变体（08-08 用户实锤：允@masur346 广州首条「面附」AI 判 normal 1.00 放行；
	// 允儿 北京第二条仅靠上下文命中禁言+投票且投票无人处理。附=常见字（附近/附件）不可全局映射，精确词兜底）
	"面附",
	// 面符 = 面付 同音变体（09-18 用户实锤：xiaoqsa18 转发「面符有尤惠🚗」全链路漏判；
	// 符=常见字（符号/符合）不可全局映射，精确词兜底。同 面附 先例）
	"面符",
	// 尤惠 = 优惠 同音变体（09-18 用户实锤：xiaoqsa18 转发「面符有尤惠🚗」漏判；
	// 尤=常见字（尤其/尤物）不可全局映射，但「尤惠」非合法词汇，仅出现在规避场景，精确词兜底）
	"尤惠",
	"约", "妹", "秒回", "有空", "滴滴", "私我", "加微", "接单",
	"开课", "试课", "约课", "辅导", "家教",
	// 2 字试探/暗语（用户反馈：科悦/珂悦/宥控 未识别）
	"科悦", "珂悦", "宥控", "可约", "约聊", "色播",
	// 北京群漏网批量（08-02 日志实锤）：带劲/出勤/可箹/丄菛/可鱼/可外 等超短暗语
	// （丄菛→上门、可箹→可约 已由归一化映射，此处兜底原始形态）
	"带劲", "出勤", "可鱼", "可外", "可箹", "丄菛", "菛", "箹", "🉑外", "可🐟", "可干",
	// 方块/圆形 CJK emoji 变体（08-03 实锤 🉑🈷）：归一化后 🉑→可、🈷→月，
	// 可月 ≈ 可约 同音试探，与 可箹/可外 同族
	"可月",
	// 苛月 = 可约 谐音变体（08-07 用户反馈：苛=可同音、月=约同音，裸词漏网）
	"苛月", "苛约",
	// 頭珂 = 头珂（08-07 用户反馈：繁體 頭 + 珂 组合试探；頭→头 已入变体映射兜底全家族，此处兜底原始形态）
	"頭珂", "头珂",
	// 头课（08-08 用户实锤：香妃@xfmm1 北京被上下文逮住，深圳孤立首条 AI normal 1.00 放行留群；
	// 课=常见字（上课/课程）不可全局映射，且 头课 是招嫖长文案「388全套--头课可约」的独立短词形，
	// 与 开课/试课/约课 同族，此处精确词兜底）
	"头课",
	// 白虎（08-08 用户实锤：月光汽水🌙 深圳裸发「白虎」孤立首条 AI normal 1.00 放行留群；
	// 白虎=无毛 色情暗语，长文案「19岁反差白虎萝莉/粉嫩白虎」由 萝莉 关键词/贝叶斯拦截，
	// 独立 2 字出现无覆盖。白/虎 均常用字（白色/老虎）不可全局映射，精确词兜底）
	"白虎",
	// 反差（反差婊/反差女 色情暗语，单独 2 字出现即试探）
	"反差", "反差女", "反差婊",
	// 紧致（私密护理/招嫖暗语，单独 2 字即试探；长句"皮肤紧致"为正常用法不设关键词）
	"紧致", "私密", "粉嫩",
	// 个人（個朲→个人 繁体变体，单独 2 字多为 个人开课/个人服务 试探）
	"个人",
	// 上們/上们（們=门 同音异字，日常"我们/他们"的们不可全局映射，仅精确词）
	"上們", "上们",
	// 瘾大（08-08 用户实锤：栗子家族 6 马甲轮换发「瘾大」，5 个靠 handle 随机串信号 U35 逮住，
	// 纯字母 handle @xqrhpbybifn 躲过检测 U=0 → 孤立首条全层漏 + AI normal 1.00 放行留群。
	// 瘾/大 均常见字不可全局映射（上瘾/毒瘾/大小），家族共享信号精确词兜底）
	"瘾大",
}

// isShortSensitive 判断短消息（2-3 字符）是否命中敏感短词
// 08-09：词表已支持 wordlists.json 外置热加载，此处读当前生效快照
func isShortSensitive(text string) bool {
	for _, w := range currentWordlists().shortSensitive {
		if strings.Contains(text, w) {
			return true
		}
	}
	return false
}

// bioFetchWorthIt 是否值得在直接判定链中同步拉取简介（性能护栏，08-07 评估后加）。
// getChat 走 WAN 实测 ~0.8s——只在高价值场景触发网络请求：
// 可疑昵称（uScore>0，垃圾号 handle 几乎必命中）/新用户（无历史）/转发/重复/超短消息；
// 长文本+有历史+昵称干净的存量用户：直接判定链仅查缓存，未缓存也不拉；后续若进入本地
// 快放行/AI 边界，再由 ensureProfileForScreening 统一做一次有界核验。
func bioFetchWorthIt(text string, histLen int, uScore, repeatCount int, isForward bool) bool {
	if uScore > 0 || histLen <= 1 || isForward || repeatCount >= 1 {
		return true
	}
	return utf8.RuneCountInString(text) <= 4
}

// profileReviewWorthIt 决定“画像因网络不可用时”是否需要进入保守复核。
//
// 画像获取本身和内容风险是两件事：正常长句即使碰上 Telegram 超时，也不应
// 被网络错误改判为违规。只有当前消息已有足够强的账号/内容/行为信号，或是
// 已知试探/无意义短消息，才把 unavailable 交给人工复核；有历史的
// 普通短句继续走原有 AI/放行路径。首轮新号短词通常由 R55 等本地规则直接处理；
// 若其他前置路径绕过 R55，仍把新号首轮的非白名单短消息送人工复核，但不把
// “首次见到”本身当作网络降级的违规证据。
func profileReviewWorthIt(text string, histLen int, newcomer bool, uScore, cScore, repeatCount int, isForward bool) bool {
	if uScore >= 20 || cScore >= 20 || repeatCount >= 2 || isForward {
		return true
	}
	if utf8.RuneCountInString(text) > 4 {
		return false
	}
	if isProbeCandidate(text) || isMeaninglessShort(text) {
		return true
	}
	return newcomer && histLen <= 1 && !shortWhitelist[text]
}

// ── 警告+提醒（温和处理：删除消息 + 警告提示，不禁言、不同步） ──
//
// 用于"有风险但非实锤"的场景（中等置信联合评分、短敏感词+可疑昵称等），
// 防止误伤正常用户。警告消息 30 秒后自动删除。
// 08-06 用户规则：删除+警告不再无痕——同一账号 72h 内累计 ≥3 次自动警告 → 升级封禁。

func handleWarn(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID, userID int64, userName, text, reason string) {
	evidence := ruleEvidence("自动警告规则", reason)
	submitScoredDecision(scoredDecisionRequest{
		bot: bot, msg: msg, chatID: chatID, userID: userID, userName: userName,
		text: text, category: "ad", evidence: evidence,
		signal: warningSignal(evidence, "ad"), noBan: noBanWarn,
	})
}
