package moderation

import (
	"testing"
	"time"
)

func TestCrossGroupNoBanRiskMemoryAndEscalation(t *testing.T) {
	resetNoBanRiskForTest()
	t.Cleanup(resetNoBanRiskForTest)

	chinaChat := int64(-1001223210400)   // NoBan 群（中国 China）
	beijingChat := int64(-1001000000001) // 正常托管群（北京）
	userID := int64(998877)

	// 1. 初始无记录 -> 0 分
	if boost, _ := crossGroupNoBanRiskBoost(userID, beijingChat); boost != 0 {
		t.Fatalf("初始应无跨群加权, got %d", boost)
	}

	// 2. 在中国群仅触发 1 次普通警告 -> 不触发冷却，且暂不对他群加权（防单次误报波及他群）
	cd, _, _ := recordNoBanViolation(userID, chinaChat, false)
	if cd != 0 {
		t.Fatalf("单次普通警告不应触发冷却禁言, got %s", cd)
	}
	if boost, _ := crossGroupNoBanRiskBoost(userID, beijingChat); boost != 0 {
		t.Fatalf("单次普通警告不应触发跨群加权, got %d", boost)
	}

	// 3. 在中国群第 2 次普通警告 -> 他群获得 +20 跨群风险加权；中国群自身不重复加权
	cd, _, _ = recordNoBanViolation(userID, chinaChat, false)
	if cd != 0 {
		t.Fatalf("第 2 次普通警告不应触发冷却禁言, got %s", cd)
	}
	if boost, reason := crossGroupNoBanRiskBoost(userID, beijingChat); boost != 20 || reason == "" {
		t.Fatalf("2 次 NoBan 违规后他群应加权 20, got %d (%q)", boost, reason)
	}
	if boost, _ := crossGroupNoBanRiskBoost(userID, chinaChat); boost != 0 {
		t.Fatalf("NoBan 群自身不应叠加跨群加权, got %d", boost)
	}

	// 4. 在中国群 10 分钟内第 3 次违规 -> 触发 15 分钟轻量冷却禁言 + 他群加权升至 +30
	cd, burst, _ := recordNoBanViolation(userID, chinaChat, false)
	if cd != noBanCooldownFirst || burst != 3 {
		t.Fatalf("10 分钟内第 3 次违规应触发 15m 冷却禁言, got cd=%s burst=%d", cd, burst)
	}
	if boost, _ := crossGroupNoBanRiskBoost(userID, beijingChat); boost != 30 {
		t.Fatalf("3 次 NoBan 违规后他群应加权 30, got %d", boost)
	}

	// 5. 冷却期内再发消息 -> 不重复下发冷却禁言
	cd, _, _ = recordNoBanViolation(userID, chinaChat, true)
	if cd != 0 {
		t.Fatalf("冷却期内不应重复触发冷却禁言, got %s", cd)
	}

	// 6. 16 分钟后（仍在 24h 内，首次冷却到期）再次短时高频复犯 -> 升级为 30 分钟冷却禁言
	base := time.Now().Add(16 * time.Minute)
	noBanRiskNow = func() time.Time { return base }
	cd, _, _ = recordNoBanViolation(userID, chinaChat, true)
	if cd != 0 {
		t.Fatalf("新窗口第 1 次高置信不应立刻冷却, got %s", cd)
	}
	cd, _, _ = recordNoBanViolation(userID, chinaChat, true)
	if cd != noBanCooldownRepeat {
		t.Fatalf("24h 内第二次冷却应升级为 30m, got %s", cd)
	}

	// 7. 申诉解封后彻底清零
	clearNoBanRiskMemory(userID)
	if boost, _ := crossGroupNoBanRiskBoost(userID, beijingChat); boost != 0 {
		t.Fatalf("解封清理后跨群加权应归零, got %d", boost)
	}
}

func TestNoBanSingleHighConfGrantsCrossGroupBoostWithoutMute(t *testing.T) {
	resetNoBanRiskForTest()
	t.Cleanup(resetNoBanRiskForTest)

	chinaChat := int64(-1001223210400)
	shenzhenChat := int64(-1001475516724)
	userID := int64(887766)

	// 在中国群命中 1 次高置信广告（仅删+通知，未禁言）→ 不立刻禁言，但流窜深圳群首条即带 +20 风险加权
	cd, _, _ := recordNoBanViolation(userID, chinaChat, true)
	if cd != 0 {
		t.Fatalf("单次高置信在 NoBan 群不应立刻冷却禁言, got %s", cd)
	}
	if boost, _ := crossGroupNoBanRiskBoost(userID, shenzhenChat); boost != 20 {
		t.Fatalf("单次高置信后他群应获 +20 风险加权, got %d", boost)
	}

	// 10 分钟内第 2 次高置信 -> 立刻触发 15 分钟冷却止血
	cd, _, _ = recordNoBanViolation(userID, chinaChat, true)
	if cd != noBanCooldownFirst {
		t.Fatalf("10 分钟内第 2 次高置信应触发 15m 冷却禁言, got %s", cd)
	}
}
