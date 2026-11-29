package moderation

import (
	"testing"

	"tg-go-bot/internal/common"
)

// 08-31 漏判：窝猪叶(8685012454)「带码收款猪叶莱」深圳群 18:54 首条被 localClearlyNormal 直接放行
// （kw==nil && uScore<20 && cScore<20），19:08 仅靠 repeat=2 才走 AI 兜住——单次出现必漏。
// 文案拆解：
//
//	「带码收款」= 接码/码商/收号家族变体（接码 0.95/收号 0.85 已存在，但 带码收款 0 覆盖）
//	「猪叶莱」= 「主页来」零合法读法变体（主→猪 形近、页→叶 同音、来→莱 同音），
//	  与既有 看竹叶(主页同音)0.88/看蒹介(简介同音)0.90 同族——引导看号主页。
//
// 加词：带码收款 ad 0.88 直封档（接码/码商族完整短语）、猪叶莱 ad 0.88 直封档（主页变体同档）。
func TestZBDaiMaZhuYe0831(t *testing.T) {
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

	// 正例：实锤文案 + 家族变体，必须命中且达直封档（≥0.85，单次出现即可拦，不依赖 repeat）
	pos := []struct {
		text string
		want string
	}{
		{"带码收款猪叶莱", "带码收款/猪叶莱"},
		{"带码收款", "带码收款"},
		{"猪叶莱", "猪叶莱"},
		{"带码收款 秒到", "带码收款"},
		{"猪叶莱有惊喜", "猪叶莱"},
	}
	for _, c := range pos {
		r := localKeywordMatch(c.text)
		if r == nil || r.Category == "normal" {
			t.Errorf("localKeywordMatch(%q) 未命中, want %q", c.text, c.want)
			continue
		}
		if r.Confidence < 0.85 {
			t.Errorf("localKeywordMatch(%q) conf=%.2f < 0.85 (未达直封档)", c.text, r.Confidence)
		}
		t.Logf("正例 %q -> %s %.2f", c.text, r.Category, r.Confidence)
	}

	// 反例：正常语境零直封误伤（不得 ≥0.85；带码/收款/主页/来 单独不得命中直封档）
	neg := []struct {
		text string
		note string
	}{
		{"收款码发你了", "收款码正常语境"},
		{"扫码收款", "扫码收款正常语境"},
		{"收款码已发请查收", "收款码正常语境"},
		{"主页来了个朋友", "主页来正常语境（不含猪叶莱）"},
		{"看我主页来的", "主页正常语境"},
		{"今天带了代码过来", "带代码正常语境"},
		{"把代码带上", "带代码正常语境"},
	}
	for _, c := range neg {
		r := localKeywordMatch(c.text)
		if r != nil && r.Confidence >= 0.85 {
			t.Errorf("反例 %q (%s) 误伤直封: %s %.2f", c.text, c.note, r.Category, r.Confidence)
		}
		t.Logf("反例 %q -> %v", c.text, r)
	}
}
