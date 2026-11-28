package moderation

import (
	"unicode"

	moderationmessage "tg-go-bot/internal/moderation/message"
)

// ── 混淆归一化（R1）──────────────────────────────────────
//
// 垃圾号在字间穿插分隔符规避关键词/重复/跨用户匹配：
//   「免.税集.团7.折出水.果..机」「当.日.下.单」「17·p·m.ax」
//   「苏·宝·个·人」（昵称）、零宽字符、emoji（免🔥税）
//
// 规则：剥离两个 CJK 字符之间的分隔符（标点/空格/·/emoji/零宽），
// 归一化后的文本再走关键词/贝叶斯/重复检测/跨用户重复/联合评分。
// SimHash 按 token 化（只取 CJK/字母/数字）已天然免疫，无需处理。
//
// 注意：不做字符级谐音映射（如 洛→裸 会破坏「洛丽塔」等合法关键词），
// 已知变体词直接枚举进关键词库（见 types.go obfuscated/谐音 分组）。

// knownVariantChars 已知规避用罕见字 → 标准字（R2），单一数据源。
// 映射值 = 0 表示含义暂未确认，仅用于拦截（不映射）。
// 只收罕见字/明确繁体字（个→個、门→門 等语义 1:1，无歧义）；
// 常见字（姆/倒/催/歪…）不收，避免误伤正常用字。
// 08-10 R51：财务大写数字 壹贰叁柒捌玖（招嫖/刷单/博彩引流金额规避）+ 兲（天 异体）+
// 萬/電（繁体）——日入金额话术「壹日2oo0/充电宝投放每日壹万看竹叶」的核心混淆字。
// 规则卫生：肆（放肆/肆虐）、伍（队伍/入伍）、拾（拾起/拾金不昧）、陆（姓氏）在正常
// 中文常见，不映射防误伤；萬/電 是台湾正常繁体，只映射归一化（检测用）不参与变体删除信号。
var knownVariantChars = map[rune]rune{
	// 高频目标字变体族：上/门/约/人/个/空（垃圾号核心暗语用字）
	'丄': '上', '仩': '上',
	'門': '门', '閅': '门', '菛': '门',
	'約': '约', '箹': '约',
	'朲': '人',
	'個': '个',
	'箜': '空',
	// 繁体 → 简体（繁体规避简体关键词）
	'開': '开', '課': '课', '愛': '爱', '學': '学', '會': '会', '復': '复', '頭': '头', '穩': '稳',
	// 08-10 R51：财务大写数字 → 小写（金额规避；兲→天 异体；萬/電/寶 繁体归一化）
	'壹': '一', '贰': '二', '叁': '三', '柒': '七', '捌': '八', '玖': '九',
	'兲': '天', '萬': '万', '電': '电', '寶': '宝',
	// 08-11 R56：涞→来（有号做演员涞 实锤——垃圾号用罕见字 涞 代 来 规避关键词/跨群匹配；
	// 涞水/涞源 地名归一化为 来水/来源 无关键词冲突，安全）、叚→假（叚币玩m 实锤——
	// 叚 是 假 的罕见异体，归一化后 叚币→假币 命中既有 假币 0.9 关键词）。
	'涞': '来', '叚': '假',
	// 含义未定，仅拦截不映射
	'偭': 0, '炪': 0, '凎': 0, '苻': 0, '锞': 0, '宥': 0, '轲': 0, '抈': 0,
}

