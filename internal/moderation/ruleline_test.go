package moderation

import (
	"strings"
	"testing"

	"tg-go-bot/internal/common"
)

// ═══ 规则线：检测链路端到端判定测试（08-07 三线整理） ═══
//
// 每条真实样本断言其在所属检测层的判定结果（不依赖网络/AI）：
//   L0 归一化层 → L1 关键词/转发层 → L2 短词/试探/变体层 →
//   L3 联合评分层 → L4 贝叶斯层 → L5 简介层。
//
// 目的：任何漏网案例进入时，先在此登记样本 + 期望动作，再补规则——
// 规则线回归护栏（与 TestRuleHygieneNoDoubleCount 互补：那个管计分卫生，这个管动作映射）。

// ── L1 关键词层：AC 自动机直拦（≥0.85 = 封禁档） ──

func TestRuleLineKeywordBan(t *testing.T) {
	cases := []struct {
		text     string
		minConf  float64
		category string
	}{
		{"极品甜妹 xiong大会叫", 0.85, "porn"},  // 08-07 实锤：五层修复核心样本
		{"兼职刷单 日结 一单一结", 0.90, "ad"},     // 刷单诈骗
		{"出售TG号 接码 卡商", 0.90, "ad"},      // 卖号
		{"免.税集.团7.折出水.果..机", 0.85, "ad"}, // 归一化后命中（R1）
		{"本群停用 想要的资源进新群", 0.90, "ad"},    // 群迁移引流
		{"凎就完了", 0.85, "porn"},           // 谐音变体（凎=干）
		{"约炮 裸聊 同城", 0.85, "porn"},
		{"xiong大 会叫 私聊", 0.85, "porn"}, // 拼音代字
		{"可任意姿势", 0.90, "porn"},        // 08-09 R43 实锤：北京首条被 AI 放行留群
		{"姿势任选", 0.85, "porn"},
		{"任选姿势", 0.85, "porn"},
		{"体位任选", 0.85, "porn"},
		{"任意体位", 0.85, "porn"},
		{"大一外出", 0.88, "porn"}, // 08-09 R44 实锤：学生妹外出服务话术首条被 AI 放行
		{"学生妹外出", 0.90, "porn"},
		{"学妹外出", 0.85, "porn"},
		{"学妹上门", 0.85, "porn"},
		{"青涩学妹", 0.85, "porn"},
		{"无定不催", 0.85, "porn"},
		{"气质少妇一③⑧⑧诠套", 0.85, "porn"}, // R45：少妇人设+圈号价格1388+全套谐音
		{"少妇上门", 0.85, "porn"},
		{"少妇可约", 0.85, "porn"},
		{"风韵少妇上门", 0.85, "porn"},
		{"不催钟有服务可上们面附", 0.85, "porn"}, // R46：服务承诺+上门谐音+面付谐音长文案
		{"可上们", 0.85, "porn"},
		{"不催钟", 0.90, "porn"},
		{"催钟吗", 0.85, "porn"},
		{"风里雨里崽崽等你可", 0.85, "porn"}, // R47：人设+等你 引流 slogan（🉑→可 归一化）
		{"崽崽等你", 0.85, "porn"},
	}
	for _, c := range cases {
		kw := localKeywordMatch(normalizeForDetection(c.text))
		if kw == nil {
			t.Errorf("[%s] 应命中关键词, got nil", c.text)
			continue
		}
		if kw.Confidence < c.minConf {
			t.Errorf("[%s] 置信度 %.2f < %.2f", c.text, kw.Confidence, c.minConf)
		}
		if kw.Category != c.category {
			t.Errorf("[%s] 类别 %s != %s", c.text, kw.Category, c.category)
		}
	}
}

