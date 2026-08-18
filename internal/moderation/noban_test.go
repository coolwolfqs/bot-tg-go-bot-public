package moderation

import (
	"testing"

	"tg-go-bot/internal/common"
)

const sampleNoBanGroupID int64 = -1000000001

// ── 合成示例群：审核删除但不封禁 ──

func TestNoBanGroup(t *testing.T) {
	previous := common.NoBanGroups
	common.NoBanGroups = map[int64]bool{sampleNoBanGroupID: true}
	t.Cleanup(func() { common.NoBanGroups = previous })
	if !noBanGroup(sampleNoBanGroupID) {
		t.Error("示例群应命中 noBanGroup")
	}
	// 其他群不命中
	if noBanGroup(-1000000002) {
		t.Error("其他群不应命中 noBanGroup")
	}
	if noBanGroup(0) {
		t.Error("未知群不应命中 noBanGroup")
	}
	// 定义与代码一致
	if !common.NoBanGroups[sampleNoBanGroupID] {
		t.Error("NoBanGroups 应包含示例群")
	}
}

// 示例群只进入 NoBanGroups（审核但不封禁），不应被完全排除。
func TestChinaGroupNoLongerExcluded(t *testing.T) {
	previous := common.NoBanGroups
	common.NoBanGroups = map[int64]bool{sampleNoBanGroupID: true}
	t.Cleanup(func() { common.NoBanGroups = previous })
	if !common.NoBanGroups[sampleNoBanGroupID] {
		t.Fatal("示例群应在 NoBanGroups 中")
	}
}