// tradToSimpMap 常用繁体 → 简体映射（仅用于检测归一化，**绝不**作为变体删除/生僻试探信号）。
// 正常台湾群日常聊天转为简体后不命中任何垃圾词，零误伤；而利用繁体规避简体关键词的广告
// （如「司法立案戶籍查出軌在線接單招代理」「買馬必贏技術」「代開增值稅發票」）会立刻命中
// 既有简体关键词、campaignRiskText 与简介/昵称规则。
var tradToSimpMap = map[rune]rune{
	'個': '个', '門': '门', '約': '约', '開': '开', '課': '课', '愛': '爱',
	'學': '学', '會': '会', '復': '复', '頭': '头', '穩': '稳', '萬': '万',
	'電': '电', '寶': '宝', '戶': '户', '檔': '档', '軌': '轨', '線': '线',
	'單': '单', '買': '买', '馬': '马', '贏': '赢', '術': '术', '簡': '简',
	'頁': '页', '網': '网', '訊': '讯', '價': '价', '辦': '办', '證': '证',
	'發': '发', '機': '机', '賣': '卖', '錢': '钱', '聯': '联', '繫': '系',
	'報': '报', '銷': '销', '賺': '赚', '億': '亿', '幣': '币', '賭': '赌',
	'莊': '庄', '內': '内', '專': '专', '業': '业', '務': '务', '實': '实',
	'體': '体', '號': '号', '賬': '账', '帳': '帐', '轉': '转', '進': '进',
	'還': '还', '給': '给', '讓': '让', '廣': '广', '優': '优', '無': '无',
	'產': '产', '經': '经', '絡': '络', '條': '条', '掃': '扫', '碼': '码',
	'薦': '荐', '導': '导', '權': '权', '組': '组', '場': '场', '館': '馆',
	'設': '设', '裝': '装', '師': '师', '樓': '楼', '車': '车', '遊': '游',
	'戲': '戏', '軟': '软', '認': '认', '銀': '银', '這': '这', '裡': '里',
	'關': '关', '兒': '儿', '動': '动', '麵': '面', '見': '见', '長': '长',
	'為': '为', '爲': '为', '東': '东', '風': '风', '來': '来', '對': '对',
	'說': '说', '時': '时', '間': '间', '國': '国', '員': '员', '與': '与',
	'觀': '观', '點': '点', '擊': '击', '載': '载', '們': '们', '資': '资',
	'郵': '邮', '話': '话', '擁': '拥', '從': '从', '現': '现', '麼': '么',
	'沒': '没', '稅': '税', '項': '项', '備': '备', '視': '视', '頻': '频',
	'處': '处', '騷': '骚', '雙': '双', '飛': '飞', '純': '纯', '讀': '读',
	'帶': '带', '領': '领', '獲': '获', '總': '总', '結': '结', '換': '换',
	'匯': '汇', '險': '险', '綠': '绿', '陰': '阴', '莖': '茎', '雞': '鸡',
	'鮑': '鲍', '絲': '丝', '襪': '袜', '蘿': '萝', '禦': '御', '氣': '气',
	'質': '质', '嬌': '娇', '極': '极', '豐': '丰', '滿': '满', '潤': '润',
	'潔': '洁', '隱': '隐', '違': '违', '藥': '药', '歡': '欢', '詢': '询',
	'談': '谈', '詳': '详', '請': '请', '註': '注', '冊': '册', '儲': '储',
	'傭': '佣', '獎': '奖', '勵': '励', '掛': '挂', '試': '试', '驗': '验',
	'貨': '货', '齊': '齐', '獨': '独', '補': '补', '尋': '寻',
}

// containsVariantChar 文本是否含已知规避用罕见字（不含正常繁体，防台湾群误伤）
func containsVariantChar(s string) bool {
	for _, r := range s {
		if rareEvasionChars[r] || numeralEvasionChars[r] {
			return true
		}
	}
	return false
}

// ── 变体先删信号（08-09 R49 用户规则：变体消息先删除再判断封禁）──
//
// rareEvasionChars 仅用于规避的罕见异体/谐音字（R49 变体先删信号）。
// 注意：不含正常繁体（門/開/課/愛/個 等）——台湾群繁体是正常用法，删除会误伤；
// 只收 knownVariantChars 中的异体形（丄仩閅菛箹朲箜）与罕见字（偭炪凎苻锞宥轲抈）。
var rareEvasionChars = map[rune]bool{
	'丄': true, '仩': true, '閅': true, '菛': true, '箹': true, '朲': true, '箜': true,
	'偭': true, '炪': true, '凎': true, '苻': true, '锞': true, '宥': true, '轲': true, '抈': true,
	// 08-11 R56：涞/叚 是垃圾号规避用罕见字（涞代来、叚代假），纳入变体先删信号——
	// 含这些字的消息先删除再判定，即使 AI 判 normal 也不残留群内。
	'涞': true, '叚': true,
}

