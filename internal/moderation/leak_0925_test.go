package moderation

import (
	"testing"
	"time"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
)

// ═══ 09-25 R69 漏判批次（用户 14:07 报告，61 日志全量排查实锤）═══
//
// 实锤样本：
//  1. 「🏆20公里内都可去 @b8qb8」4 账号（1539614069/1649131932/1862509695/1943933135）
//     深圳+上海 3.5 小时轮发 52 条本地放行——每条开头 emoji 随机轮换，crossDup 与
//     跨群同文案的 map key 每条不同，协同检测整层失效，直到 02:33 SimHash 慢兜底。
//  2. 「会+所 Yjz / Ft / 6rp / NY」（会所 7887210941 等）32 条放行——词表无「会+所」、
//     随机后缀使 repeat=1、+ 不被归一化剥离。
//  3. 「洗浅一天5千来」（Brenda 8899735881）09:53 首条放行——「洗钱」在表，谐音「洗浅」不在，
//     campaignRiskText 的 highRisk 也不含。
//  4. 「开会员找我 / 代开会员」（白风 5530647109）、388全套有课室（媛媛 8420571758）。

// ── 1. 词表 v19 命中（正例 ≥0.85 直除档；有课室 0.78 投票档） ──
func TestLeak0925WordlistV19(t *testing.T) {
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

	pos := []struct {
		text string
		want string
		min  float64
	}{
		// 会+所 家族（符号插字试探，正常输入不会打出「会+所」）→ 0.85 直封
		{"会+所 Yjz", "会+所", 0.85},
		{"会+所 6rp", "会+所", 0.85},
		{"会+所 QQE", "会+所", 0.85},
		{"會+所 NY", "会+所", 0.85}, // 繁体會→会 归一化后命中
		// 洗浅家族（洗钱谐音）→ 0.85 直封（组合短语，无正常读法）
		{"洗浅一天5千来", "洗浅一天", 0.85},
		{"要洗浅一天的来", "洗浅一天", 0.85},
		// 会员招揽 → 0.85 直封
		{"开会员找我", "开会员找我", 0.85},
		{"代开会员 八折", "代开会员", 0.85},
		{"代开会员", "代开会员", 0.85},
		// 课室暗语 → 0.78 投票档（粤语/校园有正常读法，防误伤不进直封档）
		{"纯欲人妻在岗可约，388全套有课室。", "有课室", 0.78},
		{"全套有课室", "有课室", 0.78},
	}
	for _, c := range pos {
		r := localKeywordMatch(c.text)
		if r == nil || r.Category == "normal" {
			t.Errorf("localKeywordMatch(%q) 未命中, want %q", c.text, c.want)
			continue
		}
		if r.Confidence < c.min {
			t.Errorf("localKeywordMatch(%q) conf=%.2f < %.2f (want %q)", c.text, r.Confidence, c.min, c.want)
		}
		t.Logf("正例 %q -> %s %.2f", c.text, r.Category, r.Confidence)
	}

	// 反例：正常语境不得达到直封档（≥0.85）
	neg := []struct {
		text string
		note string
	}{
		{"明天一起去会所吃饭", "会所正常词，无 + 插字不命中"},
		{"这家会所装修不错", "会所正常语境"},
		{"需要开会员的找我登记", "正常语序「开会员的找我」不含连续短语"},
		{"食堂开放会员日，找我报名", "正常语境拆分不含连续短语"},
		{"把这件衣服的颜色洗浅了", "洗涤正常语境（洗浅 已从词表移除，只由结构层兜）"},
		{"衣服洗浅了一天就褪色", "洗浅一天 意外连读检查"},
	}
	for _, c := range neg {
		r := localKeywordMatch(c.text)
		if r != nil && r.Confidence >= 0.85 {
			t.Errorf("反例 %q (%s) 误伤: %s %.2f", c.text, c.note, r.Category, r.Confidence)
		}
		t.Logf("反例 %q -> %v", c.text, r)
	}

	// 规则卫生：新词只进 keyword_patterns（跨表 ∅）
	fresh := common.LoadWordlistsFile()
	if fresh != nil {
		for _, p := range []string{"会+所", "洗浅一天", "开会员找我", "代开会员", "有课室"} {
			for _, w := range fresh.ShortSensitive {
				if w == p {
					t.Errorf("规则卫生: %q 不应进 short_sensitive", p)
				}
			}
			for _, w := range fresh.FwdProbeWords {
				if w == p {
					t.Errorf("规则卫生: %q 不应进 fwd_probe_words", p)
				}
			}
			for _, w := range fresh.KnownProbeWords {
				if w == p {
					t.Errorf("规则卫生: %q 不应进 known_probe_words", p)
				}
			}
		}
	}
}

// ── 2. campaignRiskText 结构层：洗浅 + 经济上下文 → 阻止本地放行（交 AI）──
func TestCampaignRiskXiqian(t *testing.T) {
	if !campaignRiskText("洗浅一天5千来") {
		t.Error("洗浅+金额应判定 campaignRisk（阻止 localClearlyNormal 放行）")
	}
	if !campaignRiskText("需要洗浅的联系我") {
		t.Error("洗浅+联系方式应判定 campaignRisk")
	}
	// 正常洗涤语境：无经济/招募/联系方式上下文 → 不判 risk（不误伤）
	if campaignRiskText("把这件衣服的颜色洗浅了") {
		t.Error("洗涤正常语境不应判 campaignRisk")
	}
	if campaignRiskText("印花被我洗浅了一点") {
		t.Error("洗涤正常语境不应判 campaignRisk")
	}
}

