package moderation

import (
	"strings"
	"testing"
	"time"

	"tg-go-bot/internal/common"
)

func restoreDefaultKeywordAC(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		patterns := make([]common.KeywordHit, 0, len(common.KeywordPatterns))
		for _, pattern := range common.KeywordPatterns {
			patterns = append(patterns, common.KeywordHit{
				Pattern:    pattern.Pattern,
				Category:   pattern.Category,
				Confidence: pattern.Confidence,
			})
		}
		common.ReloadKeywordAC(patterns)
	})
}

func TestProfileScoresUseHighConfidenceHotKeywords(t *testing.T) {
	restoreDefaultKeywordAC(t)
	common.ReloadKeywordAC([]common.KeywordHit{
		{Pattern: "profilehotmatch", Category: "ad", Confidence: 0.90},
		{Pattern: "profileweakmatch", Category: "ad", Confidence: 0.85},
	})

	nameScore, nameReasons := usernameScore("昵称 profilehotmatch")
	if nameScore < 20 || !strings.Contains(strings.Join(nameReasons, " "), "热更新高置信关键词") {
		t.Fatalf("昵称应使用热更新高置信词作为复核信号: score=%d reasons=%v", nameScore, nameReasons)
	}
	bioRisk, bioReasons := bioScore("profilehotmatch")
	if bioRisk < 15 || bioRisk >= 20 || !strings.Contains(strings.Join(bioReasons, " "), "热更新高置信关键词") {
		t.Fatalf("简介强词应计入低档联合分而非单独越过直接处置线: score=%d reasons=%v", bioRisk, bioReasons)
	}
	if weakNameScore, _ := usernameScore("昵称 profileweakmatch"); weakNameScore != 0 {
		t.Fatalf("0.85 词不应进入资料页强词信号: score=%d", weakNameScore)
	}
	if weakBioScore, _ := bioScore("profileweakmatch"); weakBioScore != 0 {
		t.Fatalf("0.85 词不应单独提高简介资料页分数: score=%d", weakBioScore)
	}
}

func TestCachedBioHighConfidenceKeywordNeedsReview(t *testing.T) {
	restoreDefaultKeywordAC(t)
	common.ReloadKeywordAC([]common.KeywordHit{{Pattern: "profilehotmatch", Category: "ad", Confidence: 0.90}})

	const userID int64 = 881234567
	bioMu.Lock()
	previous, existed := bioCache[userID]
	bioCache[userID] = bioEntry{text: "profilehotmatch", ts: time.Now().Unix(), ok: true}
	bioMu.Unlock()
	t.Cleanup(func() {
		bioMu.Lock()
		defer bioMu.Unlock()
		if existed {
			bioCache[userID] = previous
		} else {
			delete(bioCache, userID)
		}
	})

	if !cachedBioNeedsReview(userID) {
		t.Fatal("缓存简介命中热更新高置信词时不应被本地快放行绕过")
	}
}

func TestShouldVoteAfterGarbageProfileSignal(t *testing.T) {
	cases := []struct {
		name     string
		history  []string
		bio      string
		bScore   int
		wantVote bool
	}{
		{"首条乱码+低档 t.me 简介", []string{"hellol"}, "t.me/example", 15, true},
		{"常见问候不升级", []string{"hello"}, "t.me/example", 15, false},
		{"无联系入口不升级", []string{"hellol"}, "普通个人介绍", 15, false},
		{"分数不足不升级", []string{"hellol"}, "t.me/example", 14, false},
		{"直接处置档不重复走投票", []string{"hellol"}, "t.me/example", 20, false},
		{"多条历史不扩大范围", []string{"hellol", "again"}, "t.me/example", 15, false},
	}
	for _, tc := range cases {
		if got := shouldVoteAfterGarbageProfileSignal(tc.history, tc.bio, tc.bScore); got != tc.wantVote {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.wantVote)
		}
	}
}

func TestFullDisplayNameAndOpaqueTailHandleAreBothScored(t *testing.T) {
	displayName := moderationDisplayName("清风", "个人开课")
	if displayName != "清风 个人开课" {
		t.Fatalf("display name = %q", displayName)
	}
	userName := moderationUserName("清风", "个人开课", "uvblrxpamrqn3830")
	if userName != "清风 个人开课 (@uvblrxpamrqn3830)" {
		t.Fatalf("moderation name = %q", userName)
	}
	score, reasons := usernameScore(userName)
	if score < 60 {
		t.Fatalf("姓字段引流词与尾号不透明串应形成联合信号: score=%d reasons=%v", score, reasons)
	}
	if !containsOwnName("我是清风个人开课，欢迎交流", displayName, "uvblrxpamrqn3830") {
		t.Fatal("自我引流检测应使用完整显示名")
	}
}

func TestProfileReviewWorthItDoesNotTurnNetworkFailureIntoContentEvidence(t *testing.T) {
	cases := []struct {
		name                  string
		text                  string
		histLen               int
		newcomer              bool
		uScore, cScore        int
		repeatCount           int
		isForward, wantReview bool
	}{
		{name: "普通长句", text: "今天天气不错适合出去走走", histLen: 1, wantReview: false},
		{name: "有历史的普通短句", text: "来人", histLen: 2, repeatCount: 1, wantReview: false},
		{name: "老账号首条普通短句", text: "来人", histLen: 1, newcomer: false, wantReview: false},
		{name: "弱纯字母信号", text: "hello", histLen: 1, cScore: 15, newcomer: true, wantReview: false},
		{name: "新号首轮非白名单短句", text: "石八", histLen: 1, newcomer: true, wantReview: true},
		{name: "账号强信号", text: "正常聊天", histLen: 2, uScore: 25, wantReview: true},
		{name: "内容结构强信号", text: "正常聊天", histLen: 2, cScore: 25, wantReview: true},
		{name: "真实重复", text: "正常聊天", histLen: 2, repeatCount: 2, wantReview: true},
		{name: "转发", text: "正常聊天", histLen: 2, isForward: true, wantReview: true},
		{name: "已知试探短词", text: "稳定", histLen: 2, wantReview: true},
	}
	for _, tc := range cases {
		got := profileReviewWorthIt(tc.text, tc.histLen, tc.newcomer, tc.uScore, tc.cScore, tc.repeatCount, tc.isForward)
		if got != tc.wantReview {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.wantReview)
		}
	}
}

func TestFailedProfileCacheHasExplicitUnavailableStatus(t *testing.T) {
	userID := int64(881234568)
	bioMu.Lock()
	previous, existed := bioCache[userID]
	bioCache[userID] = bioEntry{text: "", ts: time.Now().Unix(), ok: false}
	bioMu.Unlock()
	t.Cleanup(func() {
		bioMu.Lock()
		defer bioMu.Unlock()
		if existed {
			bioCache[userID] = previous
		} else {
			delete(bioCache, userID)
		}
	})

	if got := cachedBioStatus(userID); got != bioStatusNetworkUnavailable {
		t.Fatalf("legacy failed cache must remain unavailable, got %q", got)
	}
	if _, found := cachedBio(userID); !found {
		t.Fatal("unavailable result should remain cached for the failure TTL")
	}
}
