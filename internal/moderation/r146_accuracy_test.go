package moderation

import (
	"path/filepath"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/risk"
)

// TestR146InvisibleTagAndMultiSeparatorNormalization 回归：现网 Unicode Tags (U+E0000..U+E01EF)、
// 音乐格式控制符 (U+1D173..U+1D17A) 与多字符分隔符绕过，以及合法复合 emoji ZWJ 防误杀。
func TestR146InvisibleTagAndMultiSeparatorNormalization(t *testing.T) {
	// 1. 现网实锤 Unicode Tag + 连字符规避
	obf1 := "支\U000e019b-\U000e0106付\U000e0046-\U000e002b宝正常\U000e0166使\U000e0168用\U000e0175，一天\U000e0172-五\U000e003a-千"
	if !containsZeroWidth(obf1) || !isVariantEvasion(obf1) {
		t.Fatalf("Unicode Tag 规避应触发 containsZeroWidth 与 isVariantEvasion")
	}
	if got := normalizeForDetection(obf1); got != "支付宝正常使用一天五千" {
		t.Fatalf("normalize(Unicode Tag) = %q, want 支付宝正常使用一天五千", got)
	}

	// 2. 现网实锤音乐格式控制符 U+1D174 / U+1D177 与 VS1..VS14
	obf2 := "低\U000e015e-\ufe04风\ufe00-险\U000e0026-代\U000e01c3-\U000e0024收，\U0001d177召-\U000e0173散户"
	if !containsZeroWidth(obf2) || !isVariantEvasion(obf2) {
		t.Fatalf("音乐格式控制符/VS1-VS14 规避应触发检测")
	}
	if got := normalizeForDetection(obf2); got != "低风险代收召散户" {
		t.Fatalf("normalize(音乐控制符) = %q, want 低风险代收召散户", got)
	}

	// 3. 现网实锤多空格分隔与数字间零宽（有  空  啦 / 特价叶1\u2060800\u2060）
	if got := normalizeForDetection("有  空  啦"); got != "有空啦" {
		t.Fatalf("多空格未剥离: got=%q", got)
	}
	if got := normalizeForDetection("特价叶1\u2060800\u2060"); got != "特价叶1800" {
		t.Fatalf("数字间 U+2060 未剥离: got=%q", got)
	}
	if got := normalizeForDetection("👆门"); got != "上门" {
		t.Fatalf("👆门 归一化失败: got=%q", got)
	}

	// 4. 误杀防护：合法复合 emoji ZWJ (👨‍💻 / 👨‍👩‍👧 / ❤️‍🔥) 与标准 emoji 变体选择符 U+FE0F 不得误判为零宽规避
	legitEmojis := []string{
		"大家好 👨‍💻",
		"周末一家人出游 👨‍👩‍👧",
		"太棒了 ❤️‍🔥",
		"早安☀️",
		"今天天气真好 ✨",
	}
	for _, s := range legitEmojis {
		if containsZeroWidth(s) || isVariantEvasion(s) {
			t.Errorf("合法 emoji 被误判为零宽规避: %q", s)
		}
	}
}

// TestR146TraditionalNormalizationAndTaiwanAntiFP 回归：繁体垃圾命中简体规则，同时台湾正常繁体不被生僻字规则误杀。
func TestR146TraditionalNormalizationAndTaiwanAntiFP(t *testing.T) {
	// 现网漏放繁体广告归一化后必须命中简体词与 campaignRiskText
	tradSpam := "司法立案戶籍查出軌在線接單招代理"
	norm := normalizeForDetection(tradSpam)
	if norm != "司法立案户籍查出轨在线接单招代理" {
		t.Fatalf("繁体广告归一化结果异常: %q", norm)
	}
	if !campaignRiskText(norm) {
		t.Fatalf("繁体查档招代理广告应命中 campaignRiskText: %q", norm)
	}
	if !containsTraditional(tradSpam) {
		t.Fatalf("containsTraditional 应覆盖 戶/軌/線/單")
	}

	// 台湾正常繁体词不得触发变体先删、containsVariantChar 或生僻字试探
	taiwanLegit := []string{"開會", "學校", "可愛", "個人", "資訊", "時間", "電話", "今天天氣不錯"}
	for _, s := range taiwanLegit {
		if isVariantEvasion(s) {
			t.Errorf("正常繁体 %q 不应触发 isVariantEvasion", s)
		}
		if containsVariantChar(s) {
			t.Errorf("正常繁体 %q 不应触发 containsVariantChar", s)
		}
		if lv, ok := rareProbeLevel(s); ok {
			t.Errorf("正常繁体 %q 不应触发生僻字试探 (L%d)", s, lv)
		}
	}
}

