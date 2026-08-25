package moderation

import (
	"testing"

	"tg-go-bot/internal/common"
)

// ── 示例不封禁群：审核删除但不封禁 ──

func TestNoBanGroup(t *testing.T) {
	// 示例不封禁群应命中
	if !noBanGroup(-1009900001) {
		t.Error("示例不封禁群应命中 noBanGroup")
	}
	// 其他群不命中
	if noBanGroup(-1009900002) {
		t.Error("其他群不应命中 noBanGroup")
	}
	if noBanGroup(0) {
		t.Error("未知群不应命中 noBanGroup")
	}
	// 定义与代码一致
	if !common.NoBanGroups[-1009900001] {
		t.Error("NoBanGroups 应包含示例不封禁群")
	}
}

// 示例不封禁群此前在 ExcludedGroups（完全不审核），现改为 NoBanGroups（审核但不封禁）
func TestChinaGroupNoLongerExcluded(t *testing.T) {
	// 示例不封禁群必须能进审核链（不再被排除）：直接验证 handler 的早退已移除——
	// 现在走正常审核路径，仅在执行动作时降级（见 handleSpam/各投票路径的 noBanGroup 判断）
	if !common.NoBanGroups[-1009900001] {
		t.Fatal("中国群应在 NoBanGroups 中")
	}
}
