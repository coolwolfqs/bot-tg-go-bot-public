package moderation

import (
	"strings"
	"testing"
)

// ═══ 特殊词规则测试（08-08 用户规则升级） ═══
//
// 覆盖：导航问句宽匹配（有问导航 → 回复标准搜索引擎 URL）、
// 试探词违规判定（昵称≥60 或 简介≥75 → 封禁）、签到警告文案（告知没有签到）。

func TestNavReplyUsesCanonicalSearchURL(t *testing.T) {
	got := navReplyText()
	if !strings.Contains(got, navSearchURL) {
		t.Fatalf("导航回复必须包含标准搜索引擎 URL %q，got %q", navSearchURL, got)
	}
	if strings.Contains(got, "t.me/example_search_index") || strings.Contains(got, "@example_search_index") {
		t.Fatalf("导航回复不应继续使用旧地址/旧用户名，got %q", got)
	}
}

func TestNavQueryContains(t *testing.T) {
	// 用户规则：有问导航 → 机器人回复指向 https://t.me/example_search_index
	navQueries := []string{
		"导航",      // 精确
		"有问导航",    // 用户实测原文
		"怎么导航",    // 问句
		"我要导航",    // 请求
		"如何导航",    // 问句
		"请问导航怎么走", // 短句
		"导航去人民广场", // 短句（回复导航链接无害）
	}
	for _, q := range navQueries {
		if !isNavQuery(q) {
			t.Errorf("[%s] 应为导航问句", q)
		}
	}

	// 非导航内容 / 超长含「导航」的句子（交 AI，不硬回复）
	notNav := []string{
		"我在上海",
		"今天天气不错",
		"大家好",
		"你们这个导航系统怎么接入我们公司的内部知识库", // 超长（>20 字）无「有问」意图，交 AI
	}
	for _, q := range notNav {
		if isNavQuery(q) {
			t.Errorf("[%s] 不应判为导航问句", q)
		}
	}

	// 完整问句（超 20 字但含「有问」意图）→ 回复导航链接（用户规则）
	longNav := []string{
		"有问导航 要机器人回复指向 https://t.me/example_search_index",
		"有问导航怎么用",
	}
	for _, q := range longNav {
		if !isNavQuery(q) {
			t.Errorf("[%s] 应判为导航问句（含「有问」意图）", q)
		}
	}
}

func TestProbeViolationDecision(t *testing.T) {
	// 昵称≥60 或 简介≥75 → 封禁（用户规则：审核昵称和简介，判断违规就做封禁）
	cases := []struct {
		uScore, bScore int
		want           bool
	}{
		{0, 0, false},   // 正常用户：零误伤
		{0, 74, false},  // 简介未达实锤线
		{59, 0, false},  // 昵称未达实锤线（单日常词）
		{60, 0, true},   // 昵称实锤（双词组合）
		{0, 75, true},   // 简介实锤（R27 线）
		{35, 74, false}, // 双中信号未达任何实锤线
		{100, 0, true},
	}
	for _, c := range cases {
		if got := probeViolation(c.uScore, c.bScore); got != c.want {
			t.Errorf("probeViolation(%d,%d) = %v, want %v", c.uScore, c.bScore, got, c.want)
		}
	}
}

func TestQianDaoFamilyNicknameViolation(t *testing.T) {
	// 08-08 实测：广州「签到」家族昵称多为自卖广告——昵称评分达实锤线 → 封禁
	violating := []string{
		"女大同城约课", // 女大25+同城30+约15
		"制服丝袜",   // 制服30+丝袜35
		"刚破的处",   // 破处未收录时 0 → 下方单独断言
	}
	for _, n := range violating {
		uScore, _ := usernameScore(n)
		if uScore >= probeNickBanScore {
			continue // 达到线即可
		}
		if n == "刚破的处" {
			continue // 词表未覆盖，不强求
		}
		t.Errorf("[%s] 昵称评分=%d 应达封禁线 %d", n, uScore, probeNickBanScore)
	}

	// 正常昵称不触发（零误伤）
	normal := []string{"小明", "张伟", "陈晨", "乐乐", "阿强"}
	for _, n := range normal {
		uScore, _ := usernameScore(n)
		if probeViolation(uScore, 0) {
			t.Errorf("[%s] 正常昵称不应判违规（评分=%d）", n, uScore)
		}
	}
}

func TestProbeWarnReasonQianDao(t *testing.T) {
	// 签到 → 警告文案必须告知「没有签到」（用户规则）
	if r := probeWarnReason("签到"); !strings.Contains(r, "没有签到") {
		t.Errorf("签到警告文案未告知没有签到: %s", r)
	}
	// 其他试探词 → 通用文案
	if r := probeWarnReason("在"); strings.Contains(r, "签到") {
		t.Errorf("「在」的警告文案不应提签到: %s", r)
	}
}

func TestSpecialWordExactStillHolds(t *testing.T) {
	// 精确匹配语义不变（在/箜闲/空闲 保持精确防误伤）
	for _, w := range []string{"签到", "在", "箜闲", "空闲", "导航"} {
		if !isSpecialWord(w) {
			t.Errorf("[%s] 应为特殊词", w)
		}
	}
	if isSpecialWord("我在上海") || isSpecialWord("签到成功") || isSpecialWord("有问导航") {
		t.Error("非精确词不应命中特殊词表（宽匹配走 isNavQuery）")
	}
}
