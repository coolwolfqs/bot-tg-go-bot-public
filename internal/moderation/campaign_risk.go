package moderation

import (
	"regexp"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	moderationmessage "tg-go-bot/internal/moderation/message"
	"tg-go-bot/internal/tgapi"
)

func auxiliaryCandidateHint(candidates []moderationmessage.CandidateView) string {
	for _, candidate := range candidates {
		if candidate.Kind == "visual-confusable-ascii" && strings.TrimSpace(candidate.Text) != "" {
			return truncate(candidate.Text, 240)
		}
	}
	return ""
}

// checkInlineKeyboardSpam 检查内联菜单按钮文本是否含广告/引流词（R63 补充：图片下方菜单也是常见引流载体）
func checkInlineKeyboardSpam(rm *tgbotapi.InlineKeyboardMarkup) bool {
	if rm == nil || rm.InlineKeyboard == nil {
		return false
	}
	// 常见引流按钮词（加我/私聊/看主页/点简介/进群 等）
	spamBtnWords := []string{"加我", "私聊", "私我", "看主页", "点简介", "看简介", "点我", "进群", "点击", "领取", "查看", "加入", "关注", "解锁", "完整", "全部", "更多", "限时", "免费", "扫码", "直达", "直达链接", "立即", "马上", "专属", "专属链接", "专属二维码", "专属客服"}
	for _, row := range rm.InlineKeyboard {
		for _, btn := range row {
			for _, w := range spamBtnWords {
				if strings.Contains(btn.Text, w) {
					return true
				}
			}
			// t.me/@handle 链接
			if btn.URL != nil && strings.Contains(*btn.URL, "t.me/") {
				return true
			}
		}
	}
	return false
}

// stripEdgeRandomSalt 剥离脚本在中文广告首尾随机追加的单字节 ASCII 加盐字符
// （如「d走私水果机低至七折寻散户和实体店出货o」→「走私水果机低至七折寻散户和实体店出货」），
// 仅在主体包含 ≥6 个汉字时触发，不影响正常中英混排或短编号。
func stripEdgeRandomSalt(s string) string {
	runes := []rune(strings.TrimSpace(s))
	if len(runes) < 8 {
		return s
	}
	isASCIIAlnum := func(r rune) bool {
		return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
	}
	start, end := 0, len(runes)
	if isASCIIAlnum(runes[0]) && isCJK(runes[1]) {
		start = 1
	}
	if end-start >= 7 && isASCIIAlnum(runes[end-1]) && isCJK(runes[end-2]) {
		end--
	}
	if start == 0 && end == len(runes) {
		return s
	}
	cjkCount := 0
	for _, r := range runes[start:end] {
		if isCJK(r) {
			cjkCount++
		}
	}
	if cjkCount < 6 {
		return s
	}
	return string(runes[start:end])
}

// shouldShieldVeteranKeywordDirectBan 判断是否触发老群友免直封护盾（R159）。
// 条件：非新号、本群已有 ≥5 条历史发言、无违规前科、非转发、无规避字符、昵称与简介干净、
// 非重复刷屏、且消息不含外链或 @handle 引流。命中时不直接跨群封禁，而是降级交 AI 结合历史复核。
func shouldShieldVeteranKeywordDirectBan(histLen int, newcomer, adJudged, forwarded, hasEvasion bool, uScore, repeatCount int, text string, bioNeedsReview bool) bool {
	return !newcomer && histLen >= 5 && !adJudged && !forwarded && !hasEvasion &&
		uScore < 20 && repeatCount <= 1 && !bioNeedsReview &&
		countLinks(text) == 0 && !promoHandleMentionRe.MatchString(text)
}