// 关键词层不该误伤的正常文本
func TestRuleLineKeywordNoFalsePositive(t *testing.T) {
	cases := []string{
		"今天天气不错，出去走走",
		"有没有一起打游戏的",
		"周末聚餐求推荐",
		"老板让我加班到九点",
		"外汇和股票哪个风险大",
		"给大家分享一个学习资料",
		"瑜伽姿势对身体好",    // 姿势 单独不收录（R43 卫生：只收组合）
		"拍照摆姿势都行",     // 姿势 单独不收录
		"跑步姿势要注意节奏",   // 姿势 单独不收录
		"大四外出实习要注意安全", // 大四外出 与实习撞车 → 仅联合评分档（0.82<直封线）
		"这学期学生外出活动多",  // 学生外出 仅联合评分档
		"学妹问我期末题怎么做",  // 学妹 单独不收录
		"全套复习资料打包分享",  // 全套 单独不收录（过泛）
		"她是气质少妇，气质很好", // 气质少妇 0.82 联合档不直封
		"编号①到⑨随便选",    // 圈号数字映射后不产生命中
		"我们一起去吃饭吧",    // 们 常用字不映射（无 们→门 字符级替换）
		"这家店有服务态度好",   // 有服务 仅短词表，不收 AC
		"风里雨里，我在峡谷等你", // 风里雨里 meme 约局 → 仅 0.80 联合档不直封
		"崽崽真可爱呀",      // 崽崽 单独不收录
	}
	for _, c := range cases {
		if kw := localKeywordMatch(normalizeForDetection(c)); kw != nil && kw.Confidence >= 0.85 {
			t.Errorf("[%s] 正常文本不应触发封禁档关键词: %+v", c, kw)
		}
	}
}

// ── L1 转发探测层：转发 + 短词 = 强垃圾签名 ──

func TestRuleLineForwardProbe(t *testing.T) {
	cases := []struct {
		text  string
		isFwd bool
		want  int
	}{
		{"好干", true, fwdProbeActBan}, // 08-07 实锤：Vishal 转发「好 干」多次漏判
		{"好做", true, fwdProbeActBan}, // 08-05 实锤
		{"洗饯", true, fwdProbeActBan}, // 洗钱换字变体
		{"在岗", true, fwdProbeActBan},
		{"1", true, fwdProbeActPass},  // 纯数字 = 正常手势
		{"震惊", true, fwdProbeActPass}, // 白名单常见转发反应词
		{"哭了", true, fwdProbeActPass},
		{"6", true, fwdProbeActPass},
		{"这篇写得很好", true, fwdProbeActPass}, // 长文本正常转发
		{"y", true, fwdProbeActVote},      // 无意义 ASCII 短串 → 投票
		{"drs", true, fwdProbeActVote},
		{"好 干", true, fwdProbeActVote}, // 归一化前带空格 → 剥离后 <3 字超短 → 无条件投票（R15）
	}
	for _, c := range cases {
		got := forwardedProbeAction(c.text, c.isFwd, 0, nil, false)
		if got != c.want {
			t.Errorf("[%s] isFwd=%v: forwardedProbeAction = %d, want %d", c.text, c.isFwd, got, c.want)
		}
	}
	// 非转发消息一律不触发
	if got := forwardedProbeAction("好干", false, 0, nil, false); got != fwdProbeActPass {
		t.Errorf("非转发消息不应触发转发探测: got %d", got)
	}
}

// ── L2 短词/试探/变体层 ──

func TestRuleLineShortProbeSignals(t *testing.T) {
	cases := []struct {
		text  string
		probe bool // isProbeCandidate
		short bool // isShortProbeText
	}{
		{"洗咪", true, true}, // 08-03 实锤
		{"在嘟", true, true}, // 08-07 实锤（在嘟/在渡 谐音试探族）
		{"在渡", true, true},
		{"稳定", true, true}, // 08-07 实锤：孤立首条非回复裸短词 = 试探签名
		{"可约", true, true},
		{"去哪", false, false}, // 普通口语短词不累计（08-05 防误杀）
		{"笑死", false, false},
		{"洗饯", true, true}, // 换字变体
	}
	for _, c := range cases {
		if got := isProbeCandidate(c.text); got != c.probe {
			t.Errorf("[%s] isProbeCandidate = %v, want %v", c.text, got, c.probe)
		}
		if got := isShortProbeText(c.text); got != c.short {
			t.Errorf("[%s] isShortProbeText = %v, want %v", c.text, got, c.short)
		}
	}
}