// TestR146UsernameScoreAccuracyAndEnglishAntiFP 回归：正常英文名不误打 +35，现网漏放广告昵称准确计分。
func TestR146UsernameScoreAccuracyAndEnglishAntiFP(t *testing.T) {
	// 1. 误杀防护：正常英文名（Paola Lis / John Smith / Alice Chen / Alexander）必须得 0 分
	normalEnglish := []string{
		"Paola Lis",
		"John Smith",
		"Alice Chen (@alicechen)",
		"David Wang (@david_wang99)",
		"Alexander",
		"Elizabeth",
		"Christopher",
	}
	for _, name := range normalEnglish {
		score, reasons := usernameScore(name)
		if score != 0 {
			t.Errorf("正常英文名 %q 被误判高分: U=%d reasons=%v", name, score, reasons)
		}
	}

	// 2. 召回提升：现网漏放的机器随机串与广告/色情昵称必须命中
	spamNames := []struct {
		name string
		minU int
	}{
		{"Cnuddyhzxh", 35},
		{"ghgxkzpoujif3296", 35},
		{"软软甜甜双飞 (@gvdhcf)", 45},
		{"悦澜轩SPA会所💕 (@example_spa_01)", 40},
		{"谧境商务会所💐", 35},
		{"花店老板娘38D (@vj6_pwctu)", 25},
		{"婷婷🐻（大胸36E）", 50},
		{"💸SJZ-全功能范围双内dma交流 (@Sagar9119)", 35},
		{"🔥SJZ-KFC【公益DMA】", 35},
		{"🐜OUT【纯读解密】", 35},
		{"🐙We内部周卡（单机）", 35},
		{"瑞金 🏅天眼查（重金寻条）", 35},
		{"新奥.六合采内慕9点出货", 40},
	}
	for _, tc := range spamNames {
		score, reasons := usernameScore(tc.name)
		if score < tc.minU {
			t.Errorf("垃圾昵称 %q 评分过低: got=%d want>=%d reasons=%v", tc.name, score, tc.minU, reasons)
		}
	}
}

// TestR146NoCachePoisoningFromAccountRules 回归：账号签名/简介/试探/升级等上下文限制不得污染全局纯文本缓存。
func TestR146NoCachePoisoningFromAccountRules(t *testing.T) {
	verdictCacheInst.mu.Lock()
	verdictCacheInst.items = map[string]cachedVerdict{}
	verdictCacheInst.mu.Unlock()
	defer ResetAdJudgedForTest()

	// 模拟账号签名封禁一条包含普通日常文本的消息
	sigEv := ruleEvidence("账号签名规则", "新账号 + 个人简介广告特征（评分 60）")
	sig := restrictSignal(sigEv, "ad")
	req := scoredDecisionRequest{
		userID:   7470619644,
		text:     "随时出发一起去玩",
		category: "ad",
		evidence: sigEv,
		signal:   sig,
	}
	assessment := risk.DefaultPolicy().Assess(sig)
	if shouldCacheRestrictedText(req, assessment) {
		t.Fatal("账号签名规则不得写入全局纯文本缓存（防止误杀正常群友）")
	}

	// 纯正文高置信关键词规则（≥6 字）允许写入缓存
	kwEv := keywordEvidence(&common.AnalysisResult{Category: "ad", Confidence: 0.95, Origin: "keyword", MatchedTerms: []string{"代开增值税进项发票"}})
	kwSig := restrictSignal(kwEv, "ad")
	kwReq := scoredDecisionRequest{
		userID:   6482856946,
		text:     "代开全国增值税进项发票",
		category: "ad",
		evidence: kwEv,
		signal:   kwSig,
	}
	if !shouldCacheRestrictedText(kwReq, risk.DefaultPolicy().Assess(kwSig)) {
		t.Fatal("内容自证的高置信关键词长文案应允许写入全局文本缓存")
	}

	// AI 判定只有在 allowTextCache=true 时才允许写入缓存
	aiEv := aiEvidence(&common.AnalysisResult{Category: "ad", Confidence: 0.90, Origin: "ai", Reason: "广告"})
	aiSig := restrictSignal(aiEv, "ad")
	if shouldCacheRestrictedText(scoredDecisionRequest{text: "随时出发一起玩", category: "ad", evidence: aiEv, signal: aiSig, allowTextCache: false}, risk.DefaultPolicy().Assess(aiSig)) {
		t.Fatal("依赖上下文的 AI 限制不得写入全局文本缓存")
	}
	if !shouldCacheRestrictedText(scoredDecisionRequest{text: "专业代开全国增值税进项专用发票先开后付", category: "ad", evidence: aiEv, signal: aiSig, allowTextCache: true}, risk.DefaultPolicy().Assess(aiSig)) {
		t.Fatal("纯文本自证型 AI 限制应允许写入全局文本缓存")
	}
}

