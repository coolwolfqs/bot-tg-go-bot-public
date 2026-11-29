package moderation

import (
	"strings"
	"testing"

	"tg-go-bot/internal/common"
)

// 回归：卖号/接码广告（TG号 + 国家码价格列表，常放图片 caption）
// 必须被关键词 + 内容评分捕获；正常消息零误伤。
func TestAccountSaleDetection(t *testing.T) {
	ad := "🔥TG号：+1美国0.2，+95缅甸0.2，+880孟加拉0.2，+57哥伦比亚0.2，+234尼日利亚0.3"
	kw := localKeywordMatch(ad)
	if kw == nil || kw.Confidence < 0.85 {
		t.Fatalf("关键词未命中: %+v", kw)
	}
	cScore, _, _ := contentScore(ad, kw, 0, false)
	if cScore < 50 {
		t.Fatalf("内容评分过低: %d", cScore)
	}

	// 纯国家码结构（不带 TG号 词）也应加分
	if s := accountSaleScore("出售：+1美国0.2 +95缅甸0.3 +234尼日利亚0.2"); s < 40 {
		t.Fatalf("国家码结构未命中: %d", s)
	}

	// 正常消息不误伤
	normal := "今天天气不错，适合出去走走"
	if c, _, _ := contentScore(normal, localKeywordMatch(normal), 0, false); c >= 50 {
		t.Fatalf("正常消息误伤: %d", c)
	}
}

func TestAccountSaleKeywordsExist(t *testing.T) {
	found := map[string]bool{}
	for _, p := range common.KeywordPatterns {
		found[strings.ToLower(p.Pattern)] = true
	}
	for _, w := range []string{"tg号", "成品号", "接码", "卡商", "买号", "卖号", "号出售"} {
		if !found[w] {
			t.Errorf("缺少关键词: %s", w)
		}
	}
}