func TestRuleLineSpecialWord(t *testing.T) {
	// 特殊词精确匹配（签到 → 删+警告 + R27 简介定案；在/箜闲/空闲 同理）
	for _, w := range []string{"签到", "在", "箜闲", "空闲"} {
		if !isSpecialWord(w) {
			t.Errorf("[%s] 应为特殊词", w)
		}
	}
	if isSpecialWord("我在上海") {
		t.Error("「我在上海」不是精确特殊词，不应误判")
	}
	if isSpecialWord("签到成功") {
		t.Error("「签到成功」不是精确特殊词")
	}
}

func TestRuleLineRareProbe(t *testing.T) {
	// 生僻字试探（L2 字符频率机制）：轲抈/偭复 类全生僻超短 → 试探
	for _, s := range []string{"轲抈", "偭复", "仩復", "偭復仩"} {
		if lvl, ok := rareProbeLevel(s); !ok {
			t.Errorf("[%s] 应判定为生僻字试探, got ok=false", s)
		} else {
			t.Logf("[%s] rareProbeLevel = L%d", s, lvl)
		}
	}
	// 頭珂 不靠生僻字层（珂 是常用字，1/2 生僻不触发 L2）——
	// 由繁简映射层覆盖（頭→头 全局映射，08-07 实锤：繁简 1:1 无歧义可全局映射）
	if got := normalizeForDetection("頭珂"); got != "头珂" {
		t.Errorf("頭珂 应归一化为 头珂, got %q", got)
	}
	// 合法生僻词不误伤
	for _, s := range []string{"邂逅", "璀璨"} {
		if _, ok := rareProbeLevel(s); ok {
			t.Errorf("[%s] 合法词不应判定为试探", s)
		}
	}
}

// ── L3 联合评分层：U×C 联合矩阵 ──

func TestRuleLineJointDecide(t *testing.T) {
	cases := []struct {
		name       string
		uScore     int
		cScore     int
		persona    bool
		wantAction string
	}{
		{"双实锤 → 封禁", 75, 60, false, "ban"},
		{"昵称实锤+内容中 → 封禁", 60, 75, false, "ban"},
		{"昵称极高+内容低 → 警告", 85, 35, false, "warn"},
		{"双中 → 投票", 65, 45, false, "vote"},
		{"人设+可疑昵称 → 警告", 40, 15, true, "warn"},
		{"人设+内容 → 投票", 25, 30, true, "vote"},
		{"正常 → 交 AI", 0, 0, false, ""},
		{"昵称分高但内容干净 → 交 AI", 45, 5, false, ""},
	}
	for _, c := range cases {
		_, _, action := jointDecide(c.uScore, c.cScore, c.persona)
		if action != c.wantAction {
			t.Errorf("%s: jointDecide(%d,%d,%v) = %q, want %q", c.name, c.uScore, c.cScore, c.persona, action, c.wantAction)
		}
	}
}

// 实锤组合：人设昵称 + 招嫖内容 → 关键词层直拦（五层修复后不依赖 AI）
func TestRuleLineJointSpamFamily(t *testing.T) {
	userName := "极品大蜜形 (@q7m3k9x1)"
	text := "极品甜妹 xiong大会叫" // 08-07 实锤文案
	// 昵称人设词命中（甜妹/极品甜妹/大蜜 → 20+）
	uScore, _ := usernameScore(userName)
	if uScore < 20 {
		t.Errorf("人设昵称 U=%d 应 ≥20", uScore)
	}
	// 关键词层独立直拦（真实拦截路径：根本走不到 AI）
	kw := localKeywordMatch(normalizeForDetection(text))
	if kw == nil || kw.Confidence < 0.85 {
		t.Errorf("关键词层应直拦封禁档, got %+v", kw)
	}
	// 随机 handle 也是信号
	if h := extractHandle(userName); !isRandomHandle(h) {
		t.Errorf("handle %q 应为随机串信号", h)
	}
}