// isVariantEvasion 消息是否使用规避变体：零宽字符 / 圈号数字 / 罕见异体谐音字。
// 变体 = 规避检测的意图信号 → 消息先删后判（R49 用户规则：删除是默认动作，
// 封禁与否由后续判定链决定，AI 判 normal 也不残留群内）。
func isVariantEvasion(raw string) bool {
	if containsZeroWidth(raw) {
		return true
	}
	for _, r := range raw {
		if rareEvasionChars[r] {
			return true
		}
	}
	return false
}

// ── 数字混淆变体信号（08-10 R51 实锤：壹日2oo0 北京 Basir×3/Kalvn AI normal 1.00 放行）──
//
// 招嫖/刷单/博彩引流的「日入金额」话术用财务大写数字与字母 O/o 替代数字规避检测：
//
//	​壹日2oo0 = 一日2000、1天壹OoO = 一天1000、壹OoO = 1000（壹 充当首位 1）
//
// 财务大写数字（壹贰叁柒捌玖）在正常聊天几乎不出现（只在正式票据/汇款单），
// 数字中夹字母 o/O（2oo0）是字母替代数字的典型规避——出现即规避意图（与零宽/圈号同族）。
// 注意：不含 萬/電 等正常繁体（台湾群正常用法，防误伤——与 R49 rareEvasionChars 同原则）；
// 肆/伍/拾/陆 因正常用字常见（放肆/队伍/拾起/姓氏）不进信号，只做保守归一化不映射。
var numeralEvasionChars = map[rune]bool{
	'壹': true, '贰': true, '叁': true, '柒': true, '捌': true, '玖': true, '兲': true,
}

// hasNumeralEvasion 文本是否使用数字混淆规避（财务大写数字 / 数字中夹字母 o/O）。
// 供 R49 变体先删（消息不留群）与 R51 数字混淆日入金额直封（handler）使用。
func hasNumeralEvasion(s string) bool {
	for _, r := range s {
		if numeralEvasionChars[r] {
			return true
		}
	}
	// 字母 o/O 邻接数字（2oo0/1OoO/O2）或前邻 一（壹OoO 中 壹 充当首位 1）
	runes := []rune(s)
	for i, r := range runes {
		if r != 'o' && r != 'O' {
			continue
		}
		prev := rune(0)
		if i > 0 {
			prev = runes[i-1]
		}
		next := rune(0)
		if i+1 < len(runes) {
			next = runes[i+1]
		}
		if (prev >= '0' && prev <= '9') || (next >= '0' && next <= '9') || prev == '壹' || prev == '一' {
			return true
		}
	}
	return false
}

// normalizeNumeralObfuscation 数字混淆归一化（08-10 R51）：
// 财务大写/字母 o 代 0 的金额变体折叠为标准形态，关键词/贝叶斯/AI 全链路可见真实金额：
//
//	壹日2oo0 → 一日2000（壹→一 由 knownVariantChars；o→0 邻接数字）
//	1天壹OoO → 1天1000（壹OoO：壹→一 → 一OoO → o→0 → 一000 → 一→1 → 1000）
//	充电宝投放每日壹万看竹叶 → 充电宝投放每日一万看竹叶（電→电/萬→万）
//
// 误伤防护（仅数字语境）：字母 o/O 只有在「邻接数字或前邻 一」时才转 0——纯英文词
// （good/look/OOO 公司名）不受影响；一→1 仅在「后直接跟 ASCII 数字」时发生——
// 正常文本「一+ASCII数字」几乎不存在（一三五 等中文数字不转换）。
func normalizeNumeralObfuscation(s string) string {
	runes := []rune(s)
	n := len(runes)
	if n == 0 {
		return s
	}
	// 第一遍：o/O→0（邻接数字/前邻 一）——用已输出的末字符判断链式转换（2oo0→2000、壹OoO→一000）
	out := make([]rune, 0, n)
	last := rune(0) // 已输出末尾字符（可能已被转成 0）
	for i, r := range runes {
		if r == 'o' || r == 'O' {
			next := rune(0)
			if i+1 < n {
				next = runes[i+1]
			}
			lastDigit := last >= '0' && last <= '9'
			nextDigit := next >= '0' && next <= '9'
			if lastDigit || nextDigit || last == '一' {
				out = append(out, '0')
				last = '0'
				continue
			}
		}
		out = append(out, r)
		last = r
	}
	// 第二遍：一→1（后直接跟 ASCII 数字；一000→1000）
	runes = out
	n = len(runes)
	out = make([]rune, 0, n)
	for i, r := range runes {
		if r == '一' && i+1 < n {
			next := runes[i+1]
			if next >= '0' && next <= '9' {
				out = append(out, '1')
				continue
			}
		}
		out = append(out, r)
	}
	return string(out)
}

