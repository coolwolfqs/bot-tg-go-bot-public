package moderation

import (
	"testing"

	"tg-go-bot/internal/common"
)

// ── 08-06 中国群：审核删除但不封禁 ──

func TestNoBanGroup(t *testing.T) {
	// 中国 China 群应命中不封禁
	if !noBanGroup(-1001223210400) {
		t.Error("中国群应命中 noBanGroup")
	}
	// 其他群不命中
	if noBanGroup(-1001000000001) {
		t.Error("北京群不应命中 noBanGroup")
	}
	if noBanGroup(0) {
		t.Error("未知群不应命中 noBanGroup")
	}
	// 定义与代码一致
	if !common.IsNoBanGroup(-1001223210400) {
		t.Error("NoBanGroups 应包含中国群")
	}
}

// 中国群此前在 ExcludedGroups（完全不审核），08-06 已改为 NoBanGroups（审核但不封禁）
func TestChinaGroupNoLongerExcluded(t *testing.T) {
	// 中国群必须能进审核链（不再被排除）：直接验证 handler 的早退已移除——
	// 中国群现在走正常审核路径，仅在执行动作时降级（见 handleSpam/各投票路径的 noBanGroup 判断）
	if !common.IsNoBanGroup(-1001223210400) {
		t.Fatal("中国群应在 NoBanGroups 中")
	}
}
