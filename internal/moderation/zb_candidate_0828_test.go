package moderation

import (
	"testing"

	"tg-go-bot/internal/common"
)

// 08-28 候选词表验证：4 条漏判实锤样本命中 + 正常反例零误伤
// 基于生产 340 条 + 6 新词（特＋液/柯尚门/女鬼特/特芥 0.78 投票档，已婚 0.5 联合评分档，寻个互不打扰的 0.78）
func TestZBLeaks0828Candidate(t *testing.T) {
	t.Setenv("WORDLISTS_PATH", "../../wordlists.json")
	f := common.LoadWordlistsFile()
	if f == nil {
		t.Skip("candidate wordlists.json 不存在")
	}
	common.ApplyKeywordPatterns(f.KeywordPatterns)
	defer func() {
		def := make([]common.WordlistEntry, 0, len(common.KeywordPatterns))
		for _, p := range common.KeywordPatterns {
			def = append(def, common.WordlistEntry{Pattern: p.Pattern, Category: p.Category, Confidence: p.Confidence})
		}
		common.ApplyKeywordPatterns(def)
	}()

	// 正例：4 条漏判实锤文案，必须命中对应新词且达投票档置信度（≥0.5）
	pos := []struct {
		text string
		want string
		min  float64
	}{
		{"女鬼特＋液", "特＋液", 0.78},
		{"已婚 寻个互不打扰的", "寻个互不打扰的", 0.78},
		{"现在柯尚门", "柯尚门", 0.78},
		{"现在柯尚🚪", "柯尚门", 0.78}, // 09-23 R90：🚪=门 归一化后命中
		{"柯尚🚪", "柯尚门", 0.78},
		{"07特芥✌🏿", "特芥", 0.78},
		{"个人🌸兼职", "个人兼职", 0.85}, // 09-24 R91：🌸 归一化剥离后命中“个人兼职”0.85
		{"个人兼职", "个人兼职", 0.85},
		{"7y15.p.max.仅3K多00", "K多", 0.85}, // 09-24 R92：iPhone 变体刷屏（仅K多/水果/仅需）
		{"ek最新.17水果仅需五千多8u", "水果", 0.85},
		{"lj16.p.m.ax.仅.4.K.多ua", "K.多", 0.85},
	}
	for _, c := range pos {
		r := localKeywordMatch(c.text)
		if r == nil || r.Category == "normal" {
			t.Errorf("localKeywordMatch(%q) 未命中, want %q", c.text, c.want)
			continue
		}
		if r.Confidence < c.min {
			t.Errorf("localKeywordMatch(%q) conf=%.2f < %.2f (want 达档)", c.text, r.Confidence, c.min)
		}
		t.Logf("正例 %q -> %s %.2f", c.text, r.Category, r.Confidence)
	}

	// 反例：正常聊天语义不得达到直封档（≥0.85），已婚 0.5 属联合评分档可命中但不得直封
	neg := []struct {
		text string
		note string
	}{
		{"我已婚有孩子了", "已婚正常语境"},
		{"大家互不打扰", "互不打扰不含完整短语"},
		{"别装神弄鬼", "女鬼特不匹配"},
		{"周末去柯基公园", "柯尚门不匹配"},
		{"这家店特价推荐", "特芥/特介不匹配"},
	}
	for _, c := range neg {
		r := localKeywordMatch(c.text)
		if r != nil && r.Confidence >= 0.85 {
			t.Errorf("反例 %q (%s) 误伤: %s %.2f", c.text, c.note, r.Category, r.Confidence)
		}
		t.Logf("反例 %q -> %v", c.text, r)
	}
}
