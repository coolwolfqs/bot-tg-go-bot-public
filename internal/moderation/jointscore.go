package moderation

import (
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/risk"
)

// ── 联合评分算法（用户名 + 内容） ─────────────────────────
//
// 借鉴 tg-spam 的多检测器组合思路，将「用户名特征」和「内容特征」
// 量化为 0-100 分，用联合矩阵本地判定，减少对 AI 的依赖：
//   - 垃圾号通常用户名自带引流词/随机串（用户名分高）
//   - 垃圾消息通常命中关键词/繁体/高 emoji/音译（内容分高）
//   - 两者联合 → 高置信拦截；仅其一 → AI 综合判断
//
// 优点：本地计算 O(消息长度)，不耗 AI；正常用户（中文昵称 + 正常内容）
// 分数低，不会误杀。

// usernameScore 用户名特征评分（0-100）
func usernameScore(userName string) (score int, reasons []string) {
	if userName == "" {
		return 0, nil
	}
	raw := userName
	// 混淆归一化（R1）：昵称同样可能插分隔符/零宽（苏·宝·个·人）
	userName = normalizeForDetection(userName)

	add := func(points int, why string) {
		score += points
		reasons = append(reasons, why)
	}

	// 引流词表（分值按垃圾特征强度）
	adWords := []struct {
		w string
		s int
	}{
		{"同城", 30}, {"海选", 25}, {"高端", 20}, {"学生妹", 35}, {"研究生", 25},
		{"妹子", 20}, {"空降", 30}, {"上门", 25}, {"面付", 35}, {"姆狗", 40},
		{"母狗", 40}, {"调教", 35}, {"外卖", 20}, {"私人", 15}, {"定制", 15},
		{"白幼瘦", 35}, {"洛丽塔", 35}, {"萝莉", 35}, {"少女", 20}, {"主播", 15},
		{"直播", 20}, {"妹", 10}, {"约", 15}, {"付", 15},
		{"低价", 15}, {"低價", 15}, {"出售", 20}, {"批发", 15}, {"号商", 25}, {"接码", 25},
		// 08-09 R48 人设/服务词族（补 R40-R47 漏判账号签名——学妹/兼职/少妇/单亲妈妈/网课
		// 等当前招嫖人设昵称此前零计分，导致 uScore=0 全链路无信号）：
		{"学妹", 20}, {"学姐", 15}, {"大学生", 20}, {"兼职", 20}, {"单亲妈妈", 25},
		{"少妇", 25}, {"人妻", 25}, {"网课", 25}, {"课表", 20}, {"家教", 15},
		{"幼师", 20}, {"模特", 15}, {"气质", 10}, {"御姐", 15}, {"熟女", 20}, {"风韵", 10},
		// R146 现网漏放高置信广告昵称（DMA/外挂/发票/灰产/查档/博彩）：
		{"公益dma", 35}, {"dma交流", 35}, {"纯读解密", 35}, {"内部周卡", 35}, {"单机全功能", 35},
		{"全功能公益", 35}, {"软路由追踪", 35}, {"重金寻条", 35}, {"代开发票", 35}, {"增值税发票", 35},
		{"专用发票", 30}, {"六合彩", 40}, {"六合采", 40}, {"简职", 25}, {"简介", 15},
		// R150 现网漏放外挂/DMA/赌博盘口高置信广告昵称（24h 实锤：SJZ-DMA/软路由雷达/私人范围/告别拉闸）：
		{"单机dma", 35}, {"双机dma", 35}, {"软路由雷达", 35}, {"私人范围", 35}, {"告别拉闸", 35},
		{"主播大号", 30}, {"内部辅助", 35}, {"透视自瞄", 40}, {"范围热能", 35},
		{"首存", 35}, {"彩金", 35}, {"上下分", 40}, {"ag视讯", 40}, {"pg电子", 40},
		{"盘口", 35}, {"菠菜", 30}, {"时时彩", 40}, {"幸运飞艇", 40}, {"计划群", 35},
		{"包赔", 35}, {"返水", 30},
		// R160/R162 现网实锤：明牌收益/引流昵称（如「点我日入一万」「点我暴富」「点我赚钱」）：
		{"点我日入", 45}, {"点我暴富", 45}, {"点我赚钱", 45}, {"点我发财", 45}, {"日入过万", 45},
		{"日入", 35}, {"日赚", 35}, {"月入", 30}, {"躺赚", 35}, {"带你赚钱", 40}, {"稳赚", 35}, {"暴富", 30}, {"捡钱", 35},
	}
	// 色情/引流昵称词（高权重——昵称本身就是广告，如「口暴 69 蛇纹」「学生妹找我」）
	pornNameWords := []struct {
		w string
		s int
	}{
		{"口暴", 45}, {"口交", 45}, {"蛇纹", 40}, {"69", 30}, {"丝袜", 35},
		{"黑丝", 35}, {"制服", 30}, {"空姐", 30}, {"护士", 25}, {"约炮", 45},
		{"裸聊", 45}, {"主奴", 40}, {"找我", 35}, {"私我", 35}, {"加我", 35},
		{"秒回", 30}, {"在线", 25}, {"开课", 35}, {"补课", 35}, {"外围", 35},
		{"空降", 30}, {"幼态", 35}, {"童颜", 35},
		// 08-05 实锤账号：友酱🍓可上门 / 乔诗雪🌼女大自聊 发「在岗」——
		// 自聊/陪聊/女大/可约 是陪聊引流昵称的典型标记，必须计分（可上门 由上方「上门」覆盖，不重复计）
		{"自聊", 30}, {"陪聊", 30}, {"女大", 25}, {"可约", 35},
		// 08-07 实锤：极品甜妹/极品大蜜形 是招嫖人设昵称典型（内容发 xiong大会叫 三线全漏）
		{"甜妹", 25}, {"极品甜妹", 30}, {"大蜜", 20},
		// 08-09 R48 联系/服务/人设宠物名词族（点简介/看简介/看主页/私聊大号 = 引流指令；
		// 看主页 08-11 R52 补入（亭亭（看主页）家族昵称签名，与 看简介 同档）；
		// 崽崽/宝贝/丫头 单独 10 分弱信号，与人设词组合才构成签名）
		{"点简介", 35}, {"看简介", 30}, {"看主页", 30}, {"私聊大号", 40}, {"私聊", 20}, {"联系", 15},
		{"主页", 15}, {"全套", 35}, {"包夜", 40}, {"过夜", 40},
		{"崽崽", 10}, {"宝贝", 10}, {"丫头", 10}, {"小姐姐", 15}, {"妹妹", 10},
		// 08-11 R57 联系方式变体（A1 规避：薇信=微信谐音、企鹅号=QQ；昵称即联系方式本体）
		{"薇信", 25}, {"企鹅号", 15},
		// R146 现网漏放招嫖/会所昵称词（软软甜甜双飞 / 悦澜轩SPA会所 / 谧境商务会所 / 大胸36E 等）：
		{"双飞", 45}, {"spa会所", 40}, {"商务会所", 35}, {"会所", 25}, {"白虎", 40},
		{"足交", 40}, {"风骚", 30}, {"嫩妹", 25}, {"大胸", 30}, {"爆乳", 35},
		{"高潮", 35}, {"探花", 35}, {"约啪", 40},
		// R150 招嫖/色情服务暗语昵称词（仅高置信黑产语境，不含日常词）：
		{"修车", 30}, {"品茶", 30}, {"丝足", 35}, {"大保健", 40}, {"伴游", 30},
		{"茶艺", 25}, {"课表验证", 35},
	}
	// 引流词表 + 色情词表 合并匹配（大小写不敏感以覆盖 SPA/DMA），最长词优先去重后计分（08-07 规则卫生：
	// 同层不重复计分——命中 极品甜妹 不再计 甜妹/妹；命中 可约 不再计 约；
	// 空降 已从引流表移除（与色情表重复计分 bug））。
	lowerName := strings.ToLower(userName)
	var allNameWords []scoredWord
	for _, aw := range adWords {
		allNameWords = append(allNameWords, scoredWord{aw.w, "昵称含引流词「" + aw.w + "」", aw.s})
	}
	for _, pw := range pornNameWords {
		allNameWords = append(allNameWords, scoredWord{pw.w, "昵称含色情/引流词「" + pw.w + "」", pw.s})
	}
	uniq := map[string]bool{}
	matched := []scoredWord{}
	for _, w := range allNameWords {
		if uniq[w.w] {
			continue // 跨表同词只计一次
		}
		uniq[w.w] = true
		if strings.Contains(lowerName, w.w) {
			matched = append(matched, w)
		}
	}
	nameMatches := dedupLongestWords(matched)
	for _, m := range nameMatches {
		add(m.s, m.label)
	}
	// 罩杯特征（如 花店老板娘38D / 大胸36E），高精确招嫖昵称信号
	if cupSizeNameRe.MatchString(userName) {
		add(25, "昵称含色情/引流词「罩杯标注」")
	}
	// R162：动作+收益诱导昵称结构（如「点我暴富」「点我赚钱」「点我日入过万」）
	if clickProfitNameRe.MatchString(lowerName) && score < 45 {
		add(45-score, "昵称含动作+收益引流结构「点我+赚钱/暴富」")
	}

	// 运行时词表会热更新；昵称采纳长度 >=3 且置信度 >=0.90 的强词，或长度 ==2 且置信度 >=0.95 的极端强词，
	// 将其作为“进入复核”的信号，不让 0.85 的边界词单独扩大处罚面。
	if points, reason := profileKeywordScore(userName, "昵称", 20, nameMatches); points > 0 {
		add(points, reason)
	}

	// 引流词表 + 色情词表 合并匹配（见上方）
	// bot 账号
	if strings.HasSuffix(lowerName, "bot") {
		add(30, "机器人账号")
	}

	// 零宽字符（不可见字符规避检测 = 垃圾号铁证，权重极高）
	// 注意：用归一化前的原始昵称检测——归一化会把不可见字符剥掉，导致信号丢失
	if containsZeroWidth(raw) {
		add(50, "昵称含零宽字符（规避检测）")
	}

	// 长串随机字母数字（R146 修复误杀）：旧版 `len>=8 && !hasCJK` 把所有正常英文名
	// （John Smith / Paola Lis / Alice Chen）全打 35 分导致首条全进 AI 预删甚至投票误杀。
	// 现只对真正像机器生成的无词形长串（交错字母数字 / 长低元音尾号串 / 无元音长辅音串）计分。
	if isSuspiciousNonCJKName(userName) {
		add(35, "长串随机字母数字")
	}

	// @handle 随机串（08-06 实锤）：显示名是中文时 hasCJK=true 会掩盖上面那个信号——
	// 「糖糖 (@n527yiqx43sq)」发「泉水/尤物」全部放行（uScore=0，AI 无异常信号可依）。
	// 垃圾号 handle 是自动生成的随机串（字母数字交错、无词形），
	// 正常用户 handle 多为姓名拼音（zhangming）、拼音+数字（zhangming2024）或英文词——不命中。
	if h := extractHandle(userName); h != "" {
		switch {
		case isInterleavedRandomHandle(h):
			add(35, "用户名随机串(@handle 字母数字交错特征)")
		case isOpaqueTailNumberHandle(h):
			// 尾号数字的长不透明串是较弱的账号信号：用于复核/联合评分，
			// 不与交错随机串等同，降低拼音+年份等正常用户名被放大的风险。
			add(25, "用户名尾号数字不透明串(@handle 自动生成特征)")
		}
	}

	// 纯数字
	if isAllDigits(userName) && utf8.RuneCountInString(userName) >= 4 {
		add(15, "纯数字用户名")
	}

	// 数字+名词组合（03研究生、99妹子）
	runes := []rune(userName)
	for i, r := range runes {
		if r >= '0' && r <= '9' && i+1 < len(runes) && runes[i+1] >= 0x4e00 && runes[i+1] <= 0x9fff {
			add(20, "数字+名词组合（年龄暗示）")
			break
		}
	}

	if score > 100 {
		score = 100
	}
	return score, reasons
}

