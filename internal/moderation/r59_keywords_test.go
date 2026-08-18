package moderation

import (
	"testing"

	"tg-go-bot/internal/common"
)

// R59：外置词表新词命中（模拟生产：加载 wordlists.json 后重建自动机）
func TestR59NewKeywords(t *testing.T) {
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

	cases := []struct {
		text string
		hit  string
	}{
		{"双飞女同姐妹 性瘾孕妇爱啪啪", "双飞"},
		{"今晚的内容不太适合白天看💋", "不适合白天看"},
		{"做爱 卖淫 援交", "卖淫"},
		{"约炮 炮友 陪睡", "炮友"},
		{"爱啪啪 双飞 性瘾", "爱啪啪"},
	}
	for _, c := range cases {
		r := localKeywordMatch(c.text)
		if r == nil || r.Category == "normal" {
			t.Errorf("localKeywordMatch(%q) 未命中, want %q", c.text, c.hit)
			continue
		}
		if r.Category != "porn" {
			t.Errorf("localKeywordMatch(%q) category=%s, want porn", c.text, r.Category)
		}
		t.Logf("hit %q -> %s %.2f", c.text, r.Category, r.Confidence)
	}
}
