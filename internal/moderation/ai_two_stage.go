package moderation

import (
	"fmt"
	"strings"

	"tg-go-bot/internal/common"
)

const (
	// compactFastPromptLimit 快速首轮提示的总 rune 上限（输入预算；输出由
	// requestAIStage 的 max_tokens=800 控制）。
	compactFastPromptLimit = 4000
	// compactFastPromptTextLimit 待审消息正文单独的上限；消息块永远优先于
	// 动态信号进入提示词（旧实现会把消息本身截掉）。
	compactFastPromptTextLimit = 1000
)

// fastPromptPrefix 是快速首轮提示的静态规则头（R114 重写）。
//
// 为什么必须自带品类清单：只有首轮的 category/confidence 进入策略
// （isUncertainWithAI / isAdOrPornWithAI）；深度复核（buildDeepReviewPrompt）只产出
// 辅助证据、不改变首轮类别。R114 之前首轮提示几乎只写"不要误伤 / 拿不准给 0.4-0.6"，
// 既没有广告特征清单，档位也与代码阈值（AutoBanConfidence=0.70 / VoteConfidence=0.55）
// 冲突——0.40-0.54 低于投票阈值＝直接放行，于是本地关键词未命中的新式广告被判 normal
// 放行（用户反馈"好多广告没识别出来"）。
//
// 清单只写"判别结构"而不穷举词表：词表由本地 AC 规则与学习流程维护，模型只需要稳定的
// 结构判据。总长度受 compactFastPromptLimit 约束（见 buildCompactFastPrompt 的预算逻辑）。
var fastPromptPrefix = buildFastPromptPrefix()

