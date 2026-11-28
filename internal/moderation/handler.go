package moderation

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/admission"
	"tg-go-bot/internal/common"
	moderationmessage "tg-go-bot/internal/moderation/message"
	"tg-go-bot/internal/risk"
	"tg-go-bot/internal/telemetry"
	"tg-go-bot/internal/tgapi"
)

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
		if me, err := tgapi.GetMe(bot); err == nil {
			selfID = me.ID
			selfIDSet = true
		}
	}
	return selfIDSet && msg.From.ID == selfID
}

// ── 处理群消息 ────────────────────────────────────────────

// HandleGroupMessageWithUpdateID records the source update version before the
// ordinary pipeline can enqueue asynchronous model work.
func HandleGroupMessageWithUpdateID(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, updateID int) bool {
	if msg == nil || msg.Chat == nil || !registerMessageVersion(msg.Chat.ID, msg.MessageID, updateID) {
		return true
	}
	return HandleGroupMessage(bot, msg)
}

// HandleEditedGroupMessage performs content-only re-review. A current-version
// high-confidence primary-model result may enter the unified Policy review
// path, but this handler never auto-restricts or invokes the ordinary account,
// repeat, history, probe, rotation, or immediate-punishment paths.
func HandleEditedGroupMessage(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, updateID int) bool {
	if msg == nil || msg.Chat == nil || !registerMessageVersion(msg.Chat.ID, msg.MessageID, updateID) {
		return true
	}
	if msg.From == nil || strings.HasPrefix(strings.TrimSpace(msg.Text), "/") || !common.IsModerationEnabled(msg.Chat.ID) {
		return false
	}
	if isAdmin, known := isChatAdmin(bot, msg.Chat.ID, msg.From.ID); known && isAdmin {
		return false
	}
	if msg.Checklist != nil || msg.Poll != nil {
		return reviewStructuredMessage(bot, msg)
	}
	text := editedReviewContent(msg)
	if common.GetEffectivePolicy(msg.Chat.ID).Moderation.AI {
		submitAITask(editedReviewTask(bot, msg, updateID, text))
	}
	return true
}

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
	// Entry-review protection is a hard boundary before any content, account or
	// behavior classifier.  Telegram may deliver a message before the mute
	// request reaches the server; consume it as a delete+mute and never let an
	// automatic ban/cross-group sync be derived from a pending user.
	if common.IsManagedGroup(chatID) && admission.IsPendingForGroup(userID, chatID) {
		if admission.QueuePendingMute(bot, userID, chatID, "captcha-pending-message") {
			deleteMessageWithRetry(bot, chatID, msg.MessageID)
			tgapi.EnqueueText(bot, chatID,
				fmt.Sprintf("⏳ %s 尚未完成入群验证，消息已删除并保持禁言；完成任一关联群验证码后自动恢复发言。", moderationDisplayName(msg.From.FirstName, msg.From.LastName)),
				"", common.DeleteDelay, tgapi.DeleteReasonSystem)
			telemetry.RecordEvent(telemetry.Event{Type: "decision", ChatID: chatID, UserID: userID, Action: "restrict", Outcome: "queued", Detail: "captcha_pending"})
		}
		return true
	}
	if msg.Checklist != nil || msg.Poll != nil {
		return reviewStructuredMessage(bot, msg)
	}
	// 08-09 5.1：记录机器人首次见到该用户的时间（账号年龄信号，新号+试探=实锤）
	ensureProbeStateLoaded()
	firstSeenNow := recordFirstSeenInChat(chatID, userID)
	// 媒体消息（图片/视频等）的正文在 caption 里，必须一并纳入审核——大量广告把正文放图片 caption（如「🔥TG号：+1美国0.2…」），只读 Text 会整个漏掉
	// R165：同时兼容 Telegram 新版/嵌套载体（ExtraVisibleText），彻底消除结构化载体盲区。
	originalText := strings.TrimSpace(msg.Text)
	if originalText == "" {
		originalText = strings.TrimSpace(msg.Caption)
	}
	if originalText == "" {
		originalText = strings.TrimSpace(msg.ExtraVisibleText)
	}
	text := originalText
	// 转发/引用评论（08-06）：把被引用内容并入判定（垃圾号引用广告再评论短词，单看评论漏检）
	text = mergeReplyText(text, msg.ReplyToMessage)
	// R95（10-07 实锤）：外部引用（external_reply，回复频道/其他群消息）不填 ReplyToMessage，
	// 只在 msg.Quote 给片段。@d8fkf 回复频道 @sohu02「搜狐能量资源收购、批发」的帖子，
	// 正文仅「渠道已开，能量资源快速对接！」，广告主体（@SoHuPiFa/资源经理/批发/收购）
	// 全在 quote 里 → 只读正文时三层全盲、被本地放行。与内部引用同策略合并判定。
	text = mergeQuotedText(text, msg.ReplyToMessage, msg.Quote)
	views := moderationmessage.NewTextEnvelopeWithContext(originalText, text, normalizeForDetection)
	rawText := views.CombinedRaw // 保留组合后的原文：生僻字试探在归一化前判断
	// 混淆归一化（R1）：剥离 CJK 间分隔符（./·/空格/emoji/零宽），
	// 后续 关键词/贝叶斯/重复检测/跨用户重复/联合评分/AI 全部用归一化文本（免.税→免税）
	text = views.Detection
	dedupeText := stripEdgeRandomSalt(views.CanonicalDedupe)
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
	// Observe each eligible ordinary message before local fast-path rules can
	// return. Use the sender's own text only: quoted/replied content must not
	// become behavioral history attributed to the quoting user. This remains a
	// review-priority hint only and cannot affect local decisions.
	var temporalHint string
	if !msg.From.IsBot && !strings.HasPrefix(strings.TrimSpace(originalText), "/") && !isModerationHelpQuery(originalText) {
		temporalHint = observeTemporalFunnel(chatID, userID, originalText, time.Now())
	}
	settings := common.GetEffectivePolicy(chatID)
	incStats(&statsMessages)
	startedAt := time.Now()
	defer func() { observeHandlerDuration(time.Since(startedAt)) }()

	// 获取用户显示名（FirstName + LastName + @用户名）——Telegram 会把昵称拆到两个字段；
	// 只取 FirstName 会遗漏写在 LastName 的引流词，进而绕过账号签名与本地疑点门控。
	displayName := moderationDisplayName(msg.From.FirstName, msg.From.LastName)
	userName := moderationUserName(msg.From.FirstName, msg.From.LastName, msg.From.UserName)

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

	// 人工投票裁决只作用于当前消息及其审核情景。历史投票不作为后续
	// 文本或账号硬规则；新消息继续走当前的规则、昵称、简介和模型信号判断。

	// ── 变体消息先删后判（08-09 R49 用户规则：变体=规避意图信号，消息不留群）──
	// 变体信号：零宽字符 / 圈号数字 / 罕见异体谐音字（不含正常繁体——台湾群繁体正常）。
	// 08-10 R51 扩展：数字混淆（财务大写数字 壹贰叁/字母 o 代 0：壹日2oo0）同属规避意图信号。
	// 删除非惩罚（可重发），管理员豁免（放管理员检查之后）；删除后继续走完整判定链
	// （关键词/联合评分/贝叶斯/R48 账号签名/AI），封禁与否由判定链决定——
	// 即使 AI 判 normal 变体消息也不残留群内（此前 面附/可任意姿势/气质少妇一③⑧⑧ 等
	// 变体文案被 AI normal 1.00 放行留群，正是本规则要消除的）。
	rawHasEvasion := isVariantEvasion(rawText) || hasNumeralEvasion(rawText)
	if rawHasEvasion {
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
	preHistory := getHistory(chatID, userID)
	preHistLen := len(preHistory)
	repeatCount := countRepeats(chatID, userID, text)
	newcomer := isNewcomerOrYoungInChat(bot, chatID, userID)
	newBotFirstMessage := newBotFirstMessageReview(msg.From.UserName, newcomer, firstSeenNow)
	if newcomer && msg.ReplyToMessage == nil && preHistLen <= 1 {
		bio, bScore, _ := resolveBioForUncertain(bot, userID, text, preHistLen, uScore, repeatCount, isForwarded(msg))
		switch {
		case uScore >= 50:
			log.Printf("[招嫖账号签名] %s(%d) in %s 新号+昵称实锤(U%d) -> 封禁 | %s",
				userName, userID, common.GetGroupName(chatID), uScore, truncate(text, 30))
			handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", repeatCount,
				ruleEvidence("账号签名规则", fmt.Sprintf("新账号 + 昵称广告特征（评分 %d）", uScore)))
			return true
		case bScore >= 35:
			log.Printf("[招嫖账号签名] %s(%d) in %s 新号+简介实锤(B%d) -> 封禁 | %s",
				userName, userID, common.GetGroupName(chatID), bScore, truncate(text, 30))
			handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", repeatCount,
				ruleEvidence("账号签名规则", fmt.Sprintf("新账号 + 个人简介广告特征（评分 %d）", bScore)))
			return true
		case bScore >= 20 && uScore >= 20:
			log.Printf("[招嫖账号签名] %s(%d) in %s 新号+昵称人设(U%d)+简介(B%d) -> 封禁 | %s",
				userName, userID, common.GetGroupName(chatID), uScore, bScore, truncate(text, 30))
			handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", repeatCount,
				ruleEvidence("账号签名规则", fmt.Sprintf("新账号 + 昵称人设与个人简介广告特征（昵称%d/简介%d）", uScore, bScore)))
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
			handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", repeatCount,
				ruleEvidence("账号签名规则", fmt.Sprintf("新账号 + 个人简介引流特征（评分 %d）", bScore)))
			return true
		case shouldVoteAfterGarbageProfileSignal(preHistory, bio, bScore):
			// 已删除的首条乱码仍会进入 history；下一条若是新号、非回复且简介已有
			// 联系入口，但分数尚不足直接处置，则交由社区裁决，避免“放宽历史长度”
			// 把更宽的正常用户范围直接升级为处罚。
			log.Printf("[新号首轮信号] %s(%d) in %s 首条乱码+简介引流(B%d) -> 禁言+投票 | %s",
				userName, userID, common.GetGroupName(chatID), bScore, truncate(text, 30))
			startVoteFlow(bot, msg, chatID, userID, userName, text, text, preHistLen, uScore, repeatCount, isForwarded(msg), "新号首轮乱码+简介引流")
			return true
		}
	}

	// ── R155（P3-1）：黑产昵称家族集群联防（60m 内 ≥2 同家族马甲高置信违规 → 新马甲首条即拦截）──
	if matched, skel, clones := checkFamilyClusterAlert(userID, displayName, preHistLen); matched {
		log.Printf("[家族集群] %s(%d) in %s 命中活跃黑产昵称家族(%s, 已有%d马甲) -> 首条拦截 | %s",
			userName, userID, common.GetGroupName(chatID), skel, clones, truncate(text, 30))
		handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", repeatCount,
			ruleEvidence("昵称家族集群规则", fmt.Sprintf("命中 60 分钟内活跃黑产昵称家族（已拦截 %d 个同模板马甲）", clones)))
		return true
	}

	// ── 转发消息回复者监测（08-08 用户规则：对回复转发消息的人重点监测昵称/简介，发现问题封禁）──
	// 放管理员检查之后：封禁属惩罚性动作，管理员豁免（TG 也无法封禁管理员）。
	// 无违规 → 返回 false 继续走正常审核链。
	if auditReplyToForward(bot, msg, chatID, userID, userName, text) {
		return true
	}

	// 所有 bot 消息一律删除（PostBot 等转发 bot 是主要垃圾来源）；自己 bot 跳过
	if msg.From != nil && msg.From.IsBot && !isSelfBot(bot, msg) {
		botName := msg.From.FirstName
		if msg.From.UserName != "" {
			botName = botName + "(@" + msg.From.UserName + ")"
		}
		log.Printf("[Bot消息] %s(%d) in %s -> 删除 | %s",
			botName, userID, common.GetGroupName(chatID), truncate(msg.From.FirstName, 20))
		deleteMessageWithRetry(bot, chatID, msg.MessageID)
		return true
	}
	// 自己 bot 的消息跳过
	if isSelfBot(bot, msg) {
		return true
	}

	// ── 联系人名片检测 ──
	if msg.Contact != nil {
		contactName := msg.Contact.FirstName + msg.Contact.LastName
		phone := msg.Contact.PhoneNumber
		log.Printf("[审核] 联系人分享 %s(%d) 在 %s -> 直接拦截 | %s %s",
			displayName, userID, common.GetGroupName(chatID), contactName, phone)
		handleSpamWithEvidence(bot, msg, chatID, userID, userName, "[联系人名片] "+contactName+" "+phone, "ad", 0,
			ruleEvidence("联系人名片规则", "分享联系人名片，直接拦截"))
		return true
	}

	// ── 转发刷屏检测（08-03 用户反馈：垃圾号换号大量转发其他群消息，文本无敏感词）──
	// 转发动作本身是行为信号：短时间窗口内转发过多 / 多账号轮换转发 → 删+警告，二次触发封禁。
	// 放在空文本检查之前：转发图片/视频（无 Text/Caption）也必须过行为检测。
	if checkForwardFlood(bot, msg, chatID, userID, text) {
		return true
	}

	// 空文本（纯图片/视频/文件）处理
	if text == "" {
		// 新号 + bot 后缀 + 首见首条无文本媒体 → 禁言+投票（平台侧规则，保留）
		if newBotFirstMessageReview(msg.From.UserName, isNewcomerOrYoungInChat(bot, chatID, userID), firstSeenNow) {
			log.Printf("[新号bot首条媒体] %s(%d) in %s -> 禁言+投票 | 无文本媒体消息",
				userName, userID, common.GetGroupName(chatID))
			startVoteFlow(bot, msg, chatID, userID, userName, "[新号 bot 后缀首条媒体]", "", 0, 0, 0, isForwarded(msg), "新号+bot后缀+首条媒体")
			return true
		}
		// 转发媒体：广告号换账号批量转发其他群媒体无文字时，
		// 文本/关键词/AI 检测天然盲区，转发行为是唯一信号——
		// R64 修复：转发图片/视频一律删除（08-11 实锤：转发频道图片无 caption 全链路漏判）
		// R146 补齐：叠加 24h 低频累计（emptyFwdDailyWarn=4），拦截每小时发 1 次绕过 10 分钟窗口的转发机器人。
		if isForwarded(msg) {
			rn := msg.From.FirstName
			if msg.From.UserName != "" {
				rn = rn + " (@" + msg.From.UserName + ")"
			}
			emptyCnt := emptyForwardCount(userID)
			dailyCnt := recordDailyEmptyForward(userID)
			if emptyCnt >= emptyFwdWarn || dailyCnt >= emptyFwdDailyWarn {
				log.Printf("[转发媒体] %s(%d) in %s 批量/持续转发空文本媒体(10m=%d/24h=%d) -> 删除+警告 | %s",
					rn, userID, common.GetGroupName(chatID), emptyCnt, dailyCnt, truncate(msg.From.FirstName, 20))
				handleWarn(bot, msg, chatID, userID, rn, "[转发媒体]", "检测到持续/批量转发媒体消息，已删除。请勿转发广告/垃圾内容。")
			} else {
				log.Printf("[转发媒体] %s(%d) in %s 转发纯图/视频 -> 删除(10m=%d/3, 24h=%d/4) | %s",
					rn, userID, common.GetGroupName(chatID), emptyCnt, dailyCnt, truncate(msg.From.FirstName, 20))
			}
			deleteMessageWithRetry(bot, chatID, msg.MessageID)
			return true
		}
		// 非转发纯图片/视频/文件：图片下方菜单按钮文本也是常见引流载体（"加我""私聊""看主页" 等）
		// R63 实锤（09-29）：PostBot 发的引流图带 inline keyboard（点击.加我.联系/同城.速约 → t.me/xxx），
		// 按钮文字+URL 全链路不读 → 静默放行。按钮命中广告词/t.me 即封。
		if msg.ReplyMarkup != nil && checkInlineKeyboardSpam(msg.ReplyMarkup) {
			log.Printf("[纯图菜单] %s(%d) in %s 纯图+菜单按钮广告 -> 封禁 | %s",
				userName, userID, common.GetGroupName(chatID), truncate(msg.From.FirstName, 20))
			handleSpam(bot, msg, chatID, userID, userName, "[纯图+菜单]", "photo", repeatCount)
			return true
		}
		// 纯图场景更保守：昵称高可疑但无内容证据 → 交 AI 判定（防误伤正常用户改名/换昵称）
		// 简介和昵称只能作为纯图的辅助上下文，不单独触发限制；Qwen 会检查实际图片。
		if isNewcomerOrYoungInChat(bot, chatID, userID) && preHistLen <= 1 && uScore >= 50 {
			// 新号+首条+高可疑昵称+纯图 → 交 AI
			if settings.Moderation.AI {
				histForAI := getHistory(chatID, userID)
				var histSlice []string
				if len(histForAI) > 0 {
					for _, h := range histForAI {
						histSlice = append(histSlice, h)
					}
				}
				submitAITask(&aiTask{
					bot:                        bot,
					msg:                        msg,
					chatID:                     chatID,
					userID:                     userID,
					userName:                   userName,
					text:                       "[纯图/无caption]",
					history:                    histSlice,
					kwHint:                     nil,
					repeatCount:                repeatCount,
					uScore:                     uScore,
					cScore:                     0,
					uReasons:                   uReasons,
					isNewcomer:                 true,
					hasPhoto:                   true,
					preserveMessageUntilResult: true,
				})
				return true
			}
		}
		// 新号 + 孤立首条 + 纯图 → 可疑，交 AI 判定（AI 结合昵称/历史/行为判断）
		if isNewcomerOrYoungInChat(bot, chatID, userID) && preHistLen <= 1 {
			// R165：记录空文本载体诊断信息，消除未知 Telegram 载体盲区。
			log.Printf("[空文本载体] %s(%d) in %s msg=%d photo=%d video=%v anim=%v doc=%v sticker=%v extReply=%v keys=%v",
				userName, userID, common.GetGroupName(chatID), msg.MessageID, len(msg.Photo),
				msg.Video != nil, msg.Animation != nil, msg.Document != nil, msg.Sticker != nil,
				msg.ExternalReply != nil, msg.RawTopKeys)
			// R165：新号 30 分钟内连续刷屏无文本媒体（无正常聊天历史）→ ≥4 条直接删除+禁言投票，≥3 条叠加高风险信号送 AI。
			emptyMediaCnt := recordNewcomerEmptyMedia(chatID, userID, time.Now(), msg.MediaGroupID)
			if emptyMediaCnt >= 4 {
				log.Printf("[空媒体刷屏] %s(%d) in %s 新号30分钟内连续发送 %d 条无文本媒体 -> 删除+投票",
					userName, userID, common.GetGroupName(chatID), emptyMediaCnt)
				startVoteFlow(bot, msg, chatID, userID, userName, "[纯图/无caption]", "", preHistLen, uScore, emptyMediaCnt, isForwarded(msg),
					fmt.Sprintf("新号30分钟内连续发送%d条无文本媒体/刷屏", emptyMediaCnt))
				return true
			}
			mediaCScore := 0
			var mediaCReasons []string
			if emptyMediaCnt >= 3 {
				mediaCScore = 40
				mediaCReasons = []string{fmt.Sprintf("新号30分钟内连续发送%d条无文本媒体/刷屏", emptyMediaCnt)}
			}
			// 懒拉简介辅助判断
			var bScore int
			var bio string
			var bReasons []string
			if settings.Moderation.Bio {
				bio, bScore, bReasons = resolveBioForUncertain(bot, userID, text, preHistLen, uScore, repeatCount, false)
			}
			// 新号 + 纯图但简介干净 → 交 AI 判定
			if settings.Moderation.AI {
				histForAI := getHistory(chatID, userID)
				var histSlice []string
				if len(histForAI) > 0 {
					for _, h := range histForAI {
						histSlice = append(histSlice, h)
					}
				}
				submitAITask(&aiTask{
					bot:                        bot,
					msg:                        msg,
					chatID:                     chatID,
					userID:                     userID,
					userName:                   userName,
					text:                       "[纯图/无caption]",
					history:                    histSlice,
					kwHint:                     nil,
					repeatCount:                repeatCount,
					uScore:                     uScore,
					cScore:                     mediaCScore,
					uReasons:                   uReasons,
					cReasons:                   mediaCReasons,
					bioText:                    bio,
					bioScore:                   bScore,
					bioReasons:                 bReasons,
					isNewcomer:                 true,
					hasPhoto:                   true,
					preserveMessageUntilResult: true,
				})
				return true
			}
			return true
		}
		// 老用户纯图也交 Qwen 看图片内容；只有模型确认违规或进入复核时才删除，
		// normal 结果保留图片，避免弱简介/昵称信号导致内容丢失。
		if settings.Moderation.AI {
			// 懒拉简介辅助判断（纯图无内容证据，简介是重要辅助信号）
			var bio string
			var bScore int
			var bReasons []string
			if settings.Moderation.Bio {
				bio, bScore, bReasons = resolveBioForUncertain(bot, userID, text, preHistLen, uScore, repeatCount, false)
			}
			// 简介/昵称只是 Qwen 上下文，不独立处罚；正常结果保留原图片。
			log.Printf("[纯图AI] %s(%d) in %s 老用户纯图 -> 提交Qwen复核 | %s",
				userName, userID, common.GetGroupName(chatID), truncate(msg.From.FirstName, 20))
			histForAI := getHistory(chatID, userID)
			var histSlice []string
			if len(histForAI) > 0 {
				for _, h := range histForAI {
					histSlice = append(histSlice, h)
				}
			}
			submitAITask(&aiTask{
				bot:                        bot,
				msg:                        msg,
				chatID:                     chatID,
				userID:                     userID,
				userName:                   userName,
				text:                       "[纯图/无caption]",
				history:                    histSlice,
				kwHint:                     nil,
				repeatCount:                repeatCount,
				uScore:                     uScore,
				cScore:                     0,
				uReasons:                   uReasons,
				bioText:                    bio,
				bioScore:                   bScore,
				bioReasons:                 bReasons,
				isNewcomer:                 false,
				hasPhoto:                   true,
				preserveMessageUntilResult: true,
			})
			return true
		}
		// AI 关闭时，老用户纯图放行（正常用户发图片是常见行为）
		return true
	}

	// R146：转发纯 emoji 刷屏（现网实锤：DMA/外挂引流号频繁转发仅含 ✨✨✨✨✨✨✨ 的频道贴，
	// 文本无实质内容却绕过空文本转发路径反复消耗 AI 并刷屏）。仅当转发且去 emoji/空白后为空且 emoji≥4 才拦截，
	// 正常转发带 1-2 个反应 emoji 不误伤。
	if isForwarded(msg) && dedupeText == "" && utf8.RuneCountInString(strings.TrimSpace(text)) >= 4 {
		dailyCnt := recordDailyEmptyForward(userID)
		if dailyCnt >= emptyFwdDailyWarn && !noBanGroup(chatID) {
			log.Printf("[转发纯表情] %s(%d) in %s 24h 累计转发纯表情 %d 次 -> 封禁 | %s",
				userName, userID, common.GetGroupName(chatID), dailyCnt, truncate(text, 20))
			handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", 0,
				ruleEvidence("纯表情转发刷屏规则", fmt.Sprintf("24小时内重复转发无正文纯表情消息达到 %d 次", dailyCnt)))
		} else if dailyCnt >= 2 || uScore >= 35 {
			log.Printf("[转发纯表情] %s(%d) in %s 转发纯表情刷屏(24h=%d/U%d) -> 删除+警告 | %s",
				userName, userID, common.GetGroupName(chatID), dailyCnt, uScore, truncate(text, 20))
			handleWarn(bot, msg, chatID, userID, userName, text, "检测到频繁转发无正文纯表情广告消息，已删除。")
		} else {
			log.Printf("[转发纯表情] %s(%d) in %s 转发纯表情 -> 删除(24h=%d/4) | %s",
				userName, userID, common.GetGroupName(chatID), dailyCnt, truncate(text, 20))
			deleteMessageWithRetry(bot, chatID, msg.MessageID)
		}
		return true
	}

	// ── 转发图片一律先删再判（R66，08-17 实锤：转发女性自拍无 caption/短 caption 全链路漏判）──
	// 转发图片是常见引流载体（美女图/二维码/价格表），图片本身无法关键词检测，
	// caption 太短无关键词命中，AI 对转发偏宽松 → 三重盲区叠加。
	// 与 R64（空文本转发删除）互补：R64 覆盖无 caption，本规则覆盖有 caption。
	// 先删后判：即使 AI 判 normal、本地规则不命中，转发图片也不残留群内。
	// 误伤防护：NoBan 群不变（避免误伤正常分享）；非转发图片走原链路。
	if isForwarded(msg) && msg.Photo != nil && !noBanGroup(chatID) {
		rn := msg.From.FirstName
		if msg.From.UserName != "" {
			rn = rn + " (" + msg.From.UserName + ")"
		}
		log.Printf("[转发图片] %s(%d) in %s 转发图片(caption=%q) -> 立即删除+继续判定 | %s",
			userName, userID, common.GetGroupName(chatID), truncate(text, 30), truncate(msg.From.FirstName, 20))
		deleteMessageWithRetry(bot, chatID, msg.MessageID)
	}

	// 消息是否包含发送者本人昵称/用户名（自我引流：广告文案里带自己名字 = 自卖实锤）
	nameInText := containsOwnName(text, displayName, msg.From.UserName)

	// ── 转发 + 无意义短词实锤（08-05 用户规则）──
	// 垃圾号转发其他群消息、转发文本是无意义短词（洗咪/好做/在岗 实测）——
	// 转发动作 + 超短无意义文本 = 强垃圾签名：已知试探词哪怕只发一条也直接封禁；
	// 其他超短非白名单词（拿不准）→ 禁言 + 群友投票，不静默放行。
	if checkForwardedProbe(bot, msg, chatID, userID, userName, text) {
		return true
	}

	// ── 跨用户重复文案检测：≥3 个不同用户发送同文案 → 刷屏垃圾，直接封禁 ──
	// 08-09 顺序修正：置于 AI 判定缓存之前——跨用户重复是「多人协调」信号（R8），
	// 与单条内容判定无关；此前 AI normal 判定被缓存后，第 2/3 个同文案用户直接命中
	// 缓存放行，跨用户层永远不触发（黑盒测试实锤：需 AI uncertain 才绕过缓存）。
	if markCrossUserDupWithKey(chatID, userID, dedupeText) {
		log.Printf("[跨用户重复] %s(%d) in %s 文案已刷屏 -> 封禁 | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 40))
		handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", 0,
			ruleEvidence("跨用户重复规则", "同一文案由多个不同用户重复发送，判定为刷屏"))
		return true
	}

	// ── 跨群同文案协同封禁（08-11 R56 实锤：有号做演员涞 5 账号 4 群 25 分钟轮发）──
	// 同文案在 ≥2 个不同群被 ≥2 个不同账号 1h 内发出 = 分群行动的协调信号（用户规则：
	// 这么多群里重复出现这种话直接封禁）。置于 AI 判定缓存之前（同 R8 跨用户重复教训：
	// 缓存命中会绕过协调信号）。归一化文本匹配（涞→来/叚→假/2ooo→2000 变体互通）。
	// 消息先删（不留群，用户规则「不要他妈的再出现了」），再按阈值投票或封禁。
	campaignRisk := campaignRiskText(text)
	if tier, users, chats := markCrossGroupCampaignWithKey(userID, chatID, dedupeText); tier > 0 {
		log.Printf("[跨群同文案] %s(%d) in %s 协同刷屏(账号%d/群%d) -> %s | %s",
			userName, userID, common.GetGroupName(chatID), users, chats,
			map[int]string{1: "删+禁言+投票", 2: "封禁"}[tier], truncate(text, 40))
		if tier >= 2 {
			handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", 0,
				ruleEvidence("跨群协同规则", fmt.Sprintf("同一文案在 %d 个账号、%d 个群中重复出现", users, chats)))
		} else {
			// 删除后再投票：投票确认正常自动解禁言（禁言+投票由 startVoteFlow 完成，
			// 但它不删消息——先删，避免垃圾文案在投票期间残留群内）
			deleteMessageWithRetry(bot, chatID, msg.MessageID)
			startVoteFlow(bot, msg, chatID, userID, userName, text, text, len(getHistory(chatID, userID)), 0, 0, isForwarded(msg), "跨群同文案")
		}
		return true
	}

	// ── AI 判定缓存：同文案已被检测过 → O(1) 直接按缓存判定（不重复调 AI） ──
	// 管理员/人工权威记忆已在上方处理；AI 的普通文案缓存不能绕过新号 bot 后缀
	// 首条的账号级加强审核，否则同文案曾被判 normal 会重新制造漏判。
	if !newBotFirstMessage && handleCachedVerdict(bot, msg, chatID, userID, userName, text, 0) {
		return true
	}

	// ── SimHash 近似重复：与已知垃圾文案指纹相似（改字/加 emoji 变体）→ 拦截 ──
	if isSimilarToKnownSpam(text) {
		log.Printf("[SimHash] %s(%d) in %s 近似垃圾变体 -> 拦截 | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 40))
		handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", 0,
			ruleEvidence("相似内容规则", "与已确认的垃圾文案指纹高度相似"))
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
			kwResult = &common.AnalysisResult{
				Category:   "ad",
				Confidence: 0.90,
				Origin:     "keyword",
				Reason:     "命中数字混淆与金额结构规则",
			}
		}
	}
	// ── R133 / R160：多机器人提及刷屏前置（单条消息点名 ≥2 个不同 @xxxbot 账号）──
	// 置于转发关键词警告之前，防止转发或叠加中置信词时被提前降级为 score=50 仅警告。
	if n := distinctBotMentions(text); n >= 2 {
		log.Printf("[多机器人提及] %s(%d) in %s 单条提及 %d 个不同 bot 账号 -> 处置 | %s",
			userName, userID, common.GetGroupName(chatID), n, truncate(text, 30))
		handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", repeatCount,
			ruleEvidence("多机器人提及规则", fmt.Sprintf("单条消息提及 %d 个不同机器人账号（邀请刷屏特征）", n)))
		return true
	}
	// 转发消息内容重点检测（08-07 用户规则：垃圾号用多个账号转发自己频道的内容，
	// 转发的内容本身就是违规本体——重点检测转发的消息，他就是靠转发规避直接发送被拦）：
	//   ≥0.85 → 直接封禁（与普通消息一致）；0.5-0.85 中置信 → 禁言+投票，
	//   不静默交 AI（AI 对转发偏宽松「正常用户转发则放行」正是漏检主因）
	if kwResult != nil && isForwarded(msg) {
		if kwResult.Confidence >= 0.85 {
			log.Printf("[转发关键词] hit: %s (%.2f) | %s", kwResult.Category, kwResult.Confidence, truncate(text, 40))
			evidence := keywordEvidence(kwResult)
			signal, _ := keywordSignal(kwResult)
			submitScoredDecision(scoredDecisionRequest{
				bot: bot, msg: msg, chatID: chatID, userID: userID, userName: userName,
				text: text, category: kwResult.Category, repeatCount: repeatCount, evidence: evidence,
				signal: signal, noBan: noBanDeleteNotice,
			})
			return true
		}
		if kwResult.Confidence >= 0.5 {
			// uScore 在此分支尚未计算（联合评分在下方），传 0：isForward=true 已足够触发简介拉取
			evidence := keywordEvidence(kwResult)
			signal, _ := keywordSignal(kwResult)
			submitScoredDecision(scoredDecisionRequest{
				bot: bot, msg: msg, chatID: chatID, userID: userID, userName: userName,
				text: text, category: kwResult.Category, repeatCount: repeatCount, evidence: evidence,
				signal: signal, voteText: "[转发] " + text, historyLen: len(hist), isForward: true,
				tag: "转发关键词", noBan: noBanWarn,
			})
			return true
		}
	}
	// R68 封禁状态记忆：曾被 handleSpam 处置过（判 ad/porn）的账号，首条不再享受
	// 本地放行、中置信关键词直接视作可疑上下文（09-23 菲菲 6694332768 实锤：
	// 23:42 判 ad 禁言 30 分钟到期后，03:09 换文案「寂寞找个互动男」首条再次放行）。
	adJudged := wasAdJudged(userID)
	if kwResult != nil && kwResult.Confidence >= 0.85 {
		if shouldShieldVeteranKeywordDirectBan(len(hist), isNewcomerOrYoungInChat(bot, chatID, userID), adJudged, isForwarded(msg), rawHasEvasion, uScore, repeatCount, text, settings.Moderation.Bio && cachedBioNeedsReview(userID)) {
			log.Printf("[老群友护盾] %s(%d) in %s 历史%d条且画像干净，命中高置信词 %s(%.2f) -> 跳过直封，交 AI 结合历史复核 | %s",
				userName, userID, common.GetGroupName(chatID), len(hist), kwResult.Category, kwResult.Confidence, truncate(text, 40))
			telemetry.RecordEvent(telemetry.Event{
				Type:    "veteran_shield",
				ChatID:  chatID,
				UserID:  userID,
				Action:  "downgrade_to_ai",
				Outcome: "triggered",
				Detail:  fmt.Sprintf("hist=%d;cat=%s;conf=%.2f", len(hist), kwResult.Category, kwResult.Confidence),
			})
		} else {
			log.Printf("[关键词快速] hit: %s (%.2f) | %s", kwResult.Category, kwResult.Confidence, truncate(text, 40))
			evidence := keywordEvidence(kwResult)
			signal, _ := keywordSignal(kwResult)
			submitScoredDecision(scoredDecisionRequest{
				bot: bot, msg: msg, chatID: chatID, userID: userID, userName: userName,
				text: text, category: kwResult.Category, repeatCount: repeatCount, evidence: evidence,
				signal: signal, noBan: noBanDeleteNotice,
			})
			return true
		}
	}

	// 08-12 R60：中置信关键词（0.50-0.85，暧昧约人暗语 微醺/合得来/处对象 等难定罪类）
	// + 可疑上下文（新号/孤立首条/重复/昵称可疑/有判ad前科）→ 禁言+投票，不静默交 AI 也不直封。
	// 用户规则：这类消息标准处理是发起投票等结果，处理不好容易误伤——投票档天然防误伤
	// （确认正常自动解禁言）；转发路径已在上面单独处理（转发本身即强信号）。
	// R152（P0-2）：跨群风险记忆联动——在 NoBan 群 24h 内多次违规的账号流窜到其他托管群时，
	// 叠加共享风险分供联合评分、中置信关键词与 AI 复核使用（纯正常消息仍不单独封禁）。
	crossGroupNoBanBoost, crossGroupNoBanReason := crossGroupNoBanRiskBoost(userID, chatID)
	// R153（P1-4）：24h 试探观察期状态机——老群友（历史 ≥10 且无违规）豁免；
	// 已在观察期内的账号后续发言/发图/转发自动抬高评分权重并优先送审。
	probeWatchActive, probeWatchBoost, probeWatchReason := evaluateProbeWatchFollowUp(userID, len(hist), false, msg.Photo != nil && len(msg.Photo) > 0, isForwarded(msg))
	if !probeWatchActive {
		maybeStartProbeWatch(userID, chatID, isNewcomerOrYoungInChat(bot, chatID, userID), len(hist), uScore, text, isForwarded(msg))
	}
	if kwResult != nil && kwResult.Confidence >= 0.5 &&
		(isNewcomerOrYoungInChat(bot, chatID, userID) || len(hist) <= 1 || repeatCount >= 2 || uScore >= 35 || adJudged || crossGroupNoBanBoost > 0 || probeWatchActive) {
		log.Printf("[中置信关键词] %s(%d) in %s hit %s %.2f + 可疑上下文(新号%v/孤立%v/重复%d/U%d/前科%v/规避%v) -> 评分处置 | %s",
			userName, userID, common.GetGroupName(chatID), kwResult.Category, kwResult.Confidence,
			isNewcomerOrYoungInChat(bot, chatID, userID), len(hist) <= 1, repeatCount, uScore, adJudged, rawHasEvasion, truncate(text, 30))
		evidence := keywordEvidence(kwResult)
		signal, _ := keywordSignal(kwResult)
		// R146 多独立证据共振：把规避字符、真实广告昵称（非泛化弱信号）、重复发送作为独立信号传入统一评分器，
		// 解决「特价叶180\u200c0」「花店老板娘38D 发 特价叶」「重复发 招募探花9000一部」因单信号 70<80 反复只拿警告的问题；
		// 无额外独立证据的单条中置信词保持原分（不误封正常用户）。
		signals := []risk.Signal{signal}
		if rawHasEvasion {
			evEv := ruleEvidence("变体规避规则", "正文含零宽/不可见或异体数字规避字符")
			signals = append(signals, signalWithPoints(evEv, kwResult.Category, 20))
		}
		if adBoostFromReasons(uReasons) >= 0.10 {
			nickEv := ruleEvidence("账号签名规则", fmt.Sprintf("昵称含明确广告/色情引流词（U%d）", uScore))
			signals = append(signals, signalWithPoints(nickEv, kwResult.Category, 15))
		}
		if repeatCount >= 2 {
			repEv := ruleEvidence("重复发送规则", fmt.Sprintf("重复发送同类可疑内容（%d 次）", repeatCount+1))
			signals = append(signals, signalWithPoints(repEv, kwResult.Category, 15))
		}
		submitScoredDecision(scoredDecisionRequest{
			bot: bot, msg: msg, chatID: chatID, userID: userID, userName: userName,
			text: text, category: kwResult.Category, repeatCount: repeatCount, evidence: evidence,
			signals: signals, voteText: text, historyLen: len(hist), usernameRisk: uScore,
			isForward: isForwarded(msg), tag: "中置信关键词+可疑上下文", noBan: noBanWarn,
		})
		return true
	}

	// 太短的消息跳过 AI（本地规则已检查过）
	// ── 联合评分（用户名 + 内容，本地算法，不耗 AI）──
	// uScore 已在 R48 账号签名处提前计算（同一变量），此处直接复用。
	cScore, cReasons, persona := contentScore(text, kwResult, repeatCount, nameInText)
	if containsZeroWidth(rawText) && !containsZeroWidth(text) {
		cScore += 25
		if cScore > 100 {
			cScore = 100
		}
		cReasons = append(cReasons, "含零宽/不可见规避字符")
	}
	if crossGroupNoBanBoost > 0 {
		cScore += crossGroupNoBanBoost
		if cScore > 100 {
			cScore = 100
		}
		cReasons = append(cReasons, crossGroupNoBanReason)
	}
	if probeWatchBoost > 0 {
		cScore += probeWatchBoost
		if cScore > 100 {
			cScore = 100
		}
		cReasons = append(cReasons, probeWatchReason)
	}
	// 个人简介不在本处拉取（08-07 用户规则：能直接判断的直接处理，不用拉简介）——
	// 简介只在「拿不准」的路径（交 AI 前 / 发起投票前）经 resolveBioForUncertain 懒拉取。

	// ── 生僻字试探通用规则（L2 字符频率机制，1-4 字）──
	// 全生僻字超短（轲抈/偭复/仩復/偭復仩…）→ 试探；白名单合法生僻词（邂逅/璀璨）不误伤。
	// 换词试探：同账号累计 ≥2 次（probe_state 持久化，跨重启）→ 封禁（R9 首次仅警告）
	if level, ok := rareProbeLevel(rawText); ok {
		probeN := bumpProbe(userID)
		if probeN >= settings.Behavior.ProbeBanCount || uScore >= 60 || repeatCount >= 2 {
			log.Printf("[生僻试探] %s(%d) in %s -> 封禁(L%d 累计%d) | %s", userName, userID, common.GetGroupName(chatID), level, probeN, truncate(text, 20))
			handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", repeatCount,
				ruleEvidence("生僻字试探规则", fmt.Sprintf("命中生僻字试探（等级 %d），且达到处置阈值", level)))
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
				handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", repeatCount,
					ruleEvidence("敏感短词规则", "敏感短词与可疑账号或重复行为组合命中"))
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
				handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", repeatCount,
					ruleEvidence("变体字试探规则", fmt.Sprintf("命中罕见变体字，并达到试探处置阈值（累计%d次）", probeN)))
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
				handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", repeatCount,
					ruleEvidence("无意义短消息规则", fmt.Sprintf("无意义短消息累计%d条，试探累计%d次", meaninglessCount, probeN)))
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
				handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", repeatCount,
					ruleEvidence("短词试探规则", fmt.Sprintf("超短试探累计%d次，轮换=%v，新账号=%v，跨群=%v", probeN, rotActive, newcomer, crossGroupActive)))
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
		// 08-06 R19 历史上曾把白名单短词 + 本群首次观测 + 非回复单独作为风险信号。
		// 该条件把“机器人没见过”误当成“账号可疑”，会拦住刚入群正常回复的老用户。
		// 保留计算仅供诊断；它不再单独触发删除、警告、禁言或投票，需有独立行为证据。
		// 08-06 R20 补丁：同账号连续重复同一短词 ≥3 次（AI 会无视重复信号，Sahil 洗饯×4
		// 实锤 normal 1.00）→ 也走投票，不静默放行。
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
		// 实锤：Faijan(8144848194) 北京新号首条「来人」全层漏 + AI(mimo挂→备胎) normal 1.00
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
				handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", repeatCount,
					ruleEvidence("新号孤立短词规则", fmt.Sprintf("新账号孤立短词累计%d次，达到处置阈值", probeN)))
				return true
			}
			log.Printf("[新号短词] %s(%d) in %s 新号孤立首条短词 -> 禁言+投票 | %s",
				userName, userID, common.GetGroupName(chatID), truncate(text, 20))
			startVoteFlow(bot, msg, chatID, userID, userName, text, text, len(hist), uScore, repeatCount, isForwarded(msg), "新号孤立首条短词")
			return true
		}
		if rotActive || shortCount >= 2 || uScore >= 35 || probeCount(userID) >= 1 || repeatCount >= 3 || crossGroupActive {
			startVoteFlow(bot, msg, chatID, userID, userName, text, text, len(hist), uScore, repeatCount, isForwarded(msg),
				fmt.Sprintf("短词+可疑上下文(轮换%v/短词%d/U%d/试探%d/重复%d/跨群%v)", rotActive, shortCount, uScore, probeCount(userID), repeatCount, crossGroupActive))
			return true
		}
		// 过短不再盲目放行（08-03 实锤：Sumit/Ibran 轮换发「洗咪/好做」试探数小时全部漏网，
		// 生僻字/敏感词/无意义ASCII 本地规则全不命中）：交给 AI 凭直觉判定——
		// AI 能看到昵称+历史+评分（昵称×内容联合判定、无意义短词试探），正常短消息照常放行。
		// 拿不准 → 懒拉简介辅助（简介实锤则直接投票，否则 bio 随任务喂 AI）
		profileUnavailable := false
		if settings.Moderation.Bio {
			profileStatus := ensureProfileForScreening(bot, userID)
			profileUnavailable = profileStatus == bioStatusNetworkUnavailable &&
				profileReviewWorthIt(text, len(hist), isNewcomerOrYoungInChat(bot, chatID, userID), uScore, cScore, repeatCount, isForwarded(msg))
			if profileUnavailable {
				log.Printf("[画像核验] %s(%d) 画像状态=%s，短消息进入保守复核 | %s", userName, userID, profileStatus.String(), truncate(text, 40))
			}
		}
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
			if profileUnavailable {
				return handleProfileUnavailable(bot, msg, chatID, userID, userName, text, false)
			}
			if newBotFirstMessage {
				log.Printf("[新号bot首条] %s(%d) in %s 未启用 AI -> 禁言+投票 | %s",
					userName, userID, common.GetGroupName(chatID), truncate(text, 40))
				startVoteFlow(bot, msg, chatID, userID, userName, text, text, len(hist), uScore, repeatCount, isForwarded(msg), "新号+bot后缀+首条")
				return true
			}
			return false
		}
		submitAITask(&aiTask{
			bot:                bot,
			msg:                msg,
			chatID:             chatID,
			userID:             userID,
			userName:           userName,
			text:               text,
			semanticHint:       auxiliaryCandidateHint(views.CandidateViews),
			history:            hist,
			kwHint:             kwResult,
			repeatCount:        repeatCount,
			uScore:             uScore,
			cScore:             cScore,
			uReasons:           uReasons,
			cReasons:           cReasons,
			rotationActive:     rotActive,
			rotationUsers:      rotUsers,
			rotationTexts:      rotTexts,
			shortCount:         shortCount,
			isForward:          isForwarded(msg),
			nameInText:         nameInText,
			crossGroup:         crossGroupActive,
			campaignRisk:       campaignRisk,
			bioText:            bio,
			bioScore:           bScore,
			bioReasons:         bReasons,
			isNewcomer:         newcomer,
			newBotFirstMessage: newBotFirstMessage,
			temporalHint:       temporalHint,
			profileUnavailable: profileUnavailable,
			hasPhoto:           msg.Photo != nil && len(msg.Photo) > 0,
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

	if category, confidence, signal, ok := jointSignal(uScore, cScore, persona); ok {
		evidence := ruleEvidence("联合评分规则", fmt.Sprintf("用户名与消息内容联合评分：U%d/C%d", uScore, cScore))
		signal = signalWithPoints(evidence, category, signal.Points)
		log.Printf("[联合评分] %s(%d) -> %s %.0f%% (score=%d) | U=%d C=%d | %s", userName, userID, category, confidence*100, signal.Points, uScore, cScore, truncate(text, 40))
		submitScoredDecision(scoredDecisionRequest{
			bot: bot, msg: msg, chatID: chatID, userID: userID, userName: userName,
			text: text, category: category, repeatCount: repeatCount, evidence: evidence, signal: signal,
			voteText: text, historyLen: len(hist), usernameRisk: uScore, isForward: isForwarded(msg),
			tag: "联合评分", noBan: noBanDeleteNotice,
		})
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
		evidence := ruleEvidence("贝叶斯统计规则", fmt.Sprintf("垃圾文案统计分数 %.1f，证据量 %d 达到限制阈值", bayesScore, bayesEvidence))
		submitScoredDecision(scoredDecisionRequest{
			bot: bot, msg: msg, chatID: chatID, userID: userID, userName: userName,
			text: text, category: "ad", repeatCount: repeatCount, evidence: evidence,
			signal: restrictSignal(evidence, "ad"), noBan: noBanDeleteNotice,
		})
		return true
	}
	if bayesScore > settings.Moderation.BayesWarnScore && bayesEvidence >= settings.Moderation.BayesMinEvidence {
		// 中嫌疑：删除 + 警告提醒（不封禁）
		log.Printf("[贝叶斯] %s(%d) -> 警告 score=%.1f ev=%d | %s", userName, userID, bayesScore, bayesEvidence, truncate(text, 40))
		evidence := ruleEvidence("贝叶斯统计规则", fmt.Sprintf("垃圾文案统计分数 %.1f，证据量 %d 进入警告档", bayesScore, bayesEvidence))
		submitScoredDecision(scoredDecisionRequest{
			bot: bot, msg: msg, chatID: chatID, userID: userID, userName: userName,
			text: text, category: "ad", repeatCount: repeatCount, evidence: evidence,
			signal: warningSignal(evidence, "ad"), noBan: noBanWarn,
		})
		return true
	}

	// ── AI 识别异步化：提交到 worker 池，不阻塞消息处理 ──
	// 3-4 字试探短词（如「洗咪咪」「在岗中」）也计入账号试探计数（持久化，跨重启）
	// 08-05 避免误杀：仅明确试探特征词计入，普通口语短词（周末去哪/笑死）不累计
	if isProbeCandidate(text) {
		bumpProbe(userID)
	}

	// ── 导航问句宽匹配（回复指向 https://t.me/example_search_index）──
	// 走到这里 = 本地规则全部放行（消息干净）；含「导航」的短问句 → 回复导航链接，不再交 AI。
	// 广告内容若含「导航」已被上方垃圾检测链拦截，到不了这里。
	if isNavQuery(text) {
		replyNav(bot, chatID, userName, userID, common.GetGroupName(chatID), 0)
		return true
	}

	// 本地明确正常直接放行；AI 只接收“存在疑点但本地无法定案”的消息。
	// 这一步既避免把所有普通聊天送入 AI 后删除，也显著降低模型并发和网络开销。
	// 画像核验在此处统一完成：每个活跃用户只在画像缓存失效时访问一次 Telegram。
	// 网络失败不是内容命中，但画像状态为 unavailable 时，短消息/新用户/转发等
	// 高价值场景不得把"没取到画像"当成"画像干净"直接放行。
	profileUnavailable := false
	if settings.Moderation.Bio {
		profileStatus := ensureProfileForScreening(bot, userID)
		profileUnavailable = profileStatus == bioStatusNetworkUnavailable &&
			profileReviewWorthIt(text, len(hist), isNewcomerOrYoungInChat(bot, chatID, userID), uScore, cScore, repeatCount, isForwarded(msg))
		if profileUnavailable {
			log.Printf("[画像核验] %s(%d) 画像状态=%s，当前消息进入保守复核 | %s", userName, userID, profileStatus.String(), truncate(text, 40))
		}
	}
	if !rawHasEvasion && !profileUnavailable && !(settings.Moderation.Bio && cachedBioNeedsReview(userID)) &&
		!(newcomer && isGroupBurstShieldActive(chatID)) &&
		localClearlyNormal(msg, text, kwResult, uScore, cScore, persona, repeatCount, rotActive, crossGroupActive, campaignRisk, adJudged, newBotFirstMessage) {
		// Independent, bounded shadow sampling; it cannot affect this local pass.
		if msg != nil {
			enqueueLowRiskObservation(lowRiskMessageContent(msg), chatID, msg.MessageID)
		}
		telemetry.RecordEvent(telemetry.Event{
			Type: "message_allow", ChatID: chatID, UserID: userID, MessageID: messageID(msg),
			Action: "allow", Outcome: "local_clean",
			StrategyFingerprint: StrategyFingerprint(),
			Payload: map[string]any{
				"textExcerpt": truncate(strings.TrimSpace(text), 240),
				"isForward":   isForwarded(msg),
				"isEdited":    msg != nil && msg.EditDate > 0,
				"hasPhoto":    msg != nil && len(msg.Photo) > 0,
				"historyLen":  len(hist),
				"isNewcomer":  newcomer,
				"uScore":      uScore,
				"cScore":      cScore,
				"userName":    truncate(strings.TrimSpace(userName), 64),
			},
		})
		log.Printf("[本地放行] %s(%d) in %s -> 明确正常 | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 40))
		return false
	}
	if isExternalReplyFromChannel(msg) {
		log.Printf("[外部引用] %s(%d) in %s 引用频道内容 -> 阻止本地放行，交 AI（先删）| %s", userName, userID, common.GetGroupName(chatID), truncate(text, 40))
	}
	// R68 观测日志：前科账号本可本地放行、被封禁状态记忆拦下的场景（其余情况交简介/AI 链路）
	if adJudged && localClearlyNormal(msg, text, kwResult, uScore, cScore, persona, repeatCount, rotActive, crossGroupActive, campaignRisk, false, newBotFirstMessage) {
		log.Printf("[前科拦截] %s(%d) in %s -> 曾判ad，首条不再本地放行 | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 40))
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
		if profileUnavailable {
			return handleProfileUnavailable(bot, msg, chatID, userID, userName, text, false)
		}
		if newBotFirstMessage {
			log.Printf("[新号bot首条] %s(%d) in %s 未启用 AI -> 禁言+投票 | %s",
				userName, userID, common.GetGroupName(chatID), truncate(text, 40))
			startVoteFlow(bot, msg, chatID, userID, userName, text, text, len(hist), uScore, repeatCount, isForwarded(msg), "新号+bot后缀+首条")
			return true
		}
		return false
	}
	submitAITask(&aiTask{
		bot:                bot,
		msg:                msg,
		chatID:             chatID,
		userID:             userID,
		userName:           userName,
		text:               text,
		semanticHint:       auxiliaryCandidateHint(views.CandidateViews),
		history:            hist,
		kwHint:             kwResult,
		repeatCount:        repeatCount,
		uScore:             uScore,
		cScore:             cScore,
		uReasons:           uReasons,
		cReasons:           cReasons,
		rotationActive:     rotActive,
		rotationUsers:      rotUsers,
		rotationTexts:      rotTexts,
		shortCount:         shortCount,
		isForward:          isForwarded(msg),
		nameInText:         nameInText,
		persona:            persona,
		crossGroup:         crossGroupActive,
		campaignRisk:       campaignRisk,
		adJudged:           adJudged,
		bioText:            bio,
		bioScore:           bScore,
		bioReasons:         bReasons,
		isNewcomer:         newcomer,
		newBotFirstMessage: newBotFirstMessage,
		temporalHint:       temporalHint,
		profileUnavailable: profileUnavailable,
		hasPhoto:           msg.Photo != nil && len(msg.Photo) > 0,

		preserveMessageUntilResult: kwResult == nil && disguisedRecruitmentText(strings.TrimSpace(text)),
	})
	return true
}
