package moderation

import (
	"testing"
	"time"
)

func TestFamilyClusterDetectsClonesAndExemptsVeterans(t *testing.T) {
	resetFamilyClusterForTest()
	resetNoBanRiskForTest()
	ResetAdJudgedForTest()
	t.Cleanup(func() {
		resetFamilyClusterForTest()
		resetNoBanRiskForTest()
		ResetAdJudgedForTest()
	})

	// 1. 单个马甲命中高置信拦截 → 不触发家族警戒（需 ≥2 不同账号）
	recordFamilySpamHit(7001, "小十七49.9 果料 萝莉 (@yf1qylck12)")
	if matched, _, _ := checkFamilyClusterAlert(7003, "小十七49.9 果料 萝莉 (@sm8pvle2osr5)", 1); matched {
		t.Fatal("仅 1 个账号命中时不应触发家族警戒")
	}

	// 2. 第 2 个同家族马甲（昵称略微变形但共享核心词根）命中 → 激活家族警戒
	recordFamilySpamHit(7002, "嫩妹 小十七萝莉网课49.9 (@namln1kvfcrq)")
	matched, skel, clones := checkFamilyClusterAlert(7003, "小十七49.9 果料 萝莉 (@sm8pvle2osr5)", 1)
	if !matched || skel == "" || clones < 2 {
		t.Fatalf("第 3 个同家族马甲应立即命中家族警戒, got matched=%v skel=%q clones=%d", matched, skel, clones)
	}

	// 3. 老群友（历史 ≥10 且无违规）即使昵称碰巧相似也必须豁免
	if matched, _, _ := checkFamilyClusterAlert(7004, "小十七49.9 果料 萝莉", 12); matched {
		t.Fatal("老群友必须豁免家族集群拦截")
	}

	// 4. 短昵称（<4 字）不建档、不误伤
	recordFamilySpamHit(8001, "小明123")
	recordFamilySpamHit(8002, "小明456")
	if matched, _, _ := checkFamilyClusterAlert(8003, "小明789", 0); matched {
		t.Fatal("短普通昵称不应触发家族集群拦截")
	}

	// 5. 超过 60 分钟自动过期
	familyClusterNow = func() time.Time { return time.Now().Add(65 * time.Minute) }
	if matched, _, _ := checkFamilyClusterAlert(7005, "小十七49.9 果料 萝莉", 0); matched {
		t.Fatal("60 分钟后家族警戒应过期")
	}
}
