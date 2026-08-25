package moderation

import (
	"strings"
	"testing"
	"time"
)

// SimHash: 近似文本指纹相似，不同文本指纹远离
func TestSimHashSimilarity(t *testing.T) {
	base := "本群停用，来这里搜索想要的资源🔞👉 @example_search_group"
	variants := []string{
		"本群停用，来这里搜索想要的资源🔞👉 @example_search_group", // 精确
		"本群停用 来这里搜索想要的资源 @example_search_group",   // 去 emoji/箭头
		"本群已停用，来这里搜索想要的资源👉 @example_search_group", // 改一字
		"本群停用，想要资源来这里搜索 @example_search_group",    // 调序
		"🔞本群停用，来搜索想要资源 @example_search_group",     // 前缀 emoji
	}
	different := "今天天气不错，适合出去走走，大家周末愉快"

	baseFP := simhash(base)
	diffFP := simhash(different)

	for _, v := range variants {
		d := hammingDistance(baseFP, simhash(v))
		if d > 8 {
			t.Errorf("变体「%s」与原文距离 %d > 8，应近似", v, d)
		}
	}
	if d := hammingDistance(baseFP, diffFP); d < 20 {
		t.Errorf("不同文本距离 %d < 20，应远离", d)
	}
}

// 垃圾指纹库: 添加后近似命中
func TestSpamFingerprintStore(t *testing.T) {
	s := newSpamFingerprintStore(16)
	base := "专业调教 收M 听话的来"
	s.add(simhash(base))

	if !s.match(simhash("专业调教 收M 听话的来"), 8) {
		t.Error("精确指纹应命中")
	}
	if !s.match(simhash("专业调教 收M 听话来"), 8) {
		t.Error("近似变体应命中")
	}
	if s.match(simhash("今天天气不错，适合出去走走"), 8) {
		t.Error("不同文本不应命中")
	}
}

// 判定缓存: 命中/过期
func TestVerdictCache(t *testing.T) {
	c := newVerdictCache(64, time.Hour)
	if _, _, ok := c.get("测试消息"); ok {
		t.Error("空缓存不应命中")
	}
	c.put("测试消息", "ad", 0.95)
	if cat, conf, ok := c.get("测试消息"); !ok || cat != "ad" || conf < 0.9 {
		t.Errorf("缓存应命中 ad/0.95, got %s %.2f %v", cat, conf, ok)
	}
	// 短文本不入缓存
	c.put("在", "ad", 0.9)
	if _, _, ok := c.get("在"); ok {
		t.Error("短文本不应入缓存")
	}
}

// SimHash 性能: 1000 次哈希 + 匹配
func TestSimHashPerf(t *testing.T) {
	text := "本群停用，来这里搜索想要的资源🔞👉 @example_search_group，快来加入吧"
	start := time.Now()
	for i := 0; i < 1000; i++ {
		simhash(text + string(rune('a'+i%26)))
	}
	cost := time.Since(start)
	t.Logf("1000 次 SimHash: %v (单次 %v)", cost, cost/1000)
	if cost > 500*time.Millisecond {
		t.Errorf("SimHash 太慢: %v", cost)
	}
}

// 联合测试: 变体拦截链路（指纹库 → 命中）
func TestVariantBlockChain(t *testing.T) {
	// 模拟：第一条垃圾入库，变体后续命中
	base := "本群停用，来这里搜索想要的资源🔞👉 @example_search_group"
	addSpamFingerprint(base)

	variant := "本群停用了，想要资源来这里搜索👉 @example_search_group"
	if !isSimilarToKnownSpam(variant) {
		t.Errorf("变体「%s」应命中垃圾指纹库", variant)
	}
	if isSimilarToKnownSpam(strings.Repeat("你好", 20)) {
		t.Error("正常文本不应命中指纹库")
	}
}