// ── L4 贝叶斯层：统计语义判定 ──

func TestRuleLineBayes(t *testing.T) {
	// 用内置样本训练的模型对训练过的垃圾模式应给高分
	BayesInit()
	spamTexts := []string{
		"在线滴滴 上门服务 私聊",
		"抖音礼物代刷，工资一单一结算，每天收入3500",
		"凎就完了",
		"有补课的宝宝吗",
	}
	for _, s := range spamTexts {
		if score := BayesScore(s); score <= 0.3 {
			t.Errorf("[%s] 贝叶斯得分 %.2f 应 > 0.3", s, score)
		}
	}
	// 贝叶斯是统计层，对训练外的新变体（拼音代字 xiong大会叫）不敏感属设计使然——
	// 由关键词层/指纹层兜底（见 TestRuleLineLayerIndependence），不在此强求。
	// 训练过的正常样本（ham 侧有计数 → 稳定负分）；未见文本得分≈先验（0.3 警告线
	// 对未见文本的理论误伤风险已记录，见 MODERATION_RULES 通用原则——线上 45 条警告
	// 全为垃圾、零误伤，暂不改线）
	normalTexts := []string{
		"今天天气不错，适合出去走走",
		"golang 的 channel 和 goroutine 怎么配合使用",
		"新开的火锅店味道不错，推荐大家去试试",
	}
	for _, s := range normalTexts {
		if score := BayesScore(s); score > 0.3 {
			t.Errorf("[%s] 正常文本贝叶斯得分 %.2f 不应 > 0.3", s, score)
		}
	}
}

// ── L5 简介层：bioScore 三档分级 ──

func TestRuleLineBioTiers(t *testing.T) {
	cases := []struct {
		bio  string
		tier string // "ban" 实锤档≥75 / "warn" 警告档50-74 / "normal" 正常<50
	}{
		// 实锤档（≥75 → 禁言+投票）
		{"私聊大号：@example_contact_a 我的课表 @example_contact_b 双向机器人点： @example_contact_c1", "ban"}, // 08-07 R27 签到家族
		{"可约 上门 24小时 加V", "ban"},
		{"福利姬 写真 私聊", "ban"},
		{"极品甜妹 看主页有惊喜", "ban"},
		{"接码 卡商 TG号 出售", "ban"}, // 引流售卖 30+30+30+25=115 → 100
		// 警告档（50-74 → 删+警告，不直接禁言）
		{"私聊大号：@xxx", "warn"},
		{"TG号 加V", "warn"},
		// 正常档（<50）
		{"", "normal"},
		{"这个人很懒，什么都没有留下", "normal"},
		{"外贸接单 欢迎合作 微信联系", "normal"},
	}
	for _, c := range cases {
		score, _ := bioScore(c.bio)
		switch c.tier {
		case "ban":
			if score < 75 {
				t.Errorf("[%s] 实锤档得分 %d < 75", c.bio, score)
			}
		case "warn":
			if score < 50 || score >= 75 {
				t.Errorf("[%s] 警告档得分 %d 应在 [50,75)", c.bio, score)
			}
		case "normal":
			if score >= 50 {
				t.Errorf("[%s] 正常档得分 %d 应 < 50", c.bio, score)
			}
		}
	}
}

// ── 分层优先级：同一实锤样本必须在最高层就命中，不依赖下层 ──
// （08-07 五层修复原则：本地分层必须独立命中，AI 是弱兜底）