// scoredWord 词表匹配条目（词 + 计分 + 原因标签）
type scoredWord struct {
	w, label string
	s        int
}

// dedupLongestWords 最长词优先去重（08-07 规则卫生：同层不重复计分）。
// 已命中的长词覆盖其子串短词——命中 极品甜妹 后不再计 甜妹/妹；命中 可约 后不再计 约；
// 命中 xiong大 后不再计 xiong。避免同层重复检测导致的虚高分数与性能浪费。
func dedupLongestWords(words []scoredWord) []scoredWord {
	sort.SliceStable(words, func(i, j int) bool {
		return utf8.RuneCountInString(words[i].w) > utf8.RuneCountInString(words[j].w)
	})
	kept := []scoredWord{}
	for _, w := range words {
		covered := false
		for _, k := range kept {
			if strings.Contains(k.w, w.w) {
				covered = true
				break
			}
		}
		if !covered {
			kept = append(kept, w)
		}
	}
	return kept
}

const (
	profileKeywordMinConfidence      = 0.90
	profileKeywordMinRunes           = 3
	profileKeywordShortMinConfidence = 0.95
	profileKeywordShortMinRunes      = 2
)

// profileKeywordHit 从热更新后的通用 AC 中取一条最高置信强词，供昵称和简介复用。
// 只保留一条最佳命中，避免个人资料中堆叠多个相近词导致分数虚高。
func profileKeywordHit(text string) (common.KeywordHit, bool) {
	var best common.KeywordHit
	found := false
	for _, hit := range common.SearchKeywords(normalizeForDetection(text)) {
		runeLen := utf8.RuneCountInString(hit.Pattern)
		allowed := (runeLen >= profileKeywordMinRunes && hit.Confidence >= profileKeywordMinConfidence) ||
			(runeLen >= profileKeywordShortMinRunes && hit.Confidence >= profileKeywordShortMinConfidence)
		if !allowed {
			continue
		}
		if !found || hit.Confidence > best.Confidence ||
			(hit.Confidence == best.Confidence &&
				runeLen > utf8.RuneCountInString(best.Pattern)) {
			best = hit
			found = true
		}
	}
	return best, found
}