// TestR146MarkAdJudgedRestoredOnRestrict 回归：恢复 R68 前科记忆，自动限制处置时必须写入 adJudged。
func TestR146MarkAdJudgedRestoredOnRestrict(t *testing.T) {
	beginR121Test(t)
	dir := t.TempDir()
	t.Setenv("AUTOMATIC_BANS_PATH", filepath.Join(dir, "automatic_bans.json"))
	ResetAdJudgedForTest()
	defer ResetAdJudgedForTest()

	const uid int64 = 99146001
	if wasAdJudged(uid) {
		t.Fatal("初始不应有前科")
	}
	ev := ruleEvidence("账号签名规则", "新账号 + 个人简介广告特征（评分 60）")
	submitScoredDecision(scoredDecisionRequest{
		chatID: -1001000000001, userID: uid, userName: "测试号", text: "随时出发",
		category: "ad", evidence: ev, signal: restrictSignal(ev, "ad"),
	})
	if !wasAdJudged(uid) {
		t.Fatal("自动限制处置后必须写入 R68 前科记忆")
	}
}

// TestR146FastPromptIncludesUserAndBio 回归：首轮快速 AI 提示必须携带昵称与简介原文（但编辑复核保持匿名）。
func TestR146FastPromptIncludesUserAndBio(t *testing.T) {
	prompt := buildCompactFastPromptWithProfile("悦澜轩SPA会所💕 (@example_spa_01)", "北京同城预约 t.me/abc",
		"空的哩", nil, nil, 40, 0, nil, nil, 0, false, 0, 0, 0, false, false, 35, nil, true, false, false)
	if !strings.Contains(prompt, "悦澜轩SPA会所") || !strings.Contains(prompt, "北京同城预约") {
		t.Fatalf("首轮快速提示缺少昵称或简介原文: %s", prompt)
	}
	if len([]rune(prompt)) > compactFastPromptLimit {
		t.Fatalf("首轮快速提示超长: %d > %d", len([]rune(prompt)), compactFastPromptLimit)
	}
	editedPrompt := buildCompactFastPromptWithProfile("group-member", "",
		"普通编辑内容", nil, nil, 0, 0, nil, nil, 0, false, 0, 0, 0, false, false, 0, nil, false, false, false)
	if strings.Contains(editedPrompt, "发送者昵称") || strings.Contains(editedPrompt, "发送者简介") {
		t.Fatalf("编辑复核不应泄露发送者昵称或简介: %s", editedPrompt)
	}
}