func TestRuleLineLayerIndependence(t *testing.T) {
	// 极品甜妹 xiong大会叫：关键词层 ≥0.85 直接封禁（根本走不到 AI）
	text := "极品甜妹 xiong大会叫"
	kw := localKeywordMatch(normalizeForDetection(text))
	if kw == nil || kw.Confidence < 0.85 {
		t.Fatalf("关键词层应独立命中封禁档: %+v", kw)
	}
	// 指纹/判定缓存层独立命中（同文案已拦截过 → O(1) 秒拦）
	verdictCacheInst.put(text, "porn", 0.95)
	if cat, conf, ok := verdictCacheInst.get(text); !ok || cat != "porn" || conf < 0.85 {
		t.Errorf("判定缓存应独立命中: (%s,%.2f,%v)", cat, conf, ok)
	}
	// 简介层独立命中（同文案简介实锤）
	if s, _ := bioScore("极品甜妹 看主页有惊喜"); s < 75 {
		t.Errorf("简介层也应独立命中实锤档: %d", s)
	}
}

// ── 规则线卫生：新词与动作映射不冲突（跨层不重复计分） ──

func TestRuleLineHygiene(t *testing.T) {
	// R27 新词：私聊大号 覆盖 私聊（最长词去重），不得重复计分
	score, reasons := bioScore("私聊大号：@xxx")
	if score != 50 {
		t.Errorf("私聊大号+@ = 50（40+10），实际 %d (%v)", score, reasons)
	}
	for _, r := range reasons {
		if strings.Contains(r, "「私聊」") && strings.Contains(r, "「私聊大号」") {
			t.Errorf("私聊大号 不应与 私聊 同时计分: %v", reasons)
		}
	}
	// R27 新词与短词表/试探表零交叉（不同处理路径不得同词）
	for _, w := range []string{"私聊大号", "双向机器人", "课表"} {
		for _, list := range [][]string{shortSensitiveWords} {
			for _, sw := range list {
				if sw == w {
					t.Errorf("%s 与 shortSensitiveWords 交叉", w)
				}
			}
		}
		if knownProbeWords[w] || fwdProbeWords[w] {
			t.Errorf("%s 与试探词表交叉", w)
		}
	}
	// 关键词表内无重复词条（防止同词多档位）
	seen := map[string]bool{}
	for _, kp := range common.KeywordPatterns {
		if seen[kp.Pattern] {
			t.Errorf("关键词表重复词条: %q", kp.Pattern)
		}
		seen[kp.Pattern] = true
	}
}

// ── R40 毒品/丸类广告（08-09 实锤：转发「大胆点，一天一丸绝对没问题」漏网）──
// 本地关键词层必须独立命中（不依赖 AI）；转发场景同样直封。

func TestRuleLineDrugPillKeywords(t *testing.T) {
	cases := []struct {
		text    string
		minConf float64
	}{
		{"大胆点，一天一丸绝对没问题", 0.92}, // R40 实锤原文（转发）
		{"一粒管一天，效果稳定", 0.92},
		{"出售摇头丸，量大从优", 0.95},
		{"出货可验，支持验货", 0.88},
	}
	for _, c := range cases {
		kw := localKeywordMatch(normalizeForDetection(c.text))
		if kw == nil {
			t.Errorf("[R40] 「%s」应命中毒品广告关键词", c.text)
			continue
		}
		if kw.Confidence < c.minConf {
			t.Errorf("[R40] 「%s」置信度 %.2f < %.2f", c.text, kw.Confidence, c.minConf)
		}
		if kw.Category != "ad" {
			t.Errorf("[R40] 「%s」类别 %s != ad", c.text, kw.Category)
		}
	}
}

// R40 规则卫生：毒品关键词不进 shortSensitive/fwdProbe/knownProbe（跨表 ∅），
// 且与既有关键词无子串重复计分（一天一丸/摇头丸/出货可验 互不包含）
func TestRuleHygieneDrugNoDoubleCount(t *testing.T) {
	for _, w := range []string{"一天一丸", "一粒管一天", "摇头丸", "出货可验"} {
		if isShortSensitive(w) || isMeaninglessShort(w) {
			t.Errorf("[R40] %s 不应出现在短词/无意义层", w)
		}
	}
	// 子串检查：新词之间无包含关系（避免重复计分）
	for _, a := range []string{"一天一丸", "一粒管一天", "摇头丸", "出货可验"} {
		for _, b := range []string{"一天一丸", "一粒管一天", "摇头丸", "出货可验"} {
			if a != b && strings.Contains(a, b) {
				t.Errorf("[R40] %s 包含 %s：存在子串叠加", a, b)
			}
		}
	}
}