// isCJK 判断是否为 CJK 统一表意文字（含扩展A/兼容区）
func isCJK(r rune) bool {
	return (r >= 0x3400 && r <= 0x4DBF) || // Ext A
		(r >= 0x4E00 && r <= 0x9FFF) || // 基本区
		(r >= 0xF900 && r <= 0xFAFF) // 兼容表意
}

// isInvisibleEvasionRune 检测不可见规避字符（零宽、方向控制、Unicode Tags、变体选择符补充、
// 音乐格式控制符、韩文不可见填充符等）。正常 emoji 呈现控制符 U+FE0E/U+FE0F 不在此列，
// U+200D (ZWJ) 由 containsZeroWidth 单独结合相邻 emoji 语境判断，避免误伤复合 emoji（如 👨‍💻）。
func isInvisibleEvasionRune(r rune) bool {
	switch {
	case r == 0x200B || r == 0x200C || r == 0x200E || r == 0x200F ||
		r == 0xFEFF || r == 0x00AD || r == 0x034F || r == 0x061C || r == 0x180E:
		return true
	case r >= 0x202A && r <= 0x202E: // Bidi overrides
		return true
	case r >= 0x2060 && r <= 0x206F: // Word joiner, invisible operators, bidi isolates
		return true
	case r >= 0xFE00 && r <= 0xFE0D: // Variation Selectors VS1-VS14 (exclude FE0E/FE0F)
		return true
	case r >= 0x1D173 && r <= 0x1D17A: // Musical Symbol format controls (prod observed: U+1D174/1D176/1D177)
		return true
	case r >= 0xE0000 && r <= 0xE007F: // Unicode Tags (prod observed: 支󠆛-󠄆付󠁆-󠀫宝)
		return true
	case r >= 0xE0100 && r <= 0xE01EF: // Variation Selectors Supplement (prod observed)
		return true
	case r == 0x115F || r == 0x1160 || r == 0x3164 || r == 0xFFA0: // Invisible Hangul fillers
		return true
	default:
		return false
	}
}

// isEmojiJoinerPart 判断字符是否为合法 emoji ZWJ 序列的组成部分。
func isEmojiJoinerPart(r rune) bool {
	return isEmojiRune(r) ||
		(r >= 0x1F3FB && r <= 0x1F3FF) || // 肤色修饰符
		(r >= 0x1F1E6 && r <= 0x1F1FF) || // 区域指示符
		r == 0x20E3 || r == 0x2640 || r == 0x2642 || r == 0x2764
}

// isSeparatorRune 分隔符：标点/空白/·/零宽/不可见规避符
func isSeparatorRune(r rune) bool {
	if isInvisibleEvasionRune(r) || r == 0x200D {
		return true
	}
	if unicode.IsPunct(r) || unicode.IsSpace(r) {
		return true
	}
	switch r {
	case 0x00B7, 0x2027, 0x30FB, // · ‥ ・
		0xFF0E, 0xFF0C, 0xFF1A: // ．，：
		return true
	}
	return false
}

// isEmojiRune 常见 emoji 区间（与 emojiRatio 一致）
func isEmojiRune(r rune) bool {
	return (r >= 0x1F000 && r <= 0x1FAFF) ||
		(r >= 0x2600 && r <= 0x27BF) ||
		(r >= 0xFE00 && r <= 0xFE0F)
}

