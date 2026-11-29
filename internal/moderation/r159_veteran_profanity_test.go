package moderation

import (
	"strings"
	"testing"
)

func TestR159VeteranKeywordDirectBanShield(t *testing.T) {
	// 1. 干净老群友（非新号、历史≥5、无前科、昵称/简介干净、无链接/handle）→ 触发护盾（跳过直封交 AI 复核）
	if !shouldShieldVeteranKeywordDirectBan(6, false, false, false, false, 0, 1, "这鸡巴天气冷死了，海淀附近有啥好吃的", false) {
		t.Fatal("干净老群友发日常吐槽/脏话应触发免直封护盾")
	}

	// 2. 新号 / 历史不足 / 有前科 / 转发 / 规避字符 / 昵称可疑 / 简介可疑 / 带外链或 @handle → 均不得触发护盾
	cases := []struct {
		name           string
		histLen        int
		newcomer       bool
		adJudged       bool
		forwarded      bool
		hasEvasion     bool
		uScore         int
		repeatCount    int
		text           string
		bioNeedsReview bool
	}{
		{"newcomer", 8, true, false, false, false, 0, 1, "正常文本", false},
		{"short_history", 4, false, false, false, false, 0, 1, "正常文本", false},
		{"ad_judged", 10, false, true, false, false, 0, 1, "正常文本", false},
		{"forwarded", 10, false, false, true, false, 0, 1, "正常文本", false},
		{"evasion", 10, false, false, false, true, 0, 1, "正常文本", false},
		{"suspicious_nick", 10, false, false, false, false, 25, 1, "正常文本", false},
		{"repeat_spam", 10, false, false, false, false, 0, 2, "正常文本", false},
		{"with_link", 10, false, false, false, false, 0, 1, "看这里 https://t.me/spam", false},
		{"with_handle", 10, false, false, false, false, 0, 1, "联系 @spammer123", false},
		{"suspicious_bio", 10, false, false, false, false, 0, 1, "正常文本", true},
	}
	for _, tc := range cases {
		if shouldShieldVeteranKeywordDirectBan(tc.histLen, tc.newcomer, tc.adJudged, tc.forwarded, tc.hasEvasion, tc.uScore, tc.repeatCount, tc.text, tc.bioNeedsReview) {
			t.Errorf("%s 不应触发老群友免直封护盾", tc.name)
		}
	}
}

func TestR159FastPromptIncludesVeteranPriorAndProfanityGuidance(t *testing.T) {
	hist := []string{"今天晚高峰地铁好挤", "国贸那边新开了家拉面", "哈哈我也觉得", "周末去爬香山吗", "下周应该降温了"}
	prompt := buildCompactFastPromptWithProfile("北京老张", "", "这jb天气真冷啊", hist, nil,
		0, 0, nil, nil, 1, false, 0, 0, 0, false, false, 0, nil, false, false, false)
	if !strings.Contains(prompt, "正向信任信号") {
		t.Fatalf("活跃老成员快速提示应包含正向信任信号: %s", prompt)
	}
	if !strings.Contains(prompt, "粗口/口癖脏话") {
		t.Fatalf("快速提示应明确区分口癖脏话与色情招嫖: %s", prompt)
	}
}
