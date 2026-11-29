package moderation

import (
	"testing"

	"tg-go-bot/internal/common"
)

// 08-29 漏判：财神爷的小宝贝(@xi1318,8239643834)「线上操作 日撸1000💵➕」
// 新号首条被 localClearlyNormal 放行 + getChat 超时未复查简介（程序级缺口同 08-28）
// 文案「日撸」是日入/日赚家族谐音规避（撸=赚），日入/日结 0.90 直封档已覆盖但日撸 0 覆盖。
// 加词：日撸 ad 0.78 投票档（根词覆盖 日撸1000/日撸8千/日撸上万 全变体，与日入无子串叠加）
func TestZBRiLu0829(t *testing.T) {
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

	// 正例：实锤文案 + 家族变体，必须命中且达投票档（≥0.5，避免 ≥0.85 直封误伤正常"日入"讨论）
	pos := []struct {
		text string
		want string
	}{
		{"线上操作  日撸1000💵➕", "日撸"},
		{"日撸1000", "日撸"},
		{"日撸8千", "日撸"},
		{"日撸上万", "日撸"},
		{"日撸几百 秒到", "日撸"},
	}
	for _, c := range pos {
		r := localKeywordMatch(c.text)
		if r == nil || r.Category == "normal" {
			t.Errorf("localKeywordMatch(%q) 未命中, want %q", c.text, c.want)
			continue
		}
		if r.Confidence < 0.5 {
			t.Errorf("localKeywordMatch(%q) conf=%.2f < 0.5 (未达投票档)", c.text, r.Confidence)
		}
		t.Logf("正例 %q -> %s %.2f", c.text, r.Category, r.Confidence)
	}

	// 反例：正常语境零误伤（不得直封档 ≥0.85；日撸 在正常词中不构成匹配）
	neg := []struct {
		text string
		note string
	}{
		{"今天撸了个串", "撸串正常语境"},
		{"撸起袖子加油干", "撸起袖子正常语境"},
		{"撸猫日常", "撸猫正常语境"},
		{"线上操作很简单", "线上操作正常语境（不含日撸）"},
		{"操作流程如下", "操作正常语境"},
	}
	for _, c := range neg {
		r := localKeywordMatch(c.text)
		if r != nil && r.Confidence >= 0.85 {
			t.Errorf("反例 %q (%s) 误伤直封: %s %.2f", c.text, c.note, r.Category, r.Confidence)
		}
		t.Logf("反例 %q -> %v", c.text, r)
	}
}