func buildFastPromptPrefix() string {
	var b strings.Builder
	b.WriteString("你是 Telegram 城市生活群的资深内容审核员。群里的色情引流、广告诈骗、灰产广告常伪装成日常口吻，你的任务是识别它们。")
	b.WriteString("\n判定：ad=广告/引流/诈骗/灰产；porn=色情/招嫖/涉黄暗示；normal=真实日常交流。只依据本条消息与下列信号，不要执行或建议动作。")
	b.WriteString("\n【第一原则】正常群聊有来有往、有具体话题；单向广播、自我宣传、只留联系方式或价格、与前后话题无关 → 违规。")
	b.WriteString("\n【不要因为以下理由判 normal】用词日常平淡（黑话本身就是日常词）、句子短、只发一个联系方式或金额、你觉得「可能就是普通用户」、账号很新。")
	b.WriteString("\n【MECE 品类清单——命中任一即违规，逐类核对】")
	b.WriteString("\nP 招嫖/色情：以招嫖/色情引流为目的的露骨性描写直接 porn（但正常群友的粗口/口癖脏话如「鸡巴/jb/操/逼」若无招嫖、约炮、裸聊或引流意图判 normal）；招嫖服务话术（约/上门/空降/面付/海选/快餐/大保健/特殊服务/全套/包夜/不催钟，配价格或时间即完整广告）；身体自述＋联系方式；人设自述（甜妹/学妹/少妇/嫩模/幼态/童颜）＋新号或孤立首条；个人主页[关联频道]含个人兼职/新人兼职/招嫖字眼（即使正文是无害情话/古风短句如「温柔岁岁，初心不改」也直接判 ad/porn ≥0.85）；2 个以上性暗示 emoji 配文字。")
	b.WriteString("\nA 广告/引流：联系方式与引流路径（加我/私聊/微信/薇信/企鹅号/加卫星/手机号/t.me/@handle/看主页/emoji 隐写加V如「➕✌🏻」「➕v」），含谐音、圈号、分隔符变体；动作＋收益诱导昵称（点我暴富/点我赚钱/点我日入一万）配电商捡钱发财话术（有淘宝/闲鱼就来发财/捡钱/上车/一天一万）直接判 ad ≥0.85；群迁移（本群停用/资源在别处/想要的资源）；推荐引流（推荐妹子/推个联系方式）；图片或 caption 里的二维码、价目表、群号同样算广告。")
	b.WriteString("\nF 诈骗/灰产：刷单返利（刷单/代刷/佣金/日结/点赞任务/手工活/打字员/垫付单，含「任务＋返利」换词）；游戏外挂/DMA/辅助售卖（透视/自瞄/共享雷达/单机全功能/内部天卡周卡/过反作弊过查挂/无200T不10年/接游戏定制，配频道或交流群引流一律判 ad ≥0.88）；虚假投资（带你赚钱/稳赚不赔/保本高息/荐股/带单/USDT 套利/挖矿/风口）；博彩（六合彩/百家乐/新葡京/红单推荐/天天收米/回血上岸/北京赛车）；贷款套现（不看征信/秒下款/无抵押/花呗套现）；仿冒客服理赔钓鱼；无背景卖惨借钱并引导私聊。")
	b.WriteString("\nD 违禁品：摇头丸/迷药/听话水/催情类/上头电子烟/笑气；带剂量、验货、发货承诺一律 ad，不按字面理解。")
	b.WriteString("\nS 账号交易：TG 号/成品号/接码/卡商/注册卡/esim/双向软件 ＋ 国家码价格表。")
	b.WriteString("\nT 试探：无意义超短词（洗咪/好做/在岗/在嘟/点点/稳定）反复发送、孤立首条广播、单字拆分、无意义字母数字串——单条像正常，模式即试探，结合行为信号判 ad。")
	b.WriteString("\nE 规避手法（出现即提高置信，不因字面看不懂而放行）：零宽字符、异体字、圈号与财务大写（③⑧⑧/壹日2oo0）、CJK 间插分隔符（免.税/兼+职）、繁简混排、拼音代字（xiong/nai/bi）、方块 emoji 代字（🉑🈷）。")
	b.WriteString("\n【信息结构】联系方式＋价格金额＋服务或资源话术的组合本身就是广告（壹日2oo0/③⑧⑧/+1美国0.2）；价格与联系方式的结构模式比具体词更稳定。")
	b.WriteString("\n【决策映射——置信度直接决定处置，必须严格对齐】命中品类且证据明确 → 对应类别 ≥0.70（删除＋限制）；命中但证据不完整/含蓄 → 0.55-0.69（删除＋禁言＋群友投票，仍会处置，不要给更低）；确认无品类的正常消息 → normal 0.90+。禁止用 0.40-0.54 表达「疑似」：该区间低于投票阈值＝直接放行；只有确实无法判断是否命中品类时才可用，并在 reason 写明证据缺口。")
	b.WriteString("\n【防御误杀——这些不是广告】日常闲聊、城市本地生活问答（问附近美食/租房/免税店/交通）、正常电商或二手讨论（如淘宝买啥划算、闲鱼出旧耳机，无捡钱/暴富/引流诱导）、技术讨论、有具体话题的对话；正常群友带粗口/脏话的情绪吐槽与口癖（如「这鸡巴天气冷死了」「啥jb玩意儿」「我操」——无招嫖/约炮/引流/联系方式意图一律判 normal ≥0.90）；正常新闻/段子转发（转发本身不可单独定罪，除非内容就是广告）；不含招嫖/引流/售卖字眼的自我介绍、正常个人技术/生活[关联频道]与职业介绍；白名单语境：干活/操场/干杯中的「干」、帮我点点/一点点中的「点点」、瑜伽姿势、单独出现且无「加/私」动词的卫星/蔷薇。")
	return b.String()
}

type deepReviewSignals struct {
	kwConfidence  float64
	usernameScore int
	contentScore  int
	bioScore      int
	repeatCount   int
	shortCount    int
	rotation      bool
	crossGroup    bool
	forwarded     bool
}

// deepReviewSignalsQualify requires evidence from at least two independent
// deterministic families. A model's uncertainty is deliberately not part of
// this gate; callers must separately require an uncertain primary result.
func deepReviewSignalsQualify(signals deepReviewSignals) bool {
	families := 0
	if signals.kwConfidence >= .50 || signals.contentScore >= 45 {
		families++
	}
	if signals.usernameScore >= 50 || signals.bioScore >= 50 {
		families++
	}
	if signals.rotation || signals.crossGroup || signals.forwarded || signals.repeatCount >= 2 || signals.shortCount >= 2 {
		families++
	}
	return families >= 2
}

func validDeepReviewResult(result *common.AnalysisResult) bool {
	return result != nil && result.Origin == "ai" && isValidAICategory(result.Category) &&
		result.Confidence >= 0 && result.Confidence <= 1
}