// ── 方块/圆形 CJK emoji → 底层汉字（08-03 实锤：🉑🈷 漏网）──
//
// U+1F200 区块的「方块/圆形 CJK 表意文字」emoji（🉑🈷🈶🈚…）本身就是汉字：
//
//	🉑 = 可、🈷 = 月（Unicode 名称即 SQUARED/CIRCLED IDEOGRAPH-<码点>）
//
// 垃圾号用它绕过关键词与 CJK 判定（🉑🈷 = 可月 ≈ 可约 试探，与 可箹/可外 同族）。
// 映射为底层汉字后，关键词/短词/生僻字/AI 全链路都可见。
// 误伤防护：🉑（可）单独出现映射为「可」→ 常用字，仍放行（它是正常 OK emoji）。
var emojiCJKMap = map[rune]rune{
	// 方块/圆形 CJK emoji → 底层汉字（08-03 实锤：🉑🈷 漏网）
	'🈚': '无', '🈯': '指', '🈲': '禁', '🈳': '空', '🈴': '合',
	'🈵': '满', '🈶': '有', '🈷': '月', '🈸': '申', '🈹': '割',
	'🈺': '营', '🉐': '得', '🉑': '可',
	// 09-23 R90：🚪=门（实锤：8832792319「现在柯尚🚪」漏判，🚪(U+1F6AA DOOR)→门 归一化后命中「柯尚门」0.78 投票档）
	'🚪': '门',
	// R146：👆=上（实锤：北京群「👆门」代替「上门」；单发👆→「上」不命中任何敏感词，零误伤）
	'👆': '上',
}

// ── 圈号数字 → ASCII 数字（08-09 R45 实锤：气质少妇一③⑧⑧诠套 = 1388 价格圈号规避）──
// 垃圾号用圈号数字（③⑧⑧）替代价格数字绕过关键词（1388→③⑧⑧，①⑨ 等同理）。
// 映射为 ASCII 数字后，关键词/贝叶斯/AI 全链路可见真实价格。
// 误伤防护：圈号数字在正常聊天（列表编号①②③）也常见——映射本身不触发任何判定，
// 只让后续层看到 ASCII 数字；无配套关键词就不会产生新命中。
// 只映射单数字 ①-⑨/㊀-㊈；⑩/㊉=10（两位）与多位数圈号（⑪-⑳）不映射（无法单字符表示）。
var circledDigitMap = map[rune]rune{
	'①': '1', '②': '2', '③': '3', '④': '4', '⑤': '5',
	'⑥': '6', '⑦': '7', '⑧': '8', '⑨': '9',
	'㊀': '1', '㊁': '2', '㊂': '3', '㊃': '4', '㊄': '5',
	'㊅': '6', '㊆': '7', '㊇': '8', '㊈': '9',
}

// collapseCJKText 插字变体兜底（08-06 R22，用户转发实锤「兼 职」后顺藤摸瓜）：
// normalizeForDetection 只剥离 标点/空白/零宽/emoji 分隔符，但垃圾号可用 Symbol 类字符
// （+、=、①、¥、数字 等，不属于 Punct/Space）插字绕过——「兼+职」「兼1职」「兼¥职」
// 均剥不掉 → 3 字以上进不了短词试探分支 → 静默交 AI 判 normal（老病）。
// 本函数剥离 CJK 之间的一切非 CJK 字符（含数字/符号/货币/序号），专供试探词判定使用：
//
//	兼+职 → 兼职（命中 fwdProbeWords）
//	兼1职 → 兼职
//	洗+米 → 洗米
//	深圳1号 → 深圳号（3 字，不满足 <3 字兜底条件，不影响原判定）
//	3D打印 → 3D打印（非 CJK 夹在两 CJK 之间才剥，'3'/'D' 前不是 CJK，不动）
func collapseCJKText(s string) string {
	runes := []rune(s)
	if len(runes) < 3 {
		return s
	}
	out := make([]rune, 0, len(runes))
	for i, r := range runes {
		if isCJK(r) {
			out = append(out, r)
			continue
		}
		prevCJK := i > 0 && isCJK(runes[i-1])
		nextCJK := i+1 < len(runes) && isCJK(runes[i+1])
		if prevCJK && nextCJK {
			continue // CJK 之间的任何非 CJK → 剥离
		}
		out = append(out, r)
	}
	return string(out)
}