func localClearlyNormal(msg *tgbotapi.Message, text string, kw *common.AnalysisResult, uScore, cScore int, persona bool, repeatCount int, rotation, crossGroup, campaignRisk, adJudged, newBotFirstMessage bool) bool {
	// R68 adJudged：曾被判 ad/porn 的账号（封禁状态记忆）不享受首条本地放行——
	// 30 分钟禁言到期后换文案再发的场景（09-23 菲菲实锤）必须重新过简介/AI 判定链。
	// newBotFirstMessage（平台侧）：新号+bot后缀+首条同样不享受本地放行。
	return kw == nil && uScore < 20 && cScore < 20 && !persona && repeatCount <= 1 && !rotation && !crossGroup && !campaignRisk && !adJudged && !newBotFirstMessage &&
		!isForwarded(msg) && !isExternalReplyFromChannel(msg) && !containsZeroWidth(text) && !isProbeCandidate(text) && countLinks(text) == 0
}

// moderationDisplayName 保留 Telegram 分拆的名和姓；二者都可能承载昵称或引流文本。
func moderationDisplayName(firstName, lastName string) string {
	return strings.TrimSpace(strings.TrimSpace(firstName) + " " + strings.TrimSpace(lastName))
}

func moderationUserName(firstName, lastName, handle string) string {
	displayName := moderationDisplayName(firstName, lastName)
	handle = strings.TrimSpace(handle)
	if handle == "" {
		return displayName
	}
	if displayName == "" {
		return "@" + handle
	}
	return displayName + " (@" + handle + ")"
}

// shouldVoteAfterGarbageProfileSignal 是一个刻意收窄的次条兜底：
// 只覆盖首条已判乱码、次条为新号非回复、简介已有联系入口且仅处于低档风险的组合。
// bScore >=20 仍沿用现有直接处置线；不能用“扩大 preHistLen”替代该联合条件。
func shouldVoteAfterGarbageProfileSignal(previous []string, bio string, bScore int) bool {
	return len(previous) == 1 && bScore >= 15 && bScore < 20 &&
		isGarbageText(previous[0]) && hasBioContactSignal(bio)
}

// promoHandleMentionRe 匹配文本中携带的 Telegram @用户名引流（≥4 位字母数字下划线）
var promoHandleMentionRe = regexp.MustCompile(`@[a-zA-Z][a-zA-Z0-9_]{3,31}\b`)

// disguisedRecruitmentText identifies evasive ad copy that should be reviewed
// while the message remains visible, unless another rule has keyword evidence.
func disguisedRecruitmentText(text string) bool {
	for _, prefix := range []string{"反诈提醒", "反诈提示", "反诈宣传"} {
		if strings.HasPrefix(text, prefix) {
			return false
		}
	}
	normalized := strings.ReplaceAll(text, "充点宝", "充电宝")
	if strings.Contains(normalized, "充电宝") && strings.Contains(normalized, "投放") &&
		(strings.Contains(normalized, "稳定项目") || strings.Contains(normalized, "一个赚")) {
		return true
	}
	switch strings.TrimRight(text, "。！？!?") {
	case "竹叶稳定项目", "稳定项目看竹叶", "极致叫声会叫爸爸", "自窷自接🚗", "一天一万就靠这个":
		return true
	}
	return strings.Contains(normalized, "还充电宝") &&
		(strings.Contains(normalized, "想赚钱就来") || strings.Contains(normalized, "每天都能做")) ||
		strings.Contains(normalized, "放充电宝") && strings.Contains(normalized, "就能开工作") ||
		strings.Contains(text, "小额洗代") && strings.Contains(text, "新人易懂")
}

