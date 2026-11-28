package moderation

import (
	"strings"
	"testing"
)

// ── R57 MECE 品类补强回归（08-11：F2杀猪盘/F4贷款/F3博彩/D违禁药/A1联系方式变体/P1露骨词）──

func TestR57MeceCoverage(t *testing.T) {
	// 品类盲区直封词（≥0.85 应直封）
	for _, w := range []string{
		"杀猪盘", "稳赚不赔", "薇信", "迷药", "听话水", "不看征信", "六合彩", "百家乐",
		"阴道", "口交", "口暴", "上头电子烟", "加薇", "花呗套现", "带你赚钱",
		"搬砖套利", "回血上岸", "秒下款", "加卫星", "笑气",
	} {
		kw := localKeywordMatch(w)
		if kw == nil {
			t.Errorf("%s 应命中关键词", w)
			continue
		}
		if kw.Confidence < 0.85 {
			t.Errorf("%s 置信 %.2f 应 ≥0.85 直封档", w, kw.Confidence)
		}
	}
	// 联合评分/复核档（<0.85：不直封，交 AI/联合评分/简介——正常语境与口癖脏话防误伤，R159 加入 鸡巴/操逼/草逼）
	for _, w := range []string{"套现", "打字员", "企鹅号", "鸡巴", "操逼", "草逼"} {
		kw := localKeywordMatch(w)
		if kw == nil {
			t.Errorf("%s 应命中关键词", w)
			continue
		}
		if kw.Confidence >= 0.85 {
			t.Errorf("%s 置信 %.2f 应 <0.85（联合评分档防误伤）", w, kw.Confidence)
		}
	}
	// 子串共存取最高置信：花呗套现 → 0.90（非 套现 0.80）
	kw := localKeywordMatch("花呗套现")
	if kw == nil || kw.Confidence != 0.90 {
		t.Fatalf("花呗套现 应取最高置信 0.90，got %+v", kw)
	}
}

func TestR57RuleHygiene(t *testing.T) {
	newWords := []string{"杀猪盘", "稳赚不赔", "薇信", "迷药", "六合彩", "鸡巴", "套现", "回血上岸", "加卫星", "企鹅号", "打字员", "笑气"}
	for _, w := range newWords {
		if isShortSensitive(w) {
			t.Errorf("%s 不应进 shortSensitiveWords（跨表重复计分）", w)
		}
		wl := currentWordlists()
		if wl.fwdProbe[w] {
			t.Errorf("%s 不应进 fwdProbeWords", w)
		}
		if wl.knownProbe[w] {
			t.Errorf("%s 不应进 knownProbeWords", w)
		}
	}
}

func TestR57PornEmojiCombo(t *testing.T) {
	// ≥2 个色情暗示 emoji → contentScore +15（MECE P6 结构信号）
	_, reasons, _ := contentScore("🍆🍑 来", nil, 0, false)
	if !hasReason(reasons, "色情暗示emoji") {
		t.Errorf("🍆🍑 组合应命中色情emoji信号，reasons=%v", reasons)
	}
	// 单 emoji / 非色情 emoji 不触发（防正常反应误伤）
	for _, txt := range []string{"👍👍", "🍆", "🥵", "哈哈😂😂"} {
		_, reasons, _ := contentScore(txt, nil, 0, false)
		if hasReason(reasons, "色情暗示emoji") {
			t.Errorf("%s 不应命中色情emoji信号：%v", txt, reasons)
		}
	}
}

func TestR57ContactVariantScores(t *testing.T) {
	// 昵称层：薇信/企鹅号 计分（A1 联系方式变体）
	u, _ := usernameScore("小美薇信")
	if u < 20 {
		t.Errorf("昵称含 薇信 应计 ≥20，got %d", u)
	}
	// 简介层：薇信/加薇/企鹅号 计分
	b, _ := bioScore("联系加薇：xxx")
	if b < 20 {
		t.Errorf("简介含 加薇 应计 ≥20，got %d", b)
	}
	b2, _ := bioScore("企鹅号 12345678")
	if b2 < 20 {
		t.Errorf("简介含 企鹅号 应计 ≥20，got %d", b2)
	}
}

func hasReason(reasons []string, sub string) bool {
	for _, r := range reasons {
		if strings.Contains(r, sub) {
			return true
		}
	}
	return false
}