func profileKeywordScore(text, field string, points int, existing []scoredWord) (int, string) {
	hit, ok := profileKeywordHit(text)
	if !ok {
		return 0, ""
	}
	// 通用 AC 与资料页内置表存在交集时，内置表已经给过分；不重复累加。
	for _, word := range existing {
		// 内置表覆盖了同一个词，或覆盖了更具体的长词时才跳过。
		// 若热词比内置的泛词更具体（例如“泛词 + 新的灰产短语”），保留
		// 额外信号，以便资料页也能随热加载识别新的组合模式。
		if word.w == hit.Pattern || strings.Contains(word.w, hit.Pattern) {
			return 0, ""
		}
	}
	return points, field + "命中热更新高置信关键词「" + hit.Pattern + "」"
}

// extractHandle 从显示名提取 @handle（格式 "显示名 (@handle)"）：取最后一个 @ 后到空格/括号前的部分
func extractHandle(userName string) string {
	i := strings.LastIndex(userName, "@")
	if i < 0 {
		return ""
	}
	rest := userName[i+1:]
	for j, r := range rest {
		if r == ' ' || r == ')' || r == '）' || r == '(' || r == '（' {
			rest = rest[:j]
			break
		}
	}
	return rest
}

// isRandomHandle 判断 handle 是否包含任一机器生成特征。评分仍在 usernameScore
// 区分交错随机串和尾号不透明串，后者使用更低的弱信号权重。
func isRandomHandle(h string) bool {
	return isInterleavedRandomHandle(h) || isOpaqueTailNumberHandle(h)
}