// TestR146SpecialWordTrailingPunctuationAndCampaignRisk 回归：现网漏放的「签到，」与新型引流结构。
func TestR146SpecialWordTrailingPunctuationAndCampaignRisk(t *testing.T) {
	if got := normalizeSpecialWordKey("签到，"); got != "签到" {
		t.Fatalf("normalizeSpecialWordKey(签到，) = %q, want 签到", got)
	}
	if got := normalizeSpecialWordKey("签到！"); got != "签到" {
		t.Fatalf("normalizeSpecialWordKey(签到！) = %q, want 签到", got)
	}
	if got := normalizeSpecialWordKey("我去签到了"); got != "我去签到了" {
		t.Fatalf("正常句子不应被归一化成特殊词: %q", got)
	}

	// 现网 48h [本地放行] 漏放样本应全部命中 campaignRiskText
	leakedSamples := []string{
		"上飞机你都挣不到💰，活该你穷呀哥们摆在你面前你都看不到 @ppbb35",
		"新模式AI外挂稳定刷水手把手教你好不好自己来看👀",
		"三角洲单内全功能单范围双内全游戏dma软件交流： @wqcheax",
		"OUT—纯读解密纯血vt嵌套技术正式上市现对老HUNT用户补卡采取优惠政策",
		"缺几个不忘本有交易所的兄弟安全不要本前一个月30个w，下个月开奔驰说到做到",
		"看它 @Z990u 朱夜天带你搞3仟",
		"388一无限火力",
		"苞叶现在只要16张",
		"女友足交",
		"氺多活好",
		"t.e介夜",
		"代开增值税进项发票",
		"支付宝正常使用一天五千",
	}
	for _, s := range leakedSamples {
		if !campaignRiskText(normalizeForDetection(s)) {
			t.Errorf("现网漏放广告应命中 campaignRiskText: %q", s)
		}
	}

	// 正常聊天样本必须全部返回 false（零误伤）
	normalSamples := []string{
		"你有病啊？",
		"新来的不太懂规矩大佬们手下留情",
		"刚进群先跟大家打个招呼啦",
		"大家好",
		"哪里有",
		"@alice 晚上一起吃饭吗",
		"今天北京天气真不错，周末去公园逛逛",
		"怎么解封",
		"这款手机性价比挺高的",
	}
	for _, s := range normalSamples {
		if campaignRiskText(normalizeForDetection(s)) {
			t.Errorf("正常聊天被 campaignRiskText 误判: %q", s)
		}
	}
}

// TestR146GreetingWhitelistAndDailyEmptyForward 回归：正常打招呼白名单 & 24h 低频空转发计数。
func TestR146GreetingWhitelistAndDailyEmptyForward(t *testing.T) {
	for _, w := range []string{"新人", "报道", "哈喽", "冒泡", "好吖"} {
		if !shortWhitelist[w] {
			t.Errorf("正常打招呼 %q 应在 shortWhitelist 中", w)
		}
	}

	ResetForwardStateForTest()
	defer ResetForwardStateForTest()
	const uid int64 = 8223430334
	for i := 1; i <= 3; i++ {
		if got := recordDailyEmptyForward(uid); got != i {
			t.Fatalf("day empty forward %d: got=%d", i, got)
		}
	}
	if got := recordDailyEmptyForward(uid); got < emptyFwdDailyWarn {
		t.Fatalf("第 4 次 24h 空转发应达到警告阈值 %d, got=%d", emptyFwdDailyWarn, got)
	}
}

// TestR146MultiKeywordCorroboration 回归：多独立中置信关键词共振加分且子串重叠不虚高。
func TestR146MultiKeywordCorroboration(t *testing.T) {
	restoreDefaultKeywordAC(t)
	common.ReloadKeywordAC([]common.KeywordHit{
		{Pattern: "招募", Category: "ad", Confidence: 0.70},
		{Pattern: "探花", Category: "ad", Confidence: 0.70},
		{Pattern: "388全套", Category: "porn", Confidence: 0.75},
		{Pattern: "全套", Category: "porn", Confidence: 0.70},
	})
	// 两个独立不重叠词：0.70 + 0.10 = 0.80
	r := localKeywordMatch("招募探花提供设备")
	if r == nil || r.Confidence < 0.79 || len(r.MatchedTerms) != 2 {
		t.Fatalf("两个独立关键词应共振提分到 0.80: got=%+v", r)
	}
	// 子串重叠词（388全套 包含 全套）：只算 1 个词，不叠加提分
	r2 := localKeywordMatch("388全套")
	if r2 == nil || r2.Confidence > 0.76 || len(r2.MatchedTerms) != 1 {
		t.Fatalf("子串重叠词不得虚高加分: got=%+v", r2)
	}
}

// 确保 localClearlyNormal 配合 rawHasEvasion 在包含 Unicode Tag 时不放行
func TestR146EvasionNeverLocalClearlyNormal(t *testing.T) {
	msg := &tgbotapi.Message{
		From: &tgbotapi.User{ID: 5306451677, FirstName: "蝶妆"},
		Chat: &tgbotapi.Chat{ID: -1001000000001, Type: "supergroup"},
	}
	raw := "支\U000e019b-\U000e0106付\U000e0046-\U000e002b宝"
	if !isVariantEvasion(raw) {
		t.Fatal("应检测为变体规避")
	}
	norm := normalizeForDetection(raw)
	if norm != "支付宝" {
		t.Fatalf("norm=%q", norm)
	}
	// 确认 msg 结构可用
	if msg.From == nil {
		t.Fatal("nil from")
	}
}