// ── 3. canonicalDupKey：emoji/空白轮换不改变文案身份 ──
func TestCanonicalDupKey(t *testing.T) {
	base := canonicalDupKey("🏆20公里内都可去 @b8qb8")
	for _, v := range []string{
		"🍕20公里内都可去 @b8qb8",
		"⛷️20公里内都可去 @b8qb8",
		"⛳20公里内都可去  @b8qb8",
		"🌟 20公里内都可去@b8qb8",
	} {
		if got := canonicalDupKey(v); got != base {
			t.Errorf("canonicalDupKey(%q) = %q, want %q", v, got, base)
		}
	}
	// 不同正文不得聚合
	if canonicalDupKey("🍕20公里内都可去 @b8qb8") == canonicalDupKey("🍕30公里内都可去 @b8qb8") {
		t.Error("正文不同不得聚合")
	}
	// 纯 emoji 文案 → 空串（由长度下限兜住，不进聚合）
	if got := canonicalDupKey("👍👍👍👍👍"); got != "" {
		t.Errorf("纯 emoji canonical = %q, want empty", got)
	}
}

// ── 4. 跨群同文案 × emoji 轮换（09-25 实锤回放）──
//
// 🏆🍕⛷️ 每条换 emoji：修复前 map key 各不相同 → 永远 tier 0（52 条放行）；
// 修复后第 2 账号 2 群 → 删+投票，第 3 账号起直封。
func TestCrossGroupCampaignEmojiRotation(t *testing.T) {
	resetCrossGroupCampaign()
	shanghai, shenzhen := int64(-1009101), int64(-1009102)
	msgs := []struct {
		uid  int64
		chat int64
		text string
	}{
		{1539614069, shanghai, "🏆20公里内都可去 @b8qb8"},
		{1649131932, shenzhen, "🍕20公里内都可去 @b8qb8"},
		{1862509695, shanghai, "⛷️20公里内都可去 @b8qb8"},
		{1943933135, shenzhen, "⛳20公里内都可去 @b8qb8"},
	}
	want := []int{0, 1, 2, 2}
	for i, m := range msgs {
		tier, _, _ := markCrossGroupCampaign(m.uid, m.chat, m.text)
		if tier != want[i] {
			t.Errorf("第%d条(emoji轮换): tier=%d want %d", i+1, tier, want[i])
		}
	}
}

// ── 5. crossDup × emoji 轮换：同群 ≥3 账号不同 emoji 同正文 → 封禁 ──
func TestCrossUserDupEmojiRotation(t *testing.T) {
	crossDupMu.Lock()
	crossDupCount = map[int64]map[string]*crossDupEntry{}
	crossDupMu.Unlock()

	chat := int64(-1009111)
	if markCrossUserDup(chat, 9101, "🌟明晚八点老地方聚餐别迟到") {
		t.Fatal("第1个账号不应触发")
	}
	if markCrossUserDup(chat, 9102, "🌈明晚八点老地方聚餐别迟到") {
		t.Fatal("第2个账号不应触发（需 ≥3）")
	}
	if !markCrossUserDup(chat, 9103, "🍕明晚八点老地方聚餐别迟到") {
		t.Error("第3个账号应触发（emoji 轮换不改变文案身份）")
	}
	// 正文不同不触发
	crossDupMu.Lock()
	crossDupCount = map[int64]map[string]*crossDupEntry{}
	crossDupMu.Unlock()
	markCrossUserDup(chat, 9104, "🌟明晚八点老地方聚餐别迟到")
	markCrossUserDup(chat, 9105, "🌈明晚八点老地方聚餐别迟到")
	if markCrossUserDup(chat, 9106, "🌟明晚八点老地方聚餐看电影") {
		t.Error("正文不同不应触发跨用户重复")
	}
}

// ── 6. 管线端到端：emoji 轮换协同刷屏 → 第2账号群内投票、第3账号直封 ──
func TestBehaviorEmojiRotationCampaign(t *testing.T) {
	resetBehaviorState(t)
	resetCrossGroupCampaign()
	bot := fakeBotNoToken(t)
	text1 := "🌟明晚八点老地方聚餐别迟到啦"
	text2 := "🌈明晚八点老地方聚餐别迟到啦"
	text3 := "🍕明晚八点老地方聚餐别迟到啦"

	seedAdmin(beChat, 9201, false)
	seedAdmin(beChat2, 9202, false)
	seedAdmin(beChat, 9203, false)
	common.SetModeration(beChat, true)
	common.SetModeration(beChat2, true)
	probeMu.Lock()
	for _, uid := range []string{"9201", "9202", "9203"} {
		firstSeen[uid] = time.Now().Add(-60 * 24 * time.Hour).Unix()
	}
	probeMu.Unlock()

	// 账号1 群1：首条无协同 → 放行（不投票不封禁）
	HandleGroupMessage(bot, beMsg(beChat, 9201, "u1", text1))
	if voteExists(beChat, 9201) || banned(9201) {
		t.Fatal("第1账号首条不应投票/封禁")
	}

	// 账号2 群2（不同 emoji）：跨群同文案 tier1 → 删除+警告（R123：弱证据不再投票）
	punish.ClearWarnCount(9202)
	HandleGroupMessage(bot, beMsg(beChat2, 9202, "u2", text2))
	if voteExists(beChat2, 9202) {
		t.Error("R123：跨群弱证据不应再发起投票")
	}
	if banned(9202) {
		t.Error("tier1 不应直接封禁")
	}
	if got := punish.WarnCount(9202); got == 0 {
		t.Error("R123：tier1 应走警告路径（WarnCount 应 +1）")
	}

	// 账号3 群1（不同 emoji）：tier2 → 直接封禁
	HandleGroupMessage(bot, beMsg(beChat, 9203, "u3", text3))
	if !banned(9203) {
		t.Error("第3账号跨群同文案应直接封禁（emoji 轮换协同刷屏）")
	}
	waitAIDrain()
}