// isInterleavedRandomHandle 判断“数字不全在末尾”的字母数字交错串。
func isInterleavedRandomHandle(h string) bool {
	if len(h) < 7 {
		return false
	}
	digits := 0
	for i := 0; i < len(h); i++ {
		if h[i] >= '0' && h[i] <= '9' {
			digits++
		}
	}
	if digits == 0 || digits >= len(h) {
		return false
	}
	tailDigits := 0
	for i := len(h) - 1; i >= 0 && h[i] >= '0' && h[i] <= '9'; i-- {
		tailDigits++
	}
	return tailDigits < digits // 数字不全在末尾 = 交错随机
}

// isOpaqueTailNumberHandle 判断“长无词形字母前缀 + 3 位以上尾号”的弱随机信号。
// 拼音姓名/英文词通常更短、元音比例更高或含下划线；本规则同时要求 >=10 位纯字母前缀、
// 元音比例 <=25% 和至少 4 个连续辅音，避免把常见的 姓名+年份 归为随机串。
func isOpaqueTailNumberHandle(h string) bool {
	h = strings.ToLower(strings.TrimSpace(h))
	i := len(h)
	for i > 0 && h[i-1] >= '0' && h[i-1] <= '9' {
		i--
	}
	tailLen := len(h) - i
	if i < 10 || tailLen < 3 {
		return false
	}

	vowels, longestConsonantRun, consonantRun := 0, 0, 0
	for j := 0; j < i; j++ {
		c := h[j]
		if c < 'a' || c > 'z' {
			return false
		}
		if strings.ContainsRune("aeiou", rune(c)) {
			vowels++
			consonantRun = 0
			continue
		}
		consonantRun++
		if consonantRun > longestConsonantRun {
			longestConsonantRun = consonantRun
		}
	}
	return vowels*4 <= i && longestConsonantRun >= 4
}

// containsOwnName 消息内容是否包含发送者本人的昵称或 @用户名（自我宣传引流信号）
//
// 广告号常在文案里带上自己的名字（「友酱可上门，加我」/「我是乔诗雪，私聊」）——
// 姓名出现在广告内容中 = 自卖实锤。正常聊天几乎不会在一条消息里完整提到自己的昵称。
// 匹配策略（防误伤）：
//   - 昵称归一化（剥分隔符/emoji，超长取前 8 字）后做「最长前缀」匹配；
//   - 前缀 ≥3 字：足够独特，直接命中（乔诗雪→乔诗雪女大自聊）——广告常只带名前缀；
//   - 前缀 2 字：要求匹配后下一个字符非 CJK，避免「小红今天来吗」（后接字）误中；
//   - 单字昵称跳过；@用户名：@handle 精确匹配，裸 handle 要求 ≥4 位。
func containsOwnName(text, firstName, tgUsername string) bool {
	if text == "" {
		return false
	}
	// @用户名（大小写不敏感）：@handle 或裸 handle（≥4 位），均要求边界匹配
	// （handle="love2024" 不能命中 "I love life" 中的 love——正常聊天提及英文词不受影响）
	if tgUsername != "" {
		handle := strings.ToLower(tgUsername)
		lower := strings.ToLower(text)
		if containsHandleBoundary(lower, "@"+handle) {
			return true
		}
		if len(handle) >= 4 && containsHandleBoundary(lower, handle) {
			return true
		}
	}
	fn := strings.TrimSpace(normalizeForDetection(firstName))
	runes := []rune(fn)
	if len(runes) < 2 {
		return false // 单字昵称跳过：聊到同名他人概率高
	}
	if len(runes) > 8 {
		runes = runes[:8] // 超长昵称取前 8 字（常见前缀为实名/引流词）
	}
	fn = string(runes)
	t := normalizeForDetection(text)
	// 最长前缀匹配：广告常只提名字简称（「我是乔诗雪」vs 昵称「乔诗雪女大自聊」）
	for l := len(runes); l >= 2; l-- {
		pre := string(runes[:l])
		idx := strings.Index(t, pre)
		if idx < 0 {
			continue
		}
		// 2 字前缀（含完整 2 字昵称）：后接 CJK 视为「更长词的片段」，跳过防误伤
		if l == 2 {
			tail := t[idx+len(pre):] // idx 为字节偏移，len(pre) 为字节长度，切片安全
			nextRune, _ := utf8.DecodeRuneInString(tail)
			if nextRune != utf8.RuneError && isCJK(nextRune) {
				continue
			}
		}
		return true
	}
	return false
}