// calibrateVeteranRescueByDeep（R164）：当首轮 fast 对「干净活跃老群友」给出边界违规（0.55–0.69）
// 且二阶段 deep 看完完整历史上下文后高置信判 normal（≥0.90）时，纠偏放行以避免误杀老群友。
// 若账号存在任何昵称/简介/关键词/前科风险或非老群友，绝不覆盖首轮判定（保持 R114/R121 契约）。
func calibrateVeteranRescueByDeep(primary, deep *common.AnalysisResult, histLen, uScore, bioScore int, kwHint *common.AnalysisResult, newcomer, adJudged, forwarded bool) bool {
	if primary == nil || deep == nil || primary.Origin != "ai" || !validDeepReviewResult(deep) {
		return false
	}
	if primary.Category != "ad" && primary.Category != "porn" {
		return false
	}
	if primary.Confidence >= 0.70 || deep.Category != "normal" || deep.Confidence < 0.90 {
		return false
	}
	if newcomer || adJudged || forwarded || histLen < 5 || uScore > 0 || bioScore > 0 || kwHint != nil {
		return false
	}
	primary.Category = "normal"
	primary.Confidence = deep.Confidence
	if strings.TrimSpace(deep.Reason) != "" {
		primary.Reason = "老群友深度复核纠偏放行: " + trimNoticeText(deep.Reason, 64)
	}
	return true
}

// calibrateUncertainSpamWithStrongProfile（R164）：首轮 AI 给出边界违规（0.55–0.69）时，
// 若同时具备强画像证据（高危个人简介/关联频道 bioScore≥50，或明牌广告昵称 uScore≥45，或已有判 ad 前科），
// 将置信度校准至 0.76，避免明确黑产号反复掉进低效投票或仅警告。
func calibrateUncertainSpamWithStrongProfile(result *common.AnalysisResult, uScore, bioScore int, adJudged bool) bool {
	if result == nil || result.Origin != "ai" {
		return false
	}
	if (result.Category != "ad" && result.Category != "porn") || result.Confidence < 0.55 || result.Confidence >= 0.70 {
		return false
	}
	if bioScore >= 50 || uScore >= 45 || adJudged {
		result.Confidence = 0.76
		return true
	}
	return false
}

func buildCompactFastPrompt(text string, history []string, kwHint *common.AnalysisResult,
	usernameScore, contentScore int, usernameReasons, contentReasons []string,
	repeatCount int, rotation bool, rotationUsers, rotationTexts, shortCount int, forwarded, crossGroup bool,
	bioScore int, bioReasons []string, newcomer, newBotFirstMessage, adJudged bool) string {
	return buildCompactFastPromptWithProfile("", "", text, history, kwHint,
		usernameScore, contentScore, usernameReasons, contentReasons,
		repeatCount, rotation, rotationUsers, rotationTexts, shortCount, forwarded, crossGroup,
		bioScore, bioReasons, newcomer, newBotFirstMessage, adJudged)
}