// canonicalDupKey 跨用户重复/跨群同文案的聚合键（09-25 实锤：深圳天花板级别 4 账号 2 群
// 轮发「🏆20公里内都可去 @b8qb8」52 条放行）。
//
// 实锤漏洞：垃圾号每条消息开头换一个随机 emoji（🏆🍕⛷️⛳ 轮换）——normalizeForDetection
// 只剥离「两个 CJK 之间」的分隔符，首尾 emoji 保留 → crossDup / 跨群同文案的 map key
// 每条都不一样，协同检测整层被 emoji 轮换打穿，直到 SimHash 事后兜底（慢 3.5 小时）。
//
// 规则：去掉全部 emoji 与空白后作为同文案聚合键——文案相同仅 emoji/空格不同 = 同一文案。
// 误伤评估：正文（CJK/字母/数字/标点）必须一致才会聚合，且各层原有阈值不变
// （crossDup ≥3 账号同群、campaign ≥2 账号 ≥2 群）；正常聊天不会以「同正文不同 emoji」
// 的形态在多账号多群重复。白名单/纯数字/长度下限在归一化键上判定（emoji-only 文案剔除）。
func canonicalDupKey(text string) string {
	return moderationmessage.DedupeKey(text)
}

// normalizeForDetection 混淆归一化：剥离 CJK 之间的分隔符/emoji/零宽
// 示例：
//
//	免.税集.团 → 免税集团
//	当.日.下.单 → 当日下单
//	苏·宝·个·人 → 苏宝个人
//	免🔥税 → 免税
//	17·p·m.ax → 17·p·m.ax（分隔符两侧非 CJK，保留）
//	👇🏻👇🏻（无 CJK）→ 不变
//	🉑🈷 → 可月（方块/圆形 CJK emoji 先映射为汉字）
func normalizeForDetection(s string) string {
	// 第一步：全局剥离不可见规避字符（零宽、Unicode Tags U+E0000..U+E01EF、音乐格式符等）与非 emoji ZWJ；
	// 同时映射方块/圆形 CJK emoji → 底层汉字、圈号数字 → ASCII、异体字与常用繁体 → 简体。
	// 全局剥离不可见字符可同时修复「特价叶1\u2060800\u2060」「支󠆛-󠄆付󠁆-󠀫宝」等绕过，也让 AI 看到干净正文。
	rawRunes := []rune(s)
	runes := make([]rune, 0, len(rawRunes))
	for i, r := range rawRunes {
		if isInvisibleEvasionRune(r) {
			continue
		}
		if r == 0x200D {
			prevEmoji := i > 0 && isEmojiJoinerPart(rawRunes[i-1])
			nextEmoji := i+1 < len(rawRunes) && isEmojiJoinerPart(rawRunes[i+1])
			if !prevEmoji || !nextEmoji {
				continue
			}
		}
		if v, ok := emojiCJKMap[r]; ok {
			runes = append(runes, v)
		} else if v, ok := circledDigitMap[r]; ok {
			runes = append(runes, v)
		} else if v, ok := knownVariantChars[r]; ok {
			if v != 0 {
				runes = append(runes, v)
			} else {
				runes = append(runes, r) // 含义未定：保留原字（仍会被 containsVariantChar 拦截）
			}
		} else if v, ok := tradToSimpMap[r]; ok {
			runes = append(runes, v)
		} else {
			runes = append(runes, r)
		}
	}
	if len(runes) == 0 {
		return ""
	}
	// 第二步：剥离两个 CJK 字符之间的**连续**分隔符/emoji 序列（修复「有  空  啦」「水.果..机」「支--付--宝」等
	// 多字符分隔绕过旧版单字符 prev/next 检查的漏洞）。两侧非 CJK（如 17·p·m.ax、5.5寸、t.me/xxx、👇🏻👇🏻）完整保留。
	out := make([]rune, 0, len(runes))
	for i := 0; i < len(runes); {
		r := runes[i]
		if isSeparatorRune(r) || isEmojiRune(r) {
			j := i + 1
			for j < len(runes) && (isSeparatorRune(runes[j]) || isEmojiRune(runes[j])) {
				j++
			}
			prevCJK := len(out) > 0 && isCJK(out[len(out)-1])
			nextCJK := j < len(runes) && isCJK(runes[j])
			if prevCJK && nextCJK {
				i = j
				continue
			}
			out = append(out, runes[i:j]...)
			i = j
			continue
		}
		out = append(out, r)
		i++
	}
	// 08-10 R51：数字混淆归一化（财务大写数字/字母 o 代 0）——壹日2oo0→一日2000，
	// 壹OoO→1000。必须在 knownVariantChars（壹→一）与分隔符剥离之后执行。
	return normalizeNumeralObfuscation(string(out))
}