// containsHandleBoundary handle 边界匹配：匹配处前后不能是字母/数字/下划线，
// 避免裸 handle 命中普通英文单词的子串（handle="love2024" 命中 "I love life"）。
// s 需为小写；handle 为 ASCII。非 ASCII 字节视为边界（安全）。
func containsHandleBoundary(s, handle string) bool {
	if handle == "" {
		return false
	}
	from := 0
	for {
		i := strings.Index(s[from:], handle)
		if i < 0 {
			return false
		}
		i += from
		beforeOK := i == 0 || !isHandleBoundaryChar(s[i-1])
		afterOK := i+len(handle) >= len(s) || !isHandleBoundaryChar(s[i+len(handle)])
		if beforeOK && afterOK {
			return true
		}
		from = i + 1
	}
}

// isHandleBoundaryChar Telegram 用户名允许的字符（小写字母/数字/下划线）
func isHandleBoundaryChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_'
}

// contentScore 内容特征评分（0-100，不含 AI）
// 返回 (score, reasons, persona)；persona=true 表示人设式引流文案（卖惨/学生人设/颜值人设）
// nameInText：消息中包含发送者本人昵称/用户名（自我引流，加分）
func contentScore(text string, kwHit *common.AnalysisResult, repeatCount int, nameInText bool) (int, []string, bool) {
	if text == "" {
		return 0, nil, false
	}

	score := 0
	var reasons []string

	add := func(points int, why string) {
		score += points
		reasons = append(reasons, why)
	}

	// 关键词命中（最高置信度折算）
	if kwHit != nil {
		add(int(kwHit.Confidence*100)*8/10, "关键词命中("+kwHit.Category+" "+strPct(kwHit.Confidence)+")")
	}

	// 繁体字
	if containsTraditional(text) {
		add(15, "含繁体字")
	}

	// 零宽字符（规避检测）
	if containsZeroWidth(text) {
		add(25, "含零宽字符（规避检测）")
	}

	// 纯拼音/音译（无中文且长度 ≥ 3）
	if !hasCJK(text) && utf8.RuneCountInString(text) >= 3 {
		add(15, "纯拼音/字母（音译规避）")
	}

	// emoji 密度
	if emojiRatio(text) >= 0.2 {
		add(15, "emoji 密度高")
	}

	// 色情暗示 emoji 组合（08-11 R57 MECE P6：无文字性暗示广告，≥2 个组合为结构信号）
	// 🍆🍑💦🥵👙🔞 是性暗示常用 emoji，正常聊天 2 个以上同现概率极低；
	// 单个出现（🍆 单发/🥵 表示热）不触发，防误伤正常反应。
	if n := pornEmojiCount(text); n >= 2 {
		add(15, "色情暗示emoji组合("+itoa(n)+"个)")
	}

	// 链接特征
	linkCount := countLinks(text)
	if linkCount >= 3 {
		add(20, "链接过多")
	} else if linkCount >= 1 && !hasCJK(text) {
		add(15, "纯链接/链接+无中文")
	}

	// 提及 bot（使用 distinctBotMentions 支持句中任意位置及中文紧贴的 @xxxbot）
	if distinctBotMentions(text) >= 1 {
		add(15, "提及 bot 账号")
	}

	// 色情符号 + 引流结构（🔞/👉 + @提及 + 资源词）
	if strings.Contains(text, "🔞") {
		add(20, "含色情符号🔞")
	}
	if strings.Contains(text, "👉") && strings.Contains(text, "@") {
		add(15, "引流箭头+提及")
	}
	if strings.Contains(text, "资源") {
		add(10, "资源词")
	}
	if strings.Contains(text, "停用") || strings.Contains(text, "迁移") {
		add(10, "群停用/迁移引流")
	}

	// 卖号/接码广告特征（TG号/成品号/接码 + 国家码价格列表，如「+1美国0.2，+95缅甸0.2」）
	if s := accountSaleScore(text); s > 0 {
		add(s, "卖号/接码广告特征")
	}

	// R150：共性黑产组合规则（赌博/盘口、招嫖暗语双维组合、试探短句+引流动作）——
	// 均要求强黑产专有词或跨维度组合，确保日常聊天（喝茶/修车/麻将/问在吗）0 分不误杀。
	if s, label := gamblingComboScore(text); s > 0 {
		add(s, label)
	}
	if s, label := escortComboScore(text); s > 0 {
		add(s, label)
	}
	if s, label := probeLeadComboScore(text); s > 0 {
		add(s, label)
	}

	// 问询/短句引流特征（补课宝宝吗 / 有X的来）
	askWords := []string{"宝宝", "吗", "的来", "在吗", "联系", "加我", "滴滴"}
	for _, w := range askWords {
		if strings.Contains(text, w) {
			add(5, "引流问询词「"+w+"」")
		}
	}

	// 招嫖人设/身体词（08-07 实锤：极品甜妹 xiong大会叫 全漏——拼音代字绕过中文关键词）
	pornContentWords := []struct {
		w string
		s int
	}{
		{"极品甜妹", 35}, {"甜妹", 25}, {"会叫", 15}, {"胸大", 25},
		{"xiong大", 30}, {"xiong", 10}, {"nai大", 25}, {"nai子", 25},
		// 08-11 R52：微胖=身材人设词（微胖乃大/微胖少妇 招嫖家族反复使用；单独 10 弱信号——
		// 正常「微胖」闲聊不触发任何档位，仅给 AI/联合评分提供家族上下文，防微胖XXX新变体）
		{"微胖", 10},
	}
	// 最长词优先去重后计分（极品甜妹 覆盖 甜妹；xiong大 覆盖 xiong——同层不重复计分）
	var cMatched []scoredWord
	for _, pw := range pornContentWords {
		if strings.Contains(strings.ToLower(text), pw.w) {
			cMatched = append(cMatched, scoredWord{pw.w, "招嫖/色情词「" + pw.w + "」", pw.s})
		}
	}
	for _, m := range dedupLongestWords(cMatched) {
		add(m.s, m.label)
	}

	// 日入金额引流词（08-10 R51 实锤家族：看竹叶=主页/看蒹介=简介 同音引导看号主页——
	// 垃圾号专属，正常聊天不出现；充电宝投放/招人 是该引流家族话术名）。
	// 归一化 電→电/萬→万/壹→一 后简繁变体统一命中；0.85+ 关键词已在 handler 直封，
	// 此处给联合评分/AI 提供弱变体（如 0.80 档/未直封组合）的剩余信号。
	incomeLeadWords := []struct {
		w string
		s int
	}{
		{"看竹叶", 25}, {"看蒹介", 30}, {"充电宝投放", 25}, {"充电宝招人", 25},
	}
	for _, w := range incomeLeadWords {
		if strings.Contains(text, w.w) {
			add(w.s, "日入金额引流词「"+w.w+"」")
		}
	}

	// 重复消息
	if repeatCount >= 2 {
		add(15, "重复消息("+itoa(repeatCount+1)+"次)")
	}

	// 消息包含发送者本人姓名/用户名（自卖实锤：广告文案里带上自己名字 = 自我引流）
	if nameInText {
		add(15, "消息含本人昵称/用户名（自我引流）")
	}

	// 人设式引流文案检测（卖惨/学生人设/颜值人设 → 引导私聊诈骗/色情引流）
	persona := false
	// 1) 卖惨/博同情
	emotionWords := []string{"撑不住", "口袋空空", "生活", "穷", "没钱", "求", "可怜", "失业", "困难", "借", "赚不到", "养不起", "看病", "住院", "孩子", "老人", "房租", "交不起", "走投无路", "无奈", "卑微", "难"}
	hitCount := 0
	for _, w := range emotionWords {
		if strings.Contains(text, w) {
			hitCount++
		}
	}
	if hitCount >= 2 {
		persona = true
		add(15, "卖惨/博同情文案("+itoa(hitCount)+"词)")
	}
	// 2) 学生人设引流（XX学院毕业/在校大学生 → 清纯女大学生人设，色情引流常见开场）
	studentWords := []string{"学院", "毕业", "在校", "大学生", "学妹", "学姐", "校园", "研究生", "学生"}
	for _, w := range studentWords {
		if strings.Contains(text, w) {
			persona = true
			add(10, "学生人设文案「"+w+"」")
			break
		}
	}
	// 3) 颜值/人设词
	yanziWords := []string{"纯欲", "可盐可甜", "白幼瘦", "高颜值", "御姐", "萝莉", "少女", "女神"}
	for _, w := range yanziWords {
		if strings.Contains(text, w) {
			persona = true
			add(10, "颜值人设词「"+w+"」")
			break
		}
	}

	if score > 100 {
		score = 100
	}
	return score, reasons, persona
}

