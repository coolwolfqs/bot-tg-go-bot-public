package moderation

import (
	"testing"
	"time"
)

func TestR158PersonalChatBioScoring(t *testing.T) {
	// 1. 现网实锤：4 个北京/广州/深圳 情话短句号全部挂着招嫖个人关联频道
	spamProfiles := []struct {
		name     string
		bio      string
		pcTitle  string
		pcUser   string
		minScore int
	}{
		{"Bryan", "", "个人兼职🉑🥰🥰甜甜😘", "xebmdn030", 50},
		{"Grant", "", "个人兼职优优🌹日常生活", "zpynjbrs56", 50},
		{"Sterling", "", "新人兼职👄念念👗👗", "ugjavob906", 50},
		{"Brian", "🚀 Ayudo a mujeres a emprender y generar ingresos desde casa ✨✨", "新人兼职👄念念👗👗", "stream_42gnrnv", 50},
		{"思诺", "思诺的后花园：https://t.me/example_channel 双向：https://t.me/example_bot 私聊： @example_contact", "", "", 50},
	}
	for _, tc := range spamProfiles {
		combined := formatProfileBio(tc.bio, tc.pcTitle, tc.pcUser)
		score, reasons := bioScore(combined)
		if score < tc.minScore {
			t.Errorf("%s 预期画像评分 >= %d，实际 %d (reasons=%v, text=%q)", tc.name, tc.minScore, score, reasons, combined)
		}
	}

	// 2. 防误杀：正常用户挂个人技术/生活频道，不附加 @ 或 t.me 联系方式分，总分必须为 0
	cleanProfiles := []struct {
		bio     string
		pcTitle string
		pcUser  string
	}{
		{"", "个人技术笔记", "mytechblog"},
		{"喜欢摄影与旅行", "北京周末徒步日记", "bjhiking"},
	}
	for _, tc := range cleanProfiles {
		combined := formatProfileBio(tc.bio, tc.pcTitle, tc.pcUser)
		score, reasons := bioScore(combined)
		if score != 0 {
			t.Errorf("正常关联频道不应产生风险分: text=%q score=%d reasons=%v", combined, score, reasons)
		}
	}
}

func TestR158EmojiAddWeChatCampaignRisk(t *testing.T) {
	for _, s := range []string{"特➕✌🏻", "同城➕✌", "加✌聊", "北京➕V"} {
		if !campaignRiskText(s) {
			t.Errorf("隐写加V文案应阻止本地放行: %q", s)
		}
	}
	for _, s := range []string{"晚上吃什么", "好的收到", "哈哈✌🏻"} {
		if campaignRiskText(s) {
			t.Errorf("正常对话不应命中隐写加V规则: %q", s)
		}
	}
}

func TestR158EmptyBioShortTTL(t *testing.T) {
	const uid = int64(999158001)
	bioMu.Lock()
	bioCache[uid] = bioEntry{
		text:   "",
		ts:     time.Now().Add(-31 * time.Minute).Unix(),
		ok:     true,
		status: bioStatusResolved,
	}
	bioMu.Unlock()
	defer func() {
		bioMu.Lock()
		delete(bioCache, uid)
		bioMu.Unlock()
	}()

	if _, found := cachedBioEntry(uid); found {
		t.Fatal("空简介缓存超过 30 分钟后应过期重拉，避免漏检进群后补挂简介/关联频道")
	}
}