// ── R41 风口/招募类诈骗（08-09 实锤：转发「最新风口，来不懒惰的人。」漏网）──
// 关键词层独立命中（不依赖 AI）；风口 单独不收录（正常用法防误伤）。

func TestRuleLineFengkouRecruit(t *testing.T) {
	cases := []struct {
		text    string
		minConf float64
	}{
		{"最新风口，来不懒惰的人。", 0.90}, // R41 实锤原文（转发）
		{"风口项目，稳定月入", 0.90},
		{"风口招人，名额有限", 0.90},
	}
	for _, c := range cases {
		kw := localKeywordMatch(normalizeForDetection(c.text))
		if kw == nil {
			t.Errorf("[R41] 「%s」应命中风口招募关键词", c.text)
			continue
		}
		if kw.Confidence < c.minConf {
			t.Errorf("[R41] 「%s」置信度 %.2f < %.2f", c.text, kw.Confidence, c.minConf)
		}
		if kw.Category != "ad" {
			t.Errorf("[R41] 「%s」类别 %s != ad", c.text, kw.Category)
		}
	}
}

// R41 规则卫生：风口 单独不命中（站在风口/风口行业 正常用法零误伤）；
// 新词互不包含且不落入短词/无意义层
func TestRuleHygieneFengkouNoFalsePositive(t *testing.T) {
	for _, w := range []string{"站在风口", "风口行业", "风口浪尖", "风口上的猪"} {
		if kw := localKeywordMatch(normalizeForDetection(w)); kw != nil {
			t.Errorf("[R41] 正常用法「%s」不应命中（防误伤）: %v", w, kw)
		}
	}
	for _, w := range []string{"最新风口", "风口项目", "风口招人", "来不懒惰"} {
		if isShortSensitive(w) || isMeaninglessShort(w) {
			t.Errorf("[R41] %s 不应出现在短词/无意义层", w)
		}
	}
}

// ── R41 贝叶斯证据门（08-09 精准修复） ──
// 训练垃圾文本后，共享单个常用字 bigram 的正常句不得被 bayes 误判：
// Score 是 bigram log-odds 求和，单 bigram 过泛化会抬分；证据量门槛隔离。

func TestBayesEvidenceGateNoFalsePositive(t *testing.T) {
	BayesInit()
	// 训练「最新风口...」垃圾 → 风口 bigram 进入垃圾侧
	trainBayesOnSpam("最新风口，来不懒惰的人。")

	// 正常句共享 1-2 个垃圾 bigram：分数可能偏高但证据量 <3 → 不得触发 warn/ban
	normals := []string{
		"现在做电商还能站在风口上吗",
		"最近风口行业是新能源",
		"站在风口浪尖上的人",
	}
	for _, n := range normals {
		ev := BayesEvidenceCount(n)
		if ev >= bayesMinEvidence {
			t.Errorf("[R41] 正常句「%s」证据量 %d ≥ %d，会被 bayes 误判（过泛化）", n, ev, bayesMinEvidence)
		}
	}
	// 真垃圾变体共享 ≥3 个 → 仍触发
	for _, s := range []string{
		"最新风口 稳定月入 来不懒惰的人都可以",
		"风口项目 招人不懒惰 月入过万",
	} {
		if ev := BayesEvidenceCount(s); ev < bayesMinEvidence {
			t.Errorf("[R41] 垃圾变体「%s」证据量 %d < %d，会漏判", s, ev, bayesMinEvidence)
		}
	}
}
