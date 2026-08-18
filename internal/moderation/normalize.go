package moderation

import "unicode"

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

// containsVariantChar 文本是否含已知规避用罕见字
func containsVariantChar(s string) bool {
	for _, r := range s {
		if _, ok := knownVariantChars[r]; ok {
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
		if _, ok := circledDigitMap[r]; ok {
			return true
		}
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

// isSeparatorRune 分隔符：标点/空白/·/零宽
func isSeparatorRune(r rune) bool {
	if unicode.IsPunct(r) || unicode.IsSpace(r) {
		return true
	}
	switch r {
	case 0x00B7, 0x2027, 0x30FB, // · ‥ ・
		0x200B, 0x200C, 0x200D, 0x200E, 0x200F, 0x2060, 0xFEFF, 0x00AD, // 零宽/软连字符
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
	'🈚': '无', '🈯': '指', '🈲': '禁', '🈳': '空', '🈴': '合',
	'🈵': '满', '🈶': '有', '🈷': '月', '🈸': '申', '🈹': '割',
	'🈺': '营', '🉐': '得', '🉑': '可',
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
	// 第一步：方块/圆形 CJK emoji → 底层汉字（🉑🈷→可月、🈶🈚→有无）＋圈号数字→ASCII。
	// 必须先于 CJK 判定，后续分隔符剥离/关键词/短词/AI 全部对归一化字符生效。
	runes := make([]rune, 0, len(s))
	for _, r := range s {
		if v, ok := emojiCJKMap[r]; ok {
			runes = append(runes, v)
		} else if v, ok := circledDigitMap[r]; ok {
			runes = append(runes, v)
		} else {
			runes = append(runes, r)
		}
	}
	if len(runes) == 0 {
		return s
	}
	out := make([]rune, 0, len(runes))
	for i, r := range runes {
		// 罕见异体字/谐音字 → 标准字（丄菛→上门、仩門→上门）；必须先于 isCJK（变体字本身也在 CJK 区间）
		if v, ok := knownVariantChars[r]; ok {
			if v != 0 {
				out = append(out, v)
			} else {
				out = append(out, r) // 含义未定：保留原字（仍会被 containsVariantChar 拦截）
			}
			continue
		}
		if isCJK(r) {
			out = append(out, r)
			continue
		}
		prevCJK := i > 0 && isCJK(runes[i-1])
		nextCJK := i+1 < len(runes) && isCJK(runes[i+1])
		if prevCJK && nextCJK && (isSeparatorRune(r) || isEmojiRune(r)) {
			continue // 两个 CJK 之间的分隔符 → 剥离
		}
		out = append(out, r)
	}
	// 08-10 R51：数字混淆归一化（财务大写数字/字母 o 代 0）——壹日2oo0→一日2000，
	// 壹OoO→1000。必须在 knownVariantChars（壹→一）与分隔符剥离之后执行。
	return normalizeNumeralObfuscation(string(out))
}
