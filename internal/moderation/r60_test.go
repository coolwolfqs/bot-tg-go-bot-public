package moderation

import (
	"testing"

	"tg-go-bot/internal/common"
)

// R60：暧昧约人暗语 → 投票档（08-12 用户规则：微醺/合得来 类难判断的消息走投票，
// 不直封（防误伤）也不静默放行（AI 判 normal 0.9+ 漏检主因）；投票无结果不升级封禁）。
func TestR60AmbiguousSocialKeywords(t *testing.T) {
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

	// 实锤文案：必须命中且置信落在投票档 [0.50, 0.85)——转发消息走 startVoteFlow，
	// 直发消息走联合评分投票档；绝不 ≥0.85 直封（防误伤）
	text := "微醺状态…纯属凑热闹…来个合得来呗"
	r := localKeywordMatch(text)
	if r == nil {
		t.Fatalf("localKeywordMatch(%q) 未命中——该消息会静默放行", text)
	}
	if r.Confidence < 0.50 || r.Confidence >= 0.85 {
		t.Errorf("localKeywordMatch(%q) confidence=%.2f 应在投票档 [0.50,0.85)", text, r.Confidence)
	}
	t.Logf("命中 %s %.2f -> 投票档 ✓", r.Category, r.Confidence)

	// 同族变体也应命中投票档（睡不着 不加：日常常用词，误伤风险高）
	for _, v := range []string{"微醺状态 找个合得来的", "处对象 合得来的来", "微醺了 想找人聊聊"} {
		rv := localKeywordMatch(v)
		if rv == nil {
			t.Errorf("localKeywordMatch(%q) 未命中", v)
			continue
		}
		if rv.Confidence >= 0.85 {
			t.Errorf("localKeywordMatch(%q) confidence=%.2f 不应直封（误伤风险）", v, rv.Confidence)
		}
	}

	// 中性日常句不因新词误伤：无任何命中词时应为 nil
	for _, clean := range []string{"今天聚会大家都很开心", "这个话题我们很聊得来", "早上喝了点酒有点晕"} {
		if rc := localKeywordMatch(clean); rc != nil {
			t.Errorf("正常文本 %q 误命中: %+v", clean, rc)
		}
	}
}

// R60：简介「个人朋友圈 + t.me 链接」= 引流组合（35 分）；单「朋友圈」不上 50 防误伤
func TestR60BioFriendCircle(t *testing.T) {
	cases := []struct {
		bio      string
		minScore int
		wantHit  bool
	}{
		{"个人朋友圈 https://t.me/+ExampleInvite0001", 35, true},
		{"朋友圈 私聊 t.me/xxx", 35, true},
		{"朋友圈", 50, false},
		{"欢迎加我朋友圈看照片", 50, false},
		{"爱发朋友圈 记录生活", 50, false},
	}
	for _, c := range cases {
		score, _ := bioScore(c.bio)
		if c.wantHit && score < c.minScore {
			t.Errorf("bioScore(%q) = %d (want >= %d)", c.bio, score, c.minScore)
		}
		if !c.wantHit && score >= c.minScore {
			t.Errorf("bioScore(%q) = %d (want < %d) 误伤", c.bio, score, c.minScore)
		}
	}
}