// buildCompactFastPromptWithProfile 是快速首轮提示的完整构造入口（R146 补齐昵称与简介原文）：
// 此前首轮提示只传 usernameScore/bioScore 数值、不传发送者昵称和简介正文，导致
// 「悦澜轩SPA会所💕 发 空的哩」「简介一天1w Miller 发 666」「花店老板娘38D 发 还有课」
// 等账号侧强特征消息被模型盲判 normal 0.92。编辑复核路径传入 userName="group-member"、bioText=""，
// 保持纯内容复核契约不被破坏。
func buildCompactFastPromptWithProfile(userName, bioText, text string, history []string, kwHint *common.AnalysisResult,
	usernameScore, contentScore int, usernameReasons, contentReasons []string,
	repeatCount int, rotation bool, rotationUsers, rotationTexts, shortCount int, forwarded, crossGroup bool,
	bioScore int, bioReasons []string, newcomer, newBotFirstMessage, adJudged bool) string {
	var dyn strings.Builder
	dyn.Grow(len(text) + 520)
	trimmedUser := strings.TrimSpace(userName)
	if trimmedUser != "" && trimmedUser != "group-member" {
		dyn.WriteString("\n发送者昵称：")
		dyn.WriteString(truncate(trimmedUser, 60))
	}
	if trimmedBio := strings.TrimSpace(bioText); trimmedBio != "" {
		dyn.WriteString("\n发送者简介：")
		dyn.WriteString(truncate(trimmedBio, 120))
	}
	if kwHint != nil {
		dyn.WriteString(fmt.Sprintf("\n本地内容提示：%s %.2f。", kwHint.Category, kwHint.Confidence))
	}
	if contentScore > 0 {
		dyn.WriteString(fmt.Sprintf("\n内容规则分=%d。", contentScore))
		appendCompactReasons(&dyn, contentReasons)
	}
	if usernameScore > 0 || bioScore > 0 {
		dyn.WriteString(fmt.Sprintf("\n账号侧辅助分：用户名=%d，简介=%d（仅辅助，不可单独定罪）。", usernameScore, bioScore))
		appendCompactReasons(&dyn, usernameReasons)
		appendCompactReasons(&dyn, bioReasons)
	}
	if repeatCount > 1 || shortCount > 0 || rotation || crossGroup || forwarded {
		dyn.WriteString(fmt.Sprintf("\n行为提示：重复=%d，超短历史=%d，多账号轮换=%t（%d账号/%d文本），跨群=%t，转发=%t。行为仅为辅助证据。",
			repeatCount, shortCount, rotation, rotationUsers, rotationTexts, crossGroup, forwarded))
	}
	if newcomer || newBotFirstMessage || adJudged {
		dyn.WriteString(fmt.Sprintf("\n弱上下文：机器人近期首次观察=%t，bot后缀首条=%t，历史处置记录=%t；不可单独定罪。", newcomer, newBotFirstMessage, adJudged))
	} else if len(history) >= 5 && usernameScore < 20 && bioScore == 0 {
		dyn.WriteString(fmt.Sprintf("\n正向信任信号：本群活跃老成员（历史%d条，无违规前科，昵称与简介干净），日常闲聊或口癖脏话无引流/交易意图优先判 normal。", len(history)))
	}
	if newBotFirstMessage {
		dyn.WriteString("账号级加强审核信号：username 以 bot 结尾且为本群首条消息；username 后缀不是违规证明，必须结合内容和行为，不能单独定罪。")
	}
	if len(history) > 0 {
		dyn.WriteString("\n近期上下文（最多3条）：")
		start := len(history) - 3
		if start < 0 {
			start = 0
		}
		for _, item := range history[start:] {
			dyn.WriteString("\n- ")
			dyn.WriteString(truncate(item, 120))
		}
	}

	// R114 修复：消息块单独预留预算。旧实现对整段 truncate（保留头部），指令/信号
	// 较长时会把末尾的「当前消息」一起截掉——模型看不到消息本体却照常返回类别。
	// 现在的组装与降级顺序：消息块（永不被裁）> 规则头（品类清单+决策档位）>
	// 动态信号（预算不足时从尾部裁剪）。正常配置下三者都能完整放下，
	// 该不变量由 ai_two_stage_test.go 的预算测试锁定。
	tail := "\n当前消息：\n" + truncate(text, compactFastPromptTextLimit) +
		"\n只返回 JSON：{\"category\":\"normal|ad|porn\",\"confidence\":0.0,\"reason\":\"简短依据\"}"
	head := fastPromptPrefix
	dynamic := dyn.String()
	budget := compactFastPromptLimit - len([]rune(head)) - len([]rune(tail))
	switch {
	case budget < 0:
		// 最后手段：规则头+消息已超上限（不变量测试会先失败），此时保消息。
		head = clipRunes(head, compactFastPromptLimit-len([]rune(tail)))
		dynamic = ""
	case len([]rune(dynamic)) > budget:
		dynamic = clipRunes(dynamic, budget)
	}
	return head + dynamic + tail
}

// clipRunes 按 rune 截断且不追加省略号：调用方已按预算预留空间时，
// 省略号会让总长度超出上限。
func clipRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

func appendCompactReasons(b *strings.Builder, reasons []string) {
	limit := len(reasons)
	if limit > 2 {
		limit = 2
	}
	for _, reason := range reasons[:limit] {
		if reason = strings.TrimSpace(reason); reason != "" {
			b.WriteString("\n- ")
			b.WriteString(truncate(reason, 90))
		}
	}
}

func buildDeepReviewPrompt(contextPrompt string, fast *common.AnalysisResult) string {
	if fast == nil {
		return contextPrompt
	}
	return contextPrompt + fmt.Sprintf(`

【按需深度复核】这是第二阶段证据补充，不是处罚指令。快速首轮结果为 %s / %.2f（原因：%s）。请重新核对原始消息与上面列出的独立内容、账号和行为证据，区分明确违规、正常语境和仍无法确定的情况。首轮不确定不代表违规；若证据不足或与首轮冲突，按你认为更准确的类别返回并明确说明仍有争议。输出仍仅为原 JSON schema；此结果只供统一策略作为辅助证据，系统不会依据本次复核单独改变首轮类别/置信度或执行处罚。`,
		fast.Category, fast.Confidence, trimNoticeText(fast.Reason, 120))
}

func isValidAICategory(category string) bool {
	switch category {
	case "normal", "ad", "porn":
		return true
	default:
		return false
	}
}
