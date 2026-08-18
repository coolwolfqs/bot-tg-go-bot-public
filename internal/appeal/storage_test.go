package appeal

import (
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"tg-go-bot/internal/common"
)

// ── 08-06 申诉状态持久化（重启不丢，修复卡在选择群组页面） ──

// resetAppealState 清空内存会话并重置加载 once（模拟重启）
func resetAppealState() {
	appealsMu.Lock()
	appeals = map[int64]*common.UserAppeal{}
	appealsMu.Unlock()
	appealStateOnce = sync.Once{}
}

func TestAppealStatePersistRoundTrip(t *testing.T) {
	dir := t.TempDir()
	appealStatePath = filepath.Join(dir, "appeal_state.json")
	resetAppealState()

	// 写入一个进行中的会话（选群后、确认前）
	setAppeal(424242, &common.UserAppeal{State: common.StateConfirm, Action: "unban", TargetCID: -100123, TargetName: "测试群"})

	// 模拟重启：清空内存 + 重置 once，重新加载
	resetAppealState()
	state := getAppeal(424242)
	if state == nil {
		t.Fatal("重启后应恢复申诉会话")
	}
	if state.State != common.StateConfirm || state.Action != "unban" || state.TargetCID != -100123 || state.TargetName != "测试群" {
		t.Fatalf("恢复的会话字段错误: %+v", state)
	}
	clearAppeal(424242)
}

func TestAppealStateTTL(t *testing.T) {
	dir := t.TempDir()
	appealStatePath = filepath.Join(dir, "appeal_state.json")
	resetAppealState()

	setAppeal(55555, &common.UserAppeal{State: common.StateGroup, Action: "unmute"})
	// 覆盖持久化文件为过期会话（31 分钟前，TTL 30 分钟）
	expired := `{"55555":{"state":"group","action":"unmute","ts":` + strconv.FormatInt(time.Now().Add(-31*time.Minute).Unix(), 10) + `}}`
	if err := os.WriteFile(appealStateFile(), []byte(expired), 0o644); err != nil {
		t.Fatal(err)
	}

	resetAppealState()
	if state := getAppeal(55555); state != nil {
		t.Fatal("过期会话不应恢复")
	}
}

// ── 08-06 防滥用：速率限制 / 尝试上限 / 封禁冷却 ──

func TestAppealRateLimit(t *testing.T) {
	appealRateMu.Lock()
	appealRateTimes = nil
	appealRateMu.Unlock()
	// 连续取 maxAppealPerMin 次应全部立即通过
	for i := 0; i < maxAppealPerMin; i++ {
		waitAppealRateSlot()
	}
	appealRateMu.Lock()
	n := len(appealRateTimes)
	appealRateMu.Unlock()
	if n != maxAppealPerMin {
		t.Fatalf("窗口应累计 %d 次, got %d", maxAppealPerMin, n)
	}
	// 清理
	appealRateMu.Lock()
	appealRateTimes = nil
	appealRateMu.Unlock()
}

func TestAppealAttemptLimit(t *testing.T) {
	attemptMu.Lock()
	attemptTs = map[int64][]int64{}
	attemptMu.Unlock()
	// 前 maxAttemptsPerDay 次允许
	for i := 0; i < maxAttemptsPerDay; i++ {
		if !allowAppealAttempt(888) {
			t.Fatalf("第%d次应允许", i+1)
		}
	}
	// 超限拒绝
	if allowAppealAttempt(888) {
		t.Fatal("超过上限应拒绝")
	}
	// 不同用户隔离
	if !allowAppealAttempt(999) {
		t.Fatal("不同用户不应受限")
	}
	// 清理
	attemptMu.Lock()
	attemptTs = map[int64][]int64{}
	attemptMu.Unlock()
}

func TestAppealQueueBounded(t *testing.T) {
	// 队列容量固定
	if cap(appealExecCh) != appealQueueSize {
		t.Fatalf("队列容量应为 %d, got %d", appealQueueSize, cap(appealExecCh))
	}
}