// campaignRiskText 识别经济/招募/色情引流文案的结构风险。
// 该层不直接封禁，只阻止本地放行：交 AI 复核，避免本地快放行漏放新型变体广告。
// 重点是识别“广告代发…欢迎老板带量”“来做代收日赚8千”“找我有惊喜”“佺套”以及
// 现网漏放的 DMA 外挂、查档开户、代开发票、交易所拉人、招嫖谐音（苞叶/介夜/上斑）等
// 词汇会持续变化的组合结构，同时不把“怎么解封”“@alice 晚上吃什么”等正常对话误判。
func campaignRiskText(text string) bool {
	n := strings.ToLower(strings.TrimSpace(text))
	if n == "" {
		return false
	}
	if disguisedRecruitmentText(n) {
		return true
	}
	hasAny := func(terms ...string) bool {
		for _, term := range terms {
			if strings.Contains(n, term) {
				return true
			}
		}
		return false
	}
	hasHandle := promoHandleMentionRe.MatchString(n)
	hasContact := strings.Contains(n, "@") || strings.Contains(n, "t.me") ||
		hasAny("私聊", "联系我", "找我", "加我", "看主页", "看简介", "看竹页", "看竹叶", "看简借", "看简界", "朱夜", "竹页", "简借", "简界")
	hasMoney := strings.ContainsAny(n, "0123456789千仟万元亿💰") ||
		hasAny("日入", "日赚", "月入", "高薪", "收入", "佣金", "一单一结", "四位数", "五千", "一月工资", "个w", "16张", "388", "488")
	highRisk := hasAny("洗钱", "洗浅", "跑分", "刷单", "博彩", "返利", "灰产", "赌资", "白资", "偏门", "杀庄", "刷水")
	recruitment := hasAny("来做", "招人", "兼职", "项目", "接单", "代收", "收款", "收钱", "地推", "代发", "带量", "赚钱", "挣钱", "日入", "日赚", "月入", "高薪", "招代理", "搬砖", "挂机", "召散户")

	// 现网已出现的广告代发/地推模板：即使没有金额或固定联系方式，
	// “代发 + 带量/老板/什么都能发”和“地推 + 来几个/能吃苦”仍是明确的招募结构。
	if hasAny("广告代发") ||
		(strings.Contains(n, "代发") && hasAny("带量", "老板", "什么都能发", "欢迎", "正规稳定")) ||
		(strings.Contains(n, "地推") && hasAny("来几个", "能吃苦", "兄弟", "招人")) {
		return true
	}
	// R146 现网漏放 1：DMA / 游戏外挂 / 卡密 / 纯读解密推广
	if hasAny("纯读解密", "内部周卡", "单机全功能", "全功能公益", "软路由追踪", "vt嵌套") ||
		(hasAny("dma", "外挂", "三角洲", "刷水") && hasAny("公益", "全功能", "单机", "周卡", "补卡", "优惠", "交流", "上市", "稳定", "手把手", "软件", "解密", "@")) {
		return true
	}
	// R146 现网漏放 2：查档开户 / 代开增值税发票 / 社工灰产
	if (hasAny("查档", "查出轨", "开户定位", "户籍", "天眼查") && hasAny("接单", "代理", "司法", "立案", "定位", "查档", "开户")) ||
		(hasAny("增值税", "专用发票", "进项发票", "普通发票") && hasAny("代开", "开票", "先开后付", "验后付款", "实体", "全国")) {
		return true
	}
	// R146 现网漏放 3：币圈/交易所/上飞机/高回报拉人/跑分支付账号租用
	if hasAny("交易所", "上飞机", "搞钱", "支付宝正常使用") &&
		(hasMoney || hasContact || hasAny("挣", "赚", "搞", "迈巴赫", "奔驰", "不要本", "兄弟", "带你", "看不到")) {
		return true
	}
	if hasAny("一天", "每日", "每天", "一个月") && hasAny("挣", "赚", "搞", "迈巴赫", "奔驰") && (hasMoney || hasContact || hasAny("工资", "逼班", "无套路")) {
		return true
	}
	// R146 现网漏放 4：色情/招嫖暗语及谐音规避（足交/氺多/苞叶/t.e介夜/上斑啦/不催时/女大+价格/无限火力+价格）
	if hasAny("足交", "氺多", "水多活好", "舌尖不要停", "解锁各种高难度", "受教调情", "不催时", "不催钟", "介夜", "苞叶") {
		return true
	}
	if hasAny("无限火力", "女大") && (hasMoney || hasAny("张", "夜", "耶", "包")) {
		return true
	}
	if hasAny("朱夜", "竹页", "简借", "简界", "看我名字") {
		return true
	}
	// R162 现网漏放：电商/闲鱼刷单捡钱引流（如「有淘宝就可以发财」「有闲鱼就来捡钱」「想发财的抓紧上车」「一天一万太轻松了」）
	if hasAny("淘宝", "闲鱼", "拼多多", "抖音", "小红书") && hasAny("发财", "捡钱", "赚钱", "日入", "日赚", "暴富") {
		return true
	}
	if hasAny("想发财", "来捡钱", "发财就来", "想捡钱") && hasAny("上车", "别错过", "这里", "抓紧", "买东西", "闲鱼", "淘宝") {
		return true
	}
	if hasAny("一天一万", "日入一万", "日入过万", "一天过万") && hasAny("轻松", "上车", "别错过", "发财", "捡钱") {
		return true
	}
	// R158 现网漏放：emoji 谐音隐写加微信（如「特➕✌🏻」「➕✌」「➕v」「➕微」）
	if hasAny("➕✌", "+✌", "加✌", "➕v", "➕微", "➕威", "➕薇") {
		return true
	}
	// R146 现网漏放 5：携带 @handle 且叠加明确推广/利益词（避免误拦「请联系管理员 @admin」「@alice 晚上吃什么」）
	if hasHandle && (hasMoney || hasAny("挣", "赚", "搞", "软件交流", "dma交流", "私聊", "看它", "资源", "频道", "项目", "搬砖", "优惠", "带你", "接单", "代理")) {
		return true
	}
	// 高风险灰产词需要经济、招募或联系方式上下文，避免把正常的风险教育讨论拦掉。
	if highRisk && (hasMoney || hasContact || recruitment) {
		return true
	}
	// “来做代收日赚8千”这类无 @ 文案同样拦截；纯粹的“兼职/项目”讨论仍交本地
	// 其他层判断，不在这里扩大范围。
	if recruitment && (hasMoney || hasContact || hasAny("来做", "招人", "代收", "地推", "高薪", "招代理")) {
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
	// R95（10-07 实锤）：资源/能量买卖中介家族——「渠道已开，能量资源快速对接！」
	// 「有能量资源别浪费直接变现！」「这个能量收购挺方便啊大家可以关注下」。
	// 词面会轮换（能量/资源/货源 × 收购/批发/对接/变现/供应/采购/收货），结构稳定：
	// 中介式资源买卖广播 = 资源名词 × 交易动词。命中只阻止本地放行（交 AI 且先删），
	// 不直接封禁；「渠道」不入通用组合（避免正常「渠道对接」误伤），只认显式「渠道已开」。
	if hasAny("渠道已开", "渠道开通", "资源经理") {
		return true
	}
	if hasAny("能量", "资源", "货源") &&
		hasAny("收购", "批发", "对接", "变现", "供应", "采购", "收货", "出货", "走量", "回收") {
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
	return common.IsNoBanGroup(chatID)
}

// handleSpam 处理垃圾消息。旧调用方保留原签名，证据缺省时走兼容推断；
// AI/关键词等能确定来源的路径使用 handleSpamWithEvidence，避免误标为 AI。
func handleSpam(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID int64, userID int64, userName string, text string, category string, repeatCount int) {
	handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, category, repeatCount,
		deriveSpamEvidence(text, category, repeatCount))
}

// handleSpamWithEvidence is the compatibility entry for historical
// high-confidence detectors.  The detector now emits one restrict-band signal
// and the unified score executor owns the actual disposition, policy gates,
// cache, notification, and punishment hand-off.
func handleSpamWithEvidence(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID int64, userID int64, userName string, text string, category string, repeatCount int, evidence moderationEvidence) {
	if evidence.Source == "" {
		evidence = deriveSpamEvidence(text, category, repeatCount)
	}
	submitScoredDecision(scoredDecisionRequest{
		bot: bot, msg: msg, chatID: chatID, userID: userID, userName: userName,
		text: text, category: category, repeatCount: repeatCount, evidence: evidence,
		signal: restrictSignal(evidence, category), noBan: noBanDeleteNotice,
	})
}
