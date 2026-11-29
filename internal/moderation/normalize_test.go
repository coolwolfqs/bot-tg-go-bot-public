package moderation

import (
	"strings"
	"testing"

	"tg-go-bot/internal/common"
)

// 回归：混淆归一化（R1）——剥离 CJK 之间分隔符，变体文本命中关键词
func TestNormalizeForDetection(t *testing.T) {
	cases := []struct{ in, want string }{
		{"免.税集.团", "免税集团"},
		{"当.日.下.单·现.货.秒.发", "当日下单现货秒发"},
		{"苏·宝·个·人", "苏宝个人"},
		{"免🔥税", "免税"},
		{"免 税 集 团", "免税集团"},        // 空格分隔
		{"17·p·m.ax", "17·p·m.ax"}, // 分隔符两侧非 CJK → 保留（不破坏 t.me/ 类链接检测）
		{"企业GV-SL-CKTN-Getchatsms-esim双向软件", "企业GV-SL-CKTN-Getchatsms-esim双向软件"},
		{"5.5寸手机", "5.5寸手机"},              // 数字间点保留
		{"👇🏻👇🏻👇🏻", "👇🏻👇🏻👇🏻"},              // 无 CJK → 不变
		{"今天天气不错，适合出去走走", "今天天气不错适合出去走走"}, // 中文标点两侧 CJK → 剥离
		{"开课啦", "开课啦"},
		{"t.me/abc123", "t.me/abc123"}, // 链接保留
		{"🉑🈷", "可月"},                   // 方块/圆形 CJK emoji → 汉字（08-03 实锤）
		{"🈶🈚", "有无"},
		{"🉑以", "可以"},
		{"🉑·🈷", "可月"},                // 映射后分隔符两侧均为 CJK → 剥离
		{"气质少妇一③⑧⑧诠套", "气质少妇1388诠套"}, // R45 圈号③⑧⑧→388 + R51 一→1：全链路可见价格1388
		{"①⑨㊀㊈", "1919"},             // 圈号单数字 ①-⑨/㊀-㊈ → ASCII
	}
	for _, c := range cases {
		if got := normalizeForDetection(c.in); got != c.want {
			t.Errorf("normalize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// 回归：混淆变体文本经归一化后必须命中对应关键词（免.税 → 免税集团）
func TestConfusedVariantHitsKeyword(t *testing.T) {
	ad := "免.税集.团7.折出水.果..机 🔥 17·p·m.ax入手只4k 🔥 💋全新未激活🔥渠道正品 💋 当.日.下.单·现.货.秒.发 拿货联系 @kf741"
	norm := normalizeForDetection(ad)
	kw := localKeywordMatch(norm)
	if kw == nil || kw.Confidence < 0.85 {
		t.Fatalf("混淆变体未命中关键词: kw=%+v norm=%q", kw, norm)
	}
	t.Logf("命中: %s %.2f (norm=%q)", kw.Category, kw.Confidence, norm)

	// 正常聊天归一化后不应误伤
	normal := "今天天气不错，适合出去走走，有人一起吗"
	if kw := localKeywordMatch(normalizeForDetection(normal)); kw != nil && kw.Confidence >= 0.85 {
		t.Fatalf("正常消息误伤: %+v", kw)
	}
	// R45：圈号数字价格 + 少妇人设 + 全套谐音 → 归一化后命中关键词直封
	leak := "气质少妇一③⑧⑧诠套"
	normLeak := normalizeForDetection(leak)
	kw2 := localKeywordMatch(normLeak)
	if kw2 == nil || kw2.Confidence < 0.85 {
		t.Fatalf("R45 实锤未命中关键词: kw=%+v norm=%q", kw2, normLeak)
	}
	t.Logf("R45 命中: %s %.2f (norm=%q)", kw2.Category, kw2.Confidence, normLeak)
}

// 回归：北京群超短试探消息（08-02 漏网批量）
func TestShortSpamVariants(t *testing.T) {
	// 1. 异体字归一化：丄菛→上门、可箹→可约
	cases := []struct{ in, want string }{
		{"丄菛", "上门"},
		{"可箹", "可约"},
		{"箜闲", "空闲"},
		{"可上閅", "可上门"},
	}
	for _, c := range cases {
		if got := normalizeForDetection(c.in); got != c.want {
			t.Errorf("normalize(%q) = %q, want %q", c.in, got, c.want)
		}
	}

	// 2. 归一化后命中短词敏感表
	for _, w := range []string{"丄菛", "可箹", "带劲", "出勤", "可鱼", "🉑外", "可🐟"} {
		norm := normalizeForDetection(w)
		if !isShortSensitive(norm) {
			t.Errorf("短词未命中: %q (norm=%q)", w, norm)
		}
	}

	// 3. 无意义超短判定
	meaningless := []string{"y", "n", "l", "!", "u", "y?", "1", "2"}
	for _, s := range meaningless {
		if !isMeaninglessShort(s) {
			t.Errorf("应判为无意义: %q", s)
		}
	}
	notMeaningless := []string{"👍", "ok", "带劲", "好", "👋👋", "12", "123456"}
	for _, s := range notMeaningless {
		if isMeaninglessShort(s) {
			t.Errorf("不应判为无意义: %q", s)
		}
	}
}

// 回归：换字符试探（y→n→l）按用户维度累计，防换字规避
func TestMeaninglessShortLadder(t *testing.T) {
	addToHistory(-1001, 111, "y")
	addToHistory(-1001, 111, "n") // 同用户第二条无意义短消息
	if n := countMeaninglessShort(-1001, 111); n < 2 {
		t.Fatalf("应按用户累计无意义消息: %d", n)
	}
	// 不同用户互不影响
	if n := countMeaninglessShort(-1001, 222); n != 0 {
		t.Fatalf("不同用户不应累计: %d", n)
	}
}

// 回归：方块/圆形 CJK emoji 试探（08-03 实锤 🉑🈷 漏网）
// 🉑=可、🈷=月（U+1F200 区块，本身就是汉字），垃圾号用它绕过关键词与 CJK 判定
func TestEmojiCJKProbe(t *testing.T) {
	// 1. 归一化后映射为汉字
	if got := normalizeForDetection("🉑🈷"); got != "可月" {
		t.Fatalf("normalize(🉑🈷) = %q, want 可月", got)
	}
	// 2. 全链路：映射后的「可月」必须命中短词规则（可月≈可约 试探）
	if !isShortSensitive(normalizeForDetection("🉑🈷")) {
		t.Error("🉑🈷 归一化为可月后应命中短词规则")
	}
	if !isShortSensitive("可月") {
		t.Error("可月 应命中短词规则")
	}
	// 3. 误伤防护：🉑（可）单独出现仍放行（正常 OK emoji）
	if isShortSensitive("可") {
		t.Error("单字 可 不应误伤")
	}
	// 4. 生僻字规则不应误伤（可/月 均为常用字）
	if lv, ok := rareProbeLevel("可月"); ok {
		t.Errorf("可月 不应触发生僻字试探 (L%d)", lv)
	}
}

// 09-23 R90：🚪=门 归一化（8832792319「现在柯尚🚪」漏判）
func TestDoorEmojiToChar(t *testing.T) {
	// 加载词表并构建 AC 自动机（与 zb_candidate_0828_test.go 一致）
	t.Setenv("WORDLISTS_PATH", "../../wordlists.json")
	f := common.LoadWordlistsFile()
	if f == nil {
		t.Skip("wordlists.json 不存在")
	}
	common.ApplyKeywordPatterns(f.KeywordPatterns)
	defer func() {
		def := make([]common.WordlistEntry, 0, len(common.KeywordPatterns))
		for _, p := range common.KeywordPatterns {
			def = append(def, common.WordlistEntry{Pattern: p.Pattern, Category: p.Category, Confidence: p.Confidence})
		}
		common.ApplyKeywordPatterns(def)
	}()

	// 1. 归一化：🚪→门
	if got := normalizeForDetection("现在柯尚🚪"); got != "现在柯尚门" {
		t.Fatalf("normalize(现在柯尚🚪) = %q, want 现在柯尚门", got)
	}
	if got := normalizeForDetection("柯尚🚪"); got != "柯尚门" {
		t.Fatalf("normalize(柯尚🚪) = %q, want 柯尚门", got)
	}
	// 2. 归一化后的文本应命中关键词「柯尚门」
	r := localKeywordMatch("现在柯尚🚪")
	t.Logf("localKeywordMatch(现在柯尚🚪) = %+v", r)
	if r == nil || r.Category == "normal" {
		t.Error("现在柯尚🚪 归一化后应命中柯尚门关键词")
	}
	if r != nil && r.Confidence < 0.78 {
		t.Errorf("现在柯尚🚪 置信度 %.2f < 0.78", r.Confidence)
	}
}

// 回归：苛月 = 可约 谐音变体（08-07 用户反馈「苛月」漏网）
// 苛=可同音、月=约同音；苛/月 均为常用字，生僻字试探规则不触发，必须进短词表
func TestKekeYueHomophone(t *testing.T) {
	// 1. 裸词必须命中短词规则
	for _, w := range []string{"苛月", "苛约"} {
		if !isShortSensitive(w) {
			t.Errorf("%s 应命中短词规则（苛=可同音、月/约=约同音）", w)
		}
	}
	// 2. 不触发生僻字试探（误伤防护：半生僻词走短词表而非 L2）
	if lv, ok := rareProbeLevel("苛月"); ok {
		t.Errorf("苛月 不应触发生僻字试探 (L%d)", lv)
	}
	// 3. 单字不误伤（苛 常见于 苛刻/苛求；月 是常用字）
	if isShortSensitive("苛") || isShortSensitive("月") {
		t.Error("单字 苛/月 不应误伤")
	}
}

// 回归：面附 = 面付 同音变体（08-08 用户实锤「面附」漏网）
// 允@masur346 广州发「面附」孤立首条：本地各层全漏 + AI 判 normal 1.00 → 放行留群；
// 允儿 北京再发同词仅靠上下文（重复1）命中禁言+投票。面付 已在短词表，面附 必须独立命中——
// 附=常见字（附近/附件）不能全局映射 附→付，只能精确词兜底（上們/上们 同先例）
func TestMianFuHomophone(t *testing.T) {
	// 1. 裸词必须命中短词规则（面附 = 面付 同音试探）
	for _, w := range []string{"面附", "面付"} {
		if !isShortSensitive(w) {
			t.Errorf("%s 应命中短词规则（面X 同音试探族）", w)
		}
	}
	// 2. 不触发生僻字试探（误伤防护：附/付 均为常用字，走短词表而非 L2）
	if lv, ok := rareProbeLevel("面附"); ok {
		t.Errorf("面附 不应触发生僻字试探 (L%d)", lv)
	}
	// 3. 单字不误伤（附 常见于 附近/附件/附带；付 常见于 支付/付款）
	if isShortSensitive("附") || isShortSensitive("付") {
		t.Error("单字 附/付 不应误伤")
	}
	// 4. 含 面附 的合法词不误伤（面 常见于 面积/面对/面试）
	if isShortSensitive("面积") || isShortSensitive("面试") {
		t.Error("面积/面试 不应误伤")
	}
}

// 回归：瘾大（08-08 用户实锤：栗子家族 6 马甲轮换发「瘾大」漏网）
// 5 个栗子账号靠 @handle 随机串信号（U35）被短词+上下文路径逮住，
// @xqrhpbybifn 纯字母 handle 躲过 isRandomHandle（U=0）→ 孤立首条全层漏 + AI normal 1.00 放行。
// 瘾大 是家族共享信号，必须独立命中——瘾/大 均常见字不可全局映射，精确词兜底
func TestYinDaProbe(t *testing.T) {
	// 1. 裸词必须命中短词规则（家族共享试探词）
	if !isShortSensitive("瘾大") {
		t.Error("瘾大 应命中短词规则")
	}
	// 2. 不触发生僻字试探（误伤防护：瘾/大 均为常用字，走短词表而非 L2）
	if lv, ok := rareProbeLevel("瘾大"); ok {
		t.Errorf("瘾大 不应触发生僻字试探 (L%d)", lv)
	}
	// 3. 单字不误伤（瘾 常见于 上瘾/毒瘾/瘾君子；大 是常用字）
	if isShortSensitive("瘾") || isShortSensitive("大") {
		t.Error("单字 瘾/大 不应误伤")
	}
	// 4. 规则卫生：瘾大 只进 shortSensitiveWords，不得同时出现在 knownProbeWords/fwdProbeWords
	//    （跨表同词只计一次；不同处理路径不得同词）
	if knownProbeWords["瘾大"] || fwdProbeWords["瘾大"] {
		t.Error("瘾大 不应同时出现在 knownProbeWords/fwdProbeWords（跨表重复）")
	}
	// 5. 含 瘾大 的 3 字合法短语（烟瘾大/网瘾大）不进 <3 字短词分支（handler 层按字数把关），
	//    此处仅确认 短词表语义为子串包含（由 <3 字分支独占使用，无越界）
	if lv, ok := rareProbeLevel("烟瘾大"); ok {
		t.Errorf("烟瘾大 不应触发生僻字试探 (L%d)", lv)
	}
}

// 回归：头课（08-08 用户实锤：香妃@xfmm1 深圳「头课」孤立首条漏网）
// 同账号北京被短词+上下文逮住（投票），深圳零上下文 → 本地全漏 + AI normal 1.00 放行。
// 头课 是招嫖文案「388全套--头课可约」的独立短词形，与 开课/试课/约课 同族——精确词兜底
// （注：TestTouKeProbe 为 08-07 頭珂/头珂 同名测试，本测试覆盖 头课，刻意区分）
func TestTouKeWord(t *testing.T) {
	// 1. 裸词必须命中短词规则
	if !isShortSensitive("头课") {
		t.Error("头课 应命中短词规则（课家族试探）")
	}
	// 2. 同族已覆盖词保持命中（开课/试课/约课）
	for _, w := range []string{"开课", "试课", "约课"} {
		if !isShortSensitive(w) {
			t.Errorf("%s 应命中短词规则（课家族）", w)
		}
	}
	// 3. 不触发生僻字试探（误伤防护：头/课 均常用字，走短词表而非 L2）
	if lv, ok := rareProbeLevel("头课"); ok {
		t.Errorf("头课 不应触发生僻字试探 (L%d)", lv)
	}
	// 4. 单字不误伤（头 常见于 头发/头号；课 常见于 上课/课程）
	if isShortSensitive("头") || isShortSensitive("课") {
		t.Error("单字 头/课 不应误伤")
	}
	// 5. 规则卫生：头课 不进 knownProbeWords/fwdProbeWords（跨表重复）
	if knownProbeWords["头课"] || fwdProbeWords["头课"] {
		t.Error("头课 不应同时出现在 knownProbeWords/fwdProbeWords")
	}
	// 6. 含 头课 的 4 字以上长文案（388全套--头课可约）由贝叶斯/关键词处理，不进 <3 字短词分支
	//    （handler 按字数把关；此处验证 短词表对长文案不误伤——isShortSensitive 仅被 <3 字分支调用）
	if isShortProbeText("388全套--头课可约") {
		t.Error("长文案不应进入短词/试探路径")
	}
}

// 回归：白虎（08-08 用户实锤：月光汽水🌙 深圳裸发「白虎」孤立首条漏网）
// 白虎=无毛 色情暗语；长文案「19岁反差白虎萝莉/粉嫩白虎」由 萝莉 关键词/贝叶斯拦截，
// 独立 2 字无覆盖 → AI normal 1.00 放行。白/虎 均常用字不可全局映射，精确词兜底
func TestBaiHuProbe(t *testing.T) {
	// 1. 裸词必须命中短词规则
	if !isShortSensitive("白虎") {
		t.Error("白虎 应命中短词规则（色情暗语试探）")
	}
	// 2. 不触发生僻字试探（误伤防护：白/虎 均常用字，走短词表而非 L2）
	if lv, ok := rareProbeLevel("白虎"); ok {
		t.Errorf("白虎 不应触发生僻字试探 (L%d)", lv)
	}
	// 3. 单字不误伤（白 常见于 白色/白天；虎 常见于 老虎/虎年）
	if isShortSensitive("白") || isShortSensitive("虎") {
		t.Error("单字 白/虎 不应误伤")
	}
	// 4. 规则卫生：白虎 不进 knownProbeWords/fwdProbeWords/关键词表（跨表重复）
	if knownProbeWords["白虎"] || fwdProbeWords["白虎"] {
		t.Error("白虎 不应同时出现在 knownProbeWords/fwdProbeWords")
	}
	if kw := localKeywordMatch("白虎"); kw != nil {
		t.Errorf("白虎 不应命中关键词层（走短词表，避免跨层重复计分）: %+v", kw)
	}
	// 5. 含 白虎 的复合色情词（白虎妹/白虎萝莉）仍由现有层覆盖
	if !isProbeCandidate("白虎妹") {
		t.Error("白虎妹 应判为试探（色情复合词）")
	}
}

// 回归：在X 家族试探词（08-07 用户实锤「在嘟」漏网）
// 垃圾号轮换发「在呢/在的/我在/在岗/在嘟」试探引流；正常回应词已在白名单，
// 生僻搭配（在嘟/在渡）必须进 knownProbeWords → isProbeCandidate → 首次投票/二次封禁
func TestZaoduProbeFamily(t *testing.T) {
	for _, w := range []string{"在嘟", "在渡"} {
		if !isProbeCandidate(w) {
			t.Errorf("%s 应判为试探候选词", w)
		}
		if !isShortProbeText(w) {
			t.Errorf("%s 应计入短词轮换统计", w)
		}
	}
	// 正常回应词不受影响（白名单）
	for _, w := range []string{"在呢", "在的", "我在", "在吗"} {
		if isProbeCandidate(w) {
			t.Errorf("正常回应词 %s 不应判为试探", w)
		}
	}
}

// 回归：頭珂 = 头珂（08-07 用户实锤：繁體 頭 + 珂 组合试探，与 苛月/珂悦 同族）
// 頭→头 繁简映射（1:1 无歧义）覆盖整类 頭X 变体；頭珂/头珂 精确词兜底
func TestTouKeProbe(t *testing.T) {
	// 1. 繁简归一化：頭珂 → 头珂
	if got := normalizeForDetection("頭珂"); got != "头珂" {
		t.Errorf("normalize(頭珂) = %q, want 头珂", got)
	}
	// 2. 裸词（原始/归一化两形态）都命中短词规则
	for _, w := range []string{"頭珂", "头珂"} {
		if !isShortSensitive(w) {
			t.Errorf("%s 应命中短词规则", w)
		}
	}
	// 3. 生僻字试探（L2）也能覆盖：頭 是已知变体字 → hasVariant 触发
	if lv, ok := rareProbeLevel("頭珂"); ok {
		t.Logf("頭珂 命中生僻试探 L%d（短词优先时则不经过此处）", lv)
	} else if !isShortSensitive("頭珂") {
		t.Error("頭珂 必须至少命中一层")
	}
	// 4. 误伤防护：頭 的正常用法（头条/码头）不受影响
	for _, w := range []string{"頭条", "碼頭", "头条"} {
		if isShortSensitive(normalizeForDetection(w)) {
			t.Errorf("%s 不应误伤", w)
		}
	}
}

// 回归：稳定 试探词 + 上下文守卫（08-07 用户实锤 XX05114 裸发「稳定」）
// 「稳定」是正常词，本地规则/AI 全放；垃圾号新号裸发 = 试探签名。
// 守卫：孤立首条+非回复 → 试探（禁言+投票）；带回复/有历史 → 正常（交 AI 结合上下文）
func TestWendingProbeContext(t *testing.T) {
	// 1. 稳定 判为试探候选 + 计入轮换统计
	if !isProbeCandidate("稳定") {
		t.Error("稳定 应判为试探候选词")
	}
	if !isShortProbeText("稳定") {
		t.Error("稳定 应计入短词轮换统计")
	}
	// 2. 繁体归一化：穩定 → 稳定
	if got := normalizeForDetection("穩定"); got != "稳定" {
		t.Errorf("normalize(穩定) = %q, want 稳定", got)
	}
	// 3. 守卫：孤立首条+非回复 → 不放过（走试探流程）
	if probeContextGuard("稳定", 1, false) {
		t.Error("孤立首条+非回复的 稳定 不应被守卫放行")
	}
	if probeContextGuard("在嘟", 1, false) {
		t.Error("在嘟 孤立首条不应被守卫放行")
	}
	// 4. 守卫：带回复上下文 / 有聊天历史 → 放行（正常回应，交 AI）
	if !probeContextGuard("稳定", 1, true) {
		t.Error("带回复上下文的 稳定 应被守卫放行")
	}
	if !probeContextGuard("稳定", 3, false) {
		t.Error("有聊天历史的 稳定 应被守卫放行")
	}
	// 5. 非已知试探词守卫不生效（不阻断 fwdProbeWords 等原流程）
	if probeContextGuard("洗咪", 1, false) {
		t.Error("非 knownProbeWords 的词守卫应不生效")
	}
	if probeContextGuard("随便", 1, false) {
		t.Error("普通词守卫应不生效")
	}
}

// 回归：点点 试探词 + 上下文守卫（08-11 R53 用户实锤：饭饭 (@wepcvoisf) 北京裸发「点点」
// 首条 AI normal 1.00 放行，同账号换词再发「相符交流」又放行——新号+干净昵称+@简介(U0/B10)
// R48 账号签名抓不到，走试探词层；点点 单独正常（一点点/帮我点点），靠守卫区分孤立首条）
func TestDianDianProbeContext(t *testing.T) {
	// 1. 点点 判为试探候选 + 计入轮换统计
	if !isProbeCandidate("点点") {
		t.Error("点点 应判为试探候选词")
	}
	if !isShortProbeText("点点") {
		t.Error("点点 应计入短词轮换统计")
	}
	// 2. 守卫：孤立首条+非回复 → 不放过（新号→直接封禁）
	if probeContextGuard("点点", 1, false) {
		t.Error("孤立首条+非回复的 点点 不应被守卫放行")
	}
	// 3. 守卫：带回复上下文 / 有聊天历史 → 放行（正常用法：帮我点点/一点点）
	if !probeContextGuard("点点", 1, true) {
		t.Error("带回复上下文的 点点 应被守卫放行")
	}
	if !probeContextGuard("点点", 3, false) {
		t.Error("有聊天历史的 点点 应被守卫放行")
	}
	// 4. 规则卫生：点点 只在 knownProbeWords（不进 shortSensitive/fwdProbe 防跨表重复）
	if fwdProbeWords["点点"] {
		t.Error("点点 不应同时在 fwdProbeWords（跨表重复）")
	}
}

// 回归：简介拉取门控（08-07 性能评估后加：getChat ~0.8s，只在高价值场景同步拉取）
func TestBioFetchWorthIt(t *testing.T) {
	cases := []struct {
		text      string
		histLen   int
		uScore    int
		repeat    int
		isForward bool
		wantFetch bool
	}{
		{"在嘟", 1, 0, 0, false, true},                  // 超短+新用户 → 拉
		{"稳定", 1, 0, 0, false, true},                  // 新用户 → 拉
		{"早上好", 1, 0, 0, false, true},                 // 新用户 → 拉
		{"今天天气不错，适合出去走走有人一起吗", 5, 0, 0, false, false}, // 存量用户+长消息+昵称干净 → 不拉
		{"今天天气不错，适合出去走走有人一起吗", 5, 35, 0, false, true}, // 存量用户但昵称可疑 → 拉
		{"好", 5, 0, 0, false, true},                   // 存量用户+超短 → 拉
		{"今天天气不错，适合出去走走有人一起吗", 5, 0, 1, false, true},  // 重复发送 → 拉
		{"今天天气不错，适合出去走走有人一起吗", 5, 0, 0, true, true},   // 转发 → 拉
	}
	for _, c := range cases {
		got := bioFetchWorthIt(c.text, c.histLen, c.uScore, c.repeat, c.isForward)
		if got != c.wantFetch {
			t.Errorf("bioFetchWorthIt(%q, hist=%d, U=%d, rep=%d, fwd=%v) = %v, want %v",
				c.text, c.histLen, c.uScore, c.repeat, c.isForward, got, c.wantFetch)
		}
	}
}

// 回归：规则卫生（08-07 用户要求：避免规则重复/重复检测）——
// ①跨表同词不重复计分（空降 曾 30+30=60）；②最长词优先去重（可约 不再叠加 约；
// 极品甜妹 不再叠加 甜妹/妹）；③去重后真实招嫖简介仍上实锤档
func TestRuleHygieneNoDoubleCount(t *testing.T) {
	// 1. usernameScore 同层不重复计分（精确断言）
	cases := []struct {
		name string
		want int
	}{
		{"空降", 30},        // 曾 60（双表重复）
		{"可约", 35},        // 曾 50（约15+可约35）
		{"极品甜妹", 30},      // 曾 65（妹+甜妹+极品甜妹）
		{"极品大蜜形", 20},     // 曾 35（大蜜+蜜形 重叠）
		{"学生妹", 35},       // 曾 45（妹 叠加）
		{"口暴 69 蛇纹", 100}, // 无子串重叠 → 45+30+40=115 封顶 100
	}
	for _, c := range cases {
		s, _ := usernameScore(c.name)
		if s != c.want {
			t.Errorf("U(%q) = %d, want %d", c.name, s, c.want)
		}
	}
	// 2. bioScore 去重后真实招嫖简介仍 ≥75（实锤档）
	for _, bio := range []string{"福利姬 写真 私聊", "极品甜妹 看主页有惊喜", "甜妹 私聊 加我 t.me/xxx"} {
		if s, _ := bioScore(bio); s < 75 {
			t.Errorf("bioScore(%q) = %d, want >=75（去重后实锤档不能掉）", bio, s)
		}
	}
	// 3. 正常职业简介不受去重影响（仍 < 50）
	for _, bio := range []string{"外贸接单 欢迎合作 微信联系", "健身教练 私教课程 电话12345678901", "摄影爱好者 约拍写真 联系"} {
		if s, _ := bioScore(bio); s >= 50 {
			t.Errorf("bioScore(%q) = %d, want <50（正常职业简介不误伤）", bio, s)
		}
	}
	// 4. dedupLongestWords 单元：长词覆盖子串
	got := dedupLongestWords([]scoredWord{
		{w: "妹", s: 10, label: "x"}, {w: "极品甜妹", s: 30, label: "y"}, {w: "甜妹", s: 25, label: "z"},
	})
	if len(got) != 1 || got[0].w != "极品甜妹" {
		t.Errorf("dedupLongestWords 应只剩 极品甜妹: %+v", got)
	}
}

// 回归：08-07 实锤漏网文案「极品甜妹 xiong大会叫」——三层本地拦截必须命中，不依赖 AI/贝叶斯/指纹
func TestXiongDaSpamVariant(t *testing.T) {
	const leak = "极品甜妹 xiong大会叫"
	// 1. AC 关键词直拦（≥0.85 → 封禁档）
	kw := localKeywordMatch(leak)
	if kw == nil || kw.Confidence < 0.85 {
		t.Fatalf("极品甜妹 xiong大会叫 应命中关键词≥0.85: %+v", kw)
	}
	// 2. contentScore 命中招嫖词
	cScore, _, _ := contentScore(leak, nil, 0, false)
	if cScore < 60 {
		t.Errorf("contentScore 应≥60: %d", cScore)
	}
	// 3. 招嫖人设昵称评分（极品大蜜形 = 实锤账号昵称）
	uScore, _ := usernameScore("极品大蜜形")
	if uScore < 20 {
		t.Errorf("极品大蜜形 昵称评分应≥20: %d", uScore)
	}
}

// 回归：08-11 R52 实锤漏网文案「微胖乃大/微 胖 乃 大」——乃大=奶大同音变体，关键词层必须命中
// （nai大 拼音早有，中文 奶大/谐音 乃大 曾全漏 → AI normal 1.00 放行留群）
func TestNaiDaHomophoneVariant(t *testing.T) {
	for _, leak := range []string{"微胖乃大", "乃大", "奶大", "微胖奶大"} {
		kw := localKeywordMatch(leak)
		if kw == nil || kw.Confidence < 0.85 {
			t.Errorf("%q 应命中 AC关键词≥0.85: %+v", leak, kw)
		}
	}
	// 空格混淆变体：handler 先 normalizeForDetection 再走关键词（与线上一致），归一化后同命中
	kw := localKeywordMatch(normalizeForDetection("微 胖 乃 大"))
	if kw == nil || kw.Confidence < 0.85 {
		t.Errorf("归一化后的 微 胖 乃 大 应命中关键词≥0.85: %+v", kw)
	}
	if normalizeForDetection("微 胖 乃 大") != "微胖乃大" {
		t.Errorf("空格混淆应归一化为 微胖乃大: %q", normalizeForDetection("微 胖 乃 大"))
	}
	// contentScore 微胖 弱信号（家族身材人设词，仅 +10 档，不触发任何直拦/可疑档）
	cScore, reasons, _ := contentScore("微胖", nil, 0, false)
	hasWeiPang := false
	for _, r := range reasons {
		if strings.Contains(r, "微胖") {
			hasWeiPang = true
		}
	}
	if !hasWeiPang || cScore != 10 {
		t.Errorf("contentScore(微胖) 应仅 +10 弱信号: %d %v", cScore, reasons)
	}
	if c, _, _ := contentScore("运动健身", nil, 0, false); c != 0 {
		t.Errorf("无微胖的普通身材闲聊 contentScore 应为 0: %d", c)
	}
}

// 回归：08-11 R54 实锤漏网文案「校服短裙掀开屁眼也想被你干」——小果酱(@gentle04104404)
// 北京首条被 AI 判 normal 1.00 放行留群（新号+U0+B15 t.me链接 R48 签名抓不到；mimo-v2.5
// 调用失败切备胎 deepseek 仍判 normal 1.00）。屁眼/小穴 = 直白性器官词（母狗/约炮 同档），
// 关键词层必须命中；校服短裙掀开X想被你干 家族由器官词锚定（词汇会变、器官词稳定）。
func TestPiYanXiaoXueExplicitPorn(t *testing.T) {
	// 1. 实锤文案精确命中（≥0.85 直封档）
	kw := localKeywordMatch("校服短裙掀开屁眼也想被你干")
	if kw == nil || kw.Confidence < 0.85 {
		t.Fatalf("实锤文案应命中 AC关键词≥0.85: %+v", kw)
	}
	if kw.Category != "porn" {
		t.Errorf("应判 porn 类别: %+v", kw)
	}
	// 2. 同族变体：换器官词/换句式仍命中（小穴 变体 + 裸 屁眼 短词）
	for _, leak := range []string{"校服短裙掀开小穴也想被你干", "屁眼", "小穴", "校服短裙掀开，屁眼也想被你干"} {
		kw := localKeywordMatch(leak)
		if kw == nil || kw.Confidence < 0.85 {
			t.Errorf("%q 应命中 AC关键词≥0.85: %+v", leak, kw)
		}
	}
	// 3. 防误伤：正常用法不触发（掀开锅盖/穿短裙/校服 均正常闲聊）
	for _, ok := range []string{"把锅盖掀开看看", "今天穿了条短裙", "我们校服太短了", "干活干杯干练", "操场跑步"} {
		if kw := localKeywordMatch(ok); kw != nil && kw.Confidence >= 0.85 {
			t.Errorf("%q 不应被 R54 直封: %+v", ok, kw)
		}
	}
	// 4. 规则卫生：屁眼/小穴 只进 keyword_patterns，不进 shortSensitive/fwdProbe/knownProbe（跨表 ∅）
	for _, w := range []string{"屁眼", "小穴"} {
		for _, probe := range currentWordlists().shortSensitive {
			if probe == w {
				t.Errorf("%q 不应出现在 shortSensitiveWords（跨表重复）", w)
			}
		}
	}
}

// 回归：全部方块/圆形 CJK emoji 映射正确（Unicode 语义 → 汉字）
func TestEmojiCJKMapComplete(t *testing.T) {
	cases := map[rune]rune{
		'🈚': '无', '🈯': '指', '🈲': '禁', '🈳': '空', '🈴': '合',
		'🈵': '满', '🈶': '有', '🈷': '月', '🈸': '申', '🈹': '割',
		'🈺': '营', '🉐': '得', '🉑': '可',
		// 09-23 R90：🚪=门（8832792319「现在柯尚🚪」漏判）
		'🚪': '门',
	}
	for emoji, want := range cases {
		if got := normalizeForDetection(string(emoji)); got != string(want) {
			t.Errorf("normalize(%c) = %q, want %q", emoji, got, want)
		}
	}
}

// R22：插字变体（Symbol 类分隔符）兜底——normalizeForDetection 剥不掉的 +/数字/¥/①/=
func TestCollapseCJKText(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"兼+职", "兼职"},
		{"兼1职", "兼职"},
		{"兼¥职", "兼职"},
		{"兼①职", "兼职"},
		{"兼=职", "兼职"},
		{"洗+米", "洗米"},
		{"好+做", "好做"},
		{"在+岗", "在岗"},
		// 不满足「CJK 夹 CJK」的不动
		{"3D打印", "3D打印"},
		{"深圳1号", "深圳号"}, // 3 字，不触发 <3 字兜底（见 TestCollapseProbeGuard）
		{"17·p·m.ax", "17·p·m.ax"},
		{"兼职", "兼职"}, // 无插字不变
	}
	for _, c := range cases {
		if got := collapseCJKText(c.in); got != c.want {
			t.Errorf("collapseCJKText(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// R22：插字变体必须命中短词试探兜底条件（剥离后 ≤2 字 且 isProbeCandidate）
func TestCollapseProbeGuard(t *testing.T) {
	probe := func(text string) bool {
		pt := collapseCJKText(text)
		return pt != text && len([]rune(pt)) < 3 && isProbeCandidate(pt)
	}
	for _, v := range []string{"兼+职", "兼1职", "兼¥职", "兼①职", "兼=职", "洗+米", "好+做", "在+岗"} {
		if !probe(v) {
			t.Errorf("插字变体 %q 应命中短词试探兜底", v)
		}
	}
	// 3 字以上剥离结果（深圳1号→深圳号）与 非试探词 不触发
	for _, v := range []string{"深圳1号", "我+你", "学+习", "可+以"} {
		if probe(v) {
			t.Errorf("%q 不应触发插字试探兜底", v)
		}
	}
}

// R49：变体先删信号——零宽/罕见异体谐音字 → 变体；圈号数字只归一化，不单独触发删除。
func TestIsVariantEvasion(t *testing.T) {
	variants := []string{
		"偭復仩",      // 罕见变体字
		"兼\u200b职", // 零宽
		"可上菛",      // 异体 菛（门变体）
	}
	for _, v := range variants {
		if !isVariantEvasion(v) {
			t.Errorf("%q 应判为变体消息", v)
		}
	}
	normals := []string{
		"今天天气不错，出去走走", // 正常标点
		"開課了 大家快來",    // 正常繁体（台湾群正常用法，不删）
		"气质少妇一388诠套",  // 已归一化的数字（无圈号）
		"兼职学妹 网课",     // 常用字
		"我们一起去吃饭吧",
	}
	for _, v := range normals {
		if isVariantEvasion(v) {
			t.Errorf("%q 不应判为变体消息", v)
		}
	}
	for _, v := range []string{"①②③随便选", "气质少妇一③⑧⑧诠套"} {
		if isVariantEvasion(v) {
			t.Errorf("圈号数字本身不应触发先删除: %q", v)
		}
	}
}

// R51：数字混淆归一化——财务大写数字/字母 o 代 0 折叠为标准形态，正常文本不受影响
func TestNumeralObfuscationNormalize(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"壹日2oo0", "一日2000"}, // 壹→一 + o→0（邻接数字）
		{"1天壹OoO", "1天1000"}, // 壹OoO：壹→一→一OoO→一000→1000
		{"壹OoO", "1000"},     // 壹 充当首位 1
		{"充电宝投放每日壹万看竹叶", "充电宝投放每日一万看竹叶"}, // 壹→一
		{"充电宝招人一兲壹萬看蒹介", "充电宝招人一天一万看蒹介"}, // 兲→天 萬→万
		{"充電寶投放每日壹万看竹叶", "充电宝投放每日一万看竹叶"}, // 電→电
		{"2OO0", "2000"}, // 大写 O 同样处理
		{"一000", "1000"}, // 一+数字→1
		// 正常文本不受影响
		{"good good study", "good good study"},
		{"look at this", "look at this"},
		{"OOO 公司", "OOO 公司"}, // O 非 CJK，空格保留（既有行为），OOO 不受影响
		{"每天3000步", "每天3000步"},
		{"一天2000", "一天2000"},
		{"我们队伍 五十人", "我们队伍五十人"}, // 空格剥离（既有行为），伍/肆/拾 不映射
		{"放肆 拾起 陆家嘴", "放肆拾起陆家嘴"},
	}
	for _, c := range cases {
		got := normalizeForDetection(c.in)
		if got != c.want {
			t.Errorf("normalizeForDetection(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// R51：数字混淆变体信号——财务大写数字/数字夹 o → 有；正常繁体/纯英文词 → 无
func TestHasNumeralEvasion(t *testing.T) {
	evades := []string{
		"壹日2oo0",
		"1天壹OoO",
		"壹OoO",
		"贰ooo",
		"充电宝招人一兲壹萬看蒹介",
		"价格2oo0",
	}
	for _, v := range evades {
		if !hasNumeralEvasion(v) {
			t.Errorf("%q 应判为数字混淆规避", v)
		}
	}
	normals := []string{
		"good good study", // 纯英文词
		"OOO 公司",          // 无数字邻接
		"充電寶投放每日一萬看竹叶",    // 正常繁体（萬/電 不构成规避信号）
		"今天天气不错",
		"每天3000步",
		"我们队伍 放肆 拾起",
	}
	for _, v := range normals {
		if hasNumeralEvasion(v) {
			t.Errorf("%q 不应判为数字混淆规避", v)
		}
	}
}

// R51：数字混淆日入金额 = 归一化后日入金额结构 + 混淆信号 → 实锤（正则层面）
// 注意：本正则单独出现不触发任何判定——handler R51 直封要求叠加 hasNumeralEvasion
// 混淆信号（壹/贰/兲/o代0）；「每天3000步」等正常计数虽命中结构但无混淆信号，不会误伤。
func TestObfuscatedIncomeRe(t *testing.T) {
	hits := []string{
		"一日2000",
		"1天1000",
		"每日一万",
		"一天3千",
		"每天8000",
	}
	for _, v := range hits {
		if !obfuscatedIncomeRe.MatchString(v) {
			t.Errorf("%q 应命中日入金额结构", v)
		}
	}
	misses := []string{
		"一日三餐", // 无数字
		"今天天气不错",
		"1000元一天", // 金额在前的正常句式
		"日入3000",  // 日入 已是独立关键词（0.90），不走本结构
	}
	for _, v := range misses {
		if obfuscatedIncomeRe.MatchString(v) {
			t.Errorf("%q 不应命中日入金额结构", v)
		}
	}
	// 实锤文案全链路：混淆归一化后命中结构
	for _, v := range []string{"壹日2oo0", "1天壹OoO", "每日壹万"} {
		if !obfuscatedIncomeRe.MatchString(normalizeForDetection(v)) {
			t.Errorf("归一化后 %q 应命中日入金额结构", v)
		}
	}
}