// countryCodeRe 国家码+国家名结构（卖号广告：+1美国0.2、+95缅甸0.3）
var countryCodeRe = regexp.MustCompile(`\+[0-9]{1,3}(美国|缅甸|孟加拉|哥伦比亚|尼日利亚|印尼|越南|泰国|菲律宾|俄罗斯|英国|德国|法国|澳大利亚|加拿大|新加坡|马来西亚|印度|巴西|土耳其|乌克兰|巴基斯坦|日本|韩国|意大利|西班牙|荷兰|波兰|阿根廷|南非|埃及|墨西哥)`)

// obfuscatedIncomeRe 数字混淆日入金额结构（08-10 R51 实锤：壹日2oo0=一日2000/1天壹OoO=一天1000）。
// 仅在 handler 的 R51 直封层使用（必须叠加 hasNumeralEvasion 混淆信号）——
// 归一化（壹→一、o→0、萬→万）后金额已是 ASCII 数字或 X万/千：
//
//	壹日2oo0→一日2000、1天壹OoO→1天1000、每日壹万→每日一万
//
// 防误伤：本正则单独出现（无混淆信号）不触发任何判定——「每天3000步」「一天2000」
// 等正常计数/薪资表述不在此直封（交 AI/简介链路）。
var obfuscatedIncomeRe = regexp.MustCompile(`(一日|一天|每日|每天|[0-9]天)([0-9]{3,}|[0-9]{1,}[万千]|[一二三四五六七八九][万千])`)

// accountSaleScore 卖号/接码类广告特征分：TG号/成品号/接码 词 + 国家码+价格结构
func accountSaleScore(text string) int {
	score := 0
	lower := strings.ToLower(text)
	for _, w := range []string{"tg号", "成品号", "接码", "注册卡", "卡商", "号出售", "买号", "卖号", "出号", "收号", "账号出售", "出售账号"} {
		if strings.Contains(lower, w) {
			score += 30
			break
		}
	}
	matches := countryCodeRe.FindAllString(text, -1)
	if len(matches) >= 2 {
		score += 40
	} else if len(matches) == 1 {
		score += 20
	}
	return score
}

