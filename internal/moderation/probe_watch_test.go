package moderation

import (
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestProbeWatchLifecycleAndVeteranExemption(t *testing.T) {
	resetProbeWatchForTest()
	resetNoBanRiskForTest()
	ResetAdJudgedForTest()
	t.Cleanup(func() {
		resetProbeWatchForTest()
		resetNoBanRiskForTest()
		ResetAdJudgedForTest()
	})

	chatID := int64(-1001000000001)
	newUser := int64(550001)
	veteranUser := int64(550002)

	// 1. 老群友（历史 ≥10 条且无违规记录）永不进入观察期
	if entered, _ := maybeStartProbeWatch(veteranUser, chatID, false, 12, 30, "在吗", false); entered {
		t.Fatal("老群友不应进入 24h 试探观察期")
	}
	if active, boost, _ := evaluateProbeWatchFollowUp(veteranUser, 12, true, true, false); active || boost != 0 {
		t.Fatalf("老群友不应触发观察期加权, got active=%v boost=%d", active, boost)
	}

	// 2. 新人 + 短句试探 → 静默进入 24h 观察期
	entered, reason := maybeStartProbeWatch(newUser, chatID, true, 1, 0, "在吗", false)
	if !entered || reason == "" {
		t.Fatalf("新人短句试探应进入观察期, got entered=%v reason=%q", entered, reason)
	}
	if !isProbeWatched(newUser) {
		t.Fatal("进入观察期后 isProbeWatched 应为 true")
	}

	// 3. 观察期内后续普通发言 → +15 分
	active, boost, fReason := evaluateProbeWatchFollowUp(newUser, 2, false, false, false)
	if !active || boost != probeWatchBaseBoost || fReason == "" {
		t.Fatalf("观察期后续普通发言应加权 %d, got active=%v boost=%d reason=%q", probeWatchBaseBoost, active, boost, fReason)
	}

	// 4. 观察期内编辑消息/发图/转发 → +25 分
	active, boost, fReason = evaluateProbeWatchFollowUp(newUser, 2, true, true, false)
	if !active || boost != probeWatchHighRiskCarrierBoost {
		t.Fatalf("观察期后续编辑/发图应加权 %d, got active=%v boost=%d reason=%q", probeWatchHighRiskCarrierBoost, active, boost, fReason)
	}

	// 5. 超过 24h 自动过期
	probeWatchNow = func() time.Time { return time.Now().Add(25 * time.Hour) }
	if isProbeWatched(newUser) {
		t.Fatal("超过 24h 后观察期应自动失效")
	}
	if active, _, _ := evaluateProbeWatchFollowUp(newUser, 2, true, false, false); active {
		t.Fatal("过期后不应继续触发观察期加权")
	}
}

func TestShouldUseVisionForTaskOnDemandGating(t *testing.T) {
	resetProbeWatchForTest()
	resetNoBanRiskForTest()
	ResetAdJudgedForTest()
	t.Cleanup(func() {
		resetProbeWatchForTest()
		resetNoBanRiskForTest()
		ResetAdJudgedForTest()
	})

	photoMsg := &tgbotapi.Message{Photo: []tgbotapi.PhotoSize{{FileID: "p1", FileSize: 1024}}}

	// 1. 新号无字图 → 按需调用视觉模型
	ok, _ := shouldUseVisionForTask(&aiTask{
		msg: photoMsg, userID: 6001, text: "[纯图/无caption]", isNewcomer: true, hasPhoto: true,
	})
	if !ok {
		t.Fatal("新号无字图应触发视觉审核")
	}

	// 2. 风险昵称 + 转发图 → 按需调用视觉模型
	ok, _ = shouldUseVisionForTask(&aiTask{
		msg: photoMsg, userID: 6002, text: "看看", uScore: 25, isForward: true, history: []string{"a", "b", "c", "d"}, hasPhoto: true,
	})
	if !ok {
		t.Fatal("风险昵称转发图应触发视觉审核")
	}

	// 3. 处于 24h 试探观察期的新人发无字图 → 按需调用视觉模型
	maybeStartProbeWatch(6003, -1001000000001, true, 1, 0, "你好", false)
	ok, _ = shouldUseVisionForTask(&aiTask{
		msg: photoMsg, userID: 6003, text: "[纯图/无caption]", isNewcomer: false, history: []string{"1", "2", "3"}, hasPhoto: true,
	})
	if !ok {
		t.Fatal("24h 试探观察期内账号发无字图应触发视觉审核")
	}

	// 4. 老群友（历史多、昵称正常、无试探/前科）发普通日常图 → 跳过视觉模型节省成本与延迟
	ok, reason := shouldUseVisionForTask(&aiTask{
		msg: photoMsg, userID: 6004, text: "今天天气真不错拍张风景", isNewcomer: false, uScore: 0, bioScore: 0,
		history: []string{"1", "2", "3", "4", "5"}, hasPhoto: true,
	})
	if ok || reason != "low_risk_veteran_skip" {
		t.Fatalf("老群友普通日常图应跳过视觉审核以控成本, got ok=%v reason=%q", ok, reason)
	}
}
