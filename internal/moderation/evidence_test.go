package moderation

import (
	"strings"
	"testing"
	"time"

	"tg-go-bot/internal/common"
)

func TestParseAIResponseKeepsReasonAndOrigin(t *testing.T) {
	result := parseAIResponse(`模型前缀 {"category":"ad","confidence":0.91,"reason":"包含私聊引流和联系方式等广告特征"} 模型后缀`)
	if result == nil {
		t.Fatal("parseAIResponse returned nil")
	}
	if result.Origin != "ai" {
		t.Fatalf("origin=%q, want ai", result.Origin)
	}
	if result.Reason != "包含私聊引流和联系方式等广告特征" {
		t.Fatalf("reason=%q was not retained", result.Reason)
	}
}

func TestAIEvidenceIsMarkedAndEscaped(t *testing.T) {
	ev := aiEvidence(&common.AnalysisResult{
		Category: "porn",
		Origin:   "ai",
		Reason:   `模型返回 <b>敏感</b> & 需复核`,
	})
	notice := buildModerationNotice("⚠️ <b>自动审核</b>", "已禁言", "<用户>", "porn", ev, false)

	for _, want := range []string{"判定来源：<b>AI 判定</b>", "类别：色情内容", "AI 原因：模型返回 &lt;b&gt;敏感&lt;/b&gt; &amp; 需复核"} {
		if !strings.Contains(notice, want) {
			t.Fatalf("notice missing %q:\n%s", want, notice)
		}
	}
	if strings.Contains(notice, "模型返回 <b>") {
		t.Fatal("AI reason was not HTML escaped")
	}
	if !strings.Contains(notice, "用户：&lt;用户&gt;") {
		t.Fatal("user name was not HTML escaped")
	}
}

func TestAIFallbackIsNotClaimedAsAI判定(t *testing.T) {
	ev := aiEvidence(&common.AnalysisResult{
		Category: "ad",
		Origin:   "ai_fallback",
		Reason:   "AI 服务不可用，按降级策略进入人工投票",
	})
	if ev.Source != evidenceSourceFallback {
		t.Fatalf("source=%q, want %q", ev.Source, evidenceSourceFallback)
	}
	if strings.Contains(ev.Source, "AI 判定") {
		t.Fatalf("fallback source must not claim a completed AI judgment: %q", ev.Source)
	}
	notice := buildModerationNotice("⚠️ <b>自动审核</b>", "已禁言", "tester", "ad", ev, false)
	if !strings.Contains(notice, "判定来源：<b>AI 降级规则</b>") || !strings.Contains(notice, "依据：AI 服务不可用") {
		t.Fatalf("fallback notice does not expose the degraded rule path:\n%s", notice)
	}
	if strings.Contains(notice, "AI 原因：") {
		t.Fatalf("fallback notice must not present a model reason:\n%s", notice)
	}
}

func TestKeywordEvidenceUsesNativeSpoilerAndEscapesTerm(t *testing.T) {
	ev := keywordEvidence(&common.AnalysisResult{
		Category:     "ad",
		Origin:       "keyword",
		MatchedTerms: []string{"<命中词>&"},
	})
	notice := buildModerationNotice("⚠️ <b>自动审核</b>", "已禁言", "tester", "ad", ev, false)

	if !strings.Contains(notice, "判定来源：<b>本地关键词规则</b>") {
		t.Fatalf("missing keyword source:\n%s", notice)
	}
	if !strings.Contains(notice, "依据：命中违禁词（广告推广）") {
		t.Fatalf("missing keyword reason:\n%s", notice)
	}
	if !strings.Contains(notice, "<tg-spoiler>命中词：&lt;命中词&gt;&amp;</tg-spoiler>") {
		t.Fatalf("keyword term is not safely hidden:\n%s", notice)
	}
	if strings.Contains(notice, "<tg-spoiler>命中词：<命中词>") {
		t.Fatal("raw keyword content escaped the spoiler renderer")
	}
}

func TestDeriveSpamEvidenceDoesNotInventAI(t *testing.T) {
	ev := deriveSpamEvidence("没有本地命中词的消息", "ad", 0)
	if strings.Contains(ev.Source, "AI") || strings.Contains(ev.Reason, "AI") {
		t.Fatalf("legacy rule evidence must not claim AI: %+v", ev)
	}
}

func TestVoteMessageSpoilersKeywordSample(t *testing.T) {
	const text = "约炮"
	if localKeywordMatch(normalizeForDetection(text)) == nil {
		t.Skip("the configured keyword list no longer contains the regression sample")
	}
	rendered := renderVoteMessageText(text)
	if !strings.Contains(rendered, "<tg-spoiler><code>") {
		t.Fatalf("keyword vote sample should be hidden: %s", rendered)
	}
}

func TestCachedEvidenceRoundTrip(t *testing.T) {
	cache := newVerdictCache(4, time.Hour)
	ev := moderationEvidence{
		Source:       evidenceSourceAI,
		Reason:       "包含引流联系方式",
		MatchedTerms: []string{"命中词"},
	}
	cache.put("一条缓存文案", "ad", 0.91, ev)
	category, confidence, got, ok := cache.getWithEvidence("一条缓存文案")
	if !ok || category != "ad" || confidence != 0.91 {
		t.Fatalf("cache result=(%q,%.2f,%v)", category, confidence, ok)
	}
	if got.Source != ev.Source || got.Reason != ev.Reason || len(got.MatchedTerms) != 1 || got.MatchedTerms[0] != "命中词" {
		t.Fatalf("cached evidence=%+v, want %+v", got, ev)
	}
	got.MatchedTerms[0] = "changed"
	_, _, reread, ok := cache.getWithEvidence("一条缓存文案")
	if !ok || reread.MatchedTerms[0] != "命中词" {
		t.Fatal("cache evidence slice was not isolated from caller mutation")
	}
}