// gamblingComboScore R150 赌博/盘口/彩票黑产组合评分（0-55 分）。
// 强黑产专有词单中即计分；中性词必须 >=2 个组合或与强词叠加，避免日常聊棋牌/麻将/赔率误杀。
func gamblingComboScore(text string) (int, string) {
	norm := strings.ToLower(normalizeForDetection(text))
	strongWords := []string{
		"首存", "彩金", "上下分", "ag视讯", "pg电子", "幸运飞艇", "极速赛车",
		"时时彩", "六合彩", "六合采", "盘口", "包赔", "流水返水", "电子爆分",
		"捕鱼上下分", "彩票计划", "带飞回血", "回血上岸", "大发快三", "加拿大28", "pc28",
	}
	ctxWords := []string{
		"返水", "赔率", "提现秒到", "注册送", "试玩金", "充值送",
		"计划群", "稳赚", "带飞", "上岸", "洗码", "打码量", "真人视讯", "流水",
	}
	strongHit := ""
	for _, w := range strongWords {
		if strings.Contains(norm, w) {
			strongHit = w
			break
		}
	}
	ctxCount := 0
	for _, w := range ctxWords {
		if strings.Contains(norm, w) {
			ctxCount++
		}
	}
	if strongHit != "" {
		score := 35
		if ctxCount >= 1 {
			score = 55
		}
		return score, "赌博/盘口组合特征「" + strongHit + "」"
	}
	if ctxCount >= 2 {
		return 30, "赌博/博彩语境组合(" + itoa(ctxCount) + "词)"
	}
	return 0, ""
}

// escortComboScore R150 招嫖/色情暗语双维组合评分（0-55 分）。
// 强招嫖短语单中即计分；暗语词（喝茶/修车/品茶/空降/上门等）必须与交易/引流词同时出现才计分，
// 防止正常生活表述（「周末喝茶」「去修车」「点外卖」）被误杀。
func escortComboScore(text string) (int, string) {
	norm := strings.ToLower(normalizeForDetection(text))
	strongPhrases := []string{
		"修车验证", "品茶网", "喝茶资源", "同城品茶", "同城约茶", "同城上门",
		"全国空降", "全套服务", "丝足按摩", "大保健", "伴游预约", "海选资源",
		"极品外围", "面付不预付", "先服务后付", "课表验证", "可空降", "可上门",
	}
	for _, w := range strongPhrases {
		if strings.Contains(norm, w) {
			return 40, "招嫖/色情服务特征「" + w + "」"
		}
	}
	serviceHints := []string{
		"品茶", "喝茶", "修车", "茶艺", "空降", "上门", "包夜", "过夜",
		"课表", "丝足", "伴游", "外围", "海选", "全套",
	}
	dealHints := []string{
		"面付", "定金", "路费", "私聊", "滴滴", "加微", "看主页", "看简介",
		"明码标价", "私我", "加我", "验人", "秒回",
	}
	svcHit := ""
	for _, w := range serviceHints {
		if strings.Contains(norm, w) {
			svcHit = w
			break
		}
	}
	if svcHit == "" {
		return 0, ""
	}
	dealHit := ""
	for _, w := range dealHints {
		if strings.Contains(norm, w) {
			dealHit = w
			break
		}
	}
	if dealHit != "" {
		return 35, "招嫖暗语组合「" + svcHit + "+" + dealHit + "」"
	}
	return 0, ""
}

// probeLeadComboScore R150 试探性引流短句识别（0-25 分，仅作信号叠加不单独直封）。
// 仅对长度 <=24 字且同时包含「试探问询词」与「私聊/看资料引导动作」的短句计分，
// 正常群友问「在吗」「有人吗」「找个吃饭搭子」不带引流动作得 0 分。
func probeLeadComboScore(text string) (int, string) {
	if utf8.RuneCountInString(text) > 24 {
		return 0, ""
	}
	norm := strings.ToLower(normalizeForDetection(text))
	probeWords := []string{"在吗", "有人吗", "有空", "搭子", "资源", "滴滴", "约吗", "在的", "同城"}
	leadActions := []string{"私聊", "私我", "加我", "看简介", "看主页", "点主页", "点头像", "加微", "加v", "vx"}
	pHit, lHit := "", ""
	for _, w := range probeWords {
		if strings.Contains(norm, w) {
			pHit = w
			break
		}
	}
	if pHit == "" {
		return 0, ""
	}
	for _, w := range leadActions {
		if strings.Contains(norm, w) {
			lHit = w
			break
		}
	}
	if lHit != "" {
		return 25, "试探短句+引流动作「" + pHit + "+" + lHit + "」"
	}
	return 0, ""
}

// jointDecide is kept as a compatibility adapter for older tests and callers.
// The matrix itself lives in jointSignal (rulebook.go), and its action is
// derived from risk.Policy rather than a parallel switch of side effects.
func jointDecide(uScore, cScore int, persona bool) (string, float64, string) {
	category, confidence, signal, ok := jointSignal(uScore, cScore, persona)
	if !ok {
		return "", 0, ""
	}
	switch risk.DefaultPolicy().Assess(signal).Disposition {
	case risk.Restrict:
		return category, confidence, "ban"
	case risk.Review:
		return category, confidence, "vote"
	case risk.Warn:
		return category, confidence, "warn"
	default:
		return "", 0, ""
	}
}

// ── 工具函数 ──────────────────────────────────────────────

func isAllDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func strPct(f float64) string {
	return itoa(int(f*100)) + "%"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func countLinks(text string) int {
	n := 0
	lower := strings.ToLower(text)
	for _, marker := range []string{"http://", "https://", "t.me/"} {
		n += strings.Count(lower, marker)
	}
	return n
}

// pornEmoji 色情暗示 emoji（08-11 R57 MECE P6：无文字性暗示广告的符号载体）
var pornEmoji = map[rune]bool{
	'🍆': true, '🍑': true, '💦': true, '🥵': true, '👙': true, '🔞': true,
}

// pornEmojiCount 统计文本中色情暗示 emoji 个数
func pornEmojiCount(text string) int {
	n := 0
	for _, r := range text {
		if pornEmoji[r] {
			n++
		}
	}
	return n
}

func emojiRatio(text string) float64 {
	total := utf8.RuneCountInString(text)
	if total == 0 {
		return 0
	}
	emoji := 0
	for _, r := range text {
		// 常见 emoji 区间
		if r >= 0x1F300 && r <= 0x1FAFF || r >= 0x2600 && r <= 0x27BF || r >= 0xFE00 && r <= 0xFE0F {
			emoji++
		}
	}
	return float64(emoji) / float64(total)
}

func trimMentions(s string) string {
	// 去掉 @username 前缀，看剩余是否以 bot 结尾
	fields := strings.Fields(s)
	for _, f := range fields {
		if strings.HasPrefix(f, "@") {
			return f
		}
	}
	return s
}

// cupSizeNameRe 招嫖昵称常见罩杯标注（如 36E/38D/34F）；排除 B/C 及 31/39 以避免型号/编号误伤。
var (
	cupSizeNameRe     = regexp.MustCompile(`(?:^|[^0-9A-Za-z])3[2-8][DEFGHdefgh](?:$|[^0-9A-Za-z])`)
	clickProfitNameRe = regexp.MustCompile(`点我.{0,4}(?:赚|富|钱|万|入)`)
)

// isSuspiciousNonCJKName 判断非中文显示名是否属于“长串随机字母数字”机器生成名，
// 避免把正常英文姓名（John Smith / Paola Lis / Alice Chen）误打 +35 分。
// 注：(@handle) 部分已由 extractHandle + isInterleavedRandomHandle / isOpaqueTailNumberHandle 独立评分，
// 这里只检查剥离 (@handle) 后的显示名部分。
func isSuspiciousNonCJKName(userName string) bool {
	if hasCJK(userName) {
		return false
	}
	display := userName
	if idx := strings.LastIndex(display, "(@"); idx >= 0 {
		display = display[:idx]
	}
	display = strings.TrimSpace(display)
	if display == "" {
		return false
	}
	fields := strings.Fields(display)
	if len(fields) != 1 {
		// 多个以空格分隔的英文词（如 John Smith / Paola Lis）是常见正常姓名，不按随机串加分。
		return false
	}
	tok := fields[0]
	if len(tok) < 8 {
		return false
	}
	if isInterleavedRandomHandle(tok) || isOpaqueTailNumberHandle(tok) {
		return true
	}
	// 纯 ASCII 字母长串（≥9 位）：低元音比（≤20%）且连续辅音 ≥5（如 Cnuddyhzxh）= 机器随机串；
	// 正常单英文名（Alexander / Elizabeth / Christopher）元音比 ≥30% 且无 ≥5 连续辅音，安全放行。
	lower := strings.ToLower(tok)
	vowels, longestConsonant, run := 0, 0, 0
	for i := 0; i < len(lower); i++ {
		c := lower[i]
		if c < 'a' || c > 'z' {
			return false
		}
		if strings.ContainsRune("aeiou", rune(c)) {
			vowels++
			run = 0
		} else {
			run++
			if run > longestConsonant {
				longestConsonant = run
			}
		}
	}
	return len(lower) >= 9 && vowels*5 <= len(lower) && longestConsonant >= 5
}

// containsZeroWidth 检测零宽/不可见规避字符（含 Unicode Tags U+E0000..U+E01EF、
// 音乐格式控制符 U+1D173..U+1D17A、非 emoji 变体选择符 U+FE00..U+FE0D 等）。
// 合法复合 emoji 内部的 ZWJ (U+200D)（如 👨‍💻 / 👨‍👩‍👧 / ❤️‍🔥）不误判为规避字符。
func containsZeroWidth(s string) bool {
	runes := []rune(s)
	for i, r := range runes {
		if isInvisibleEvasionRune(r) {
			return true
		}
		if r == 0x200D {
			prevEmoji := i > 0 && isEmojiJoinerPart(runes[i-1])
			nextEmoji := i+1 < len(runes) && isEmojiJoinerPart(runes[i+1])
			if !prevEmoji || !nextEmoji {
				return true
			}
		}
	}
	return false
}
