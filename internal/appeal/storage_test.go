package appeal

import (
	"encoding/json"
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

// ── R113 A1：解封计数（防滥用上限）落盘可靠性 ──
//
// 背景：appeal_data.json 此前是"直接覆盖写活文件 + 忽略解析错误"，
// 崩溃/磁盘满导致半截 JSON 时，防滥用上限（MaxAppealCount=3）会被静默归零。
// 以下用例锁定修复后的四条保证：原子写、截断可抢救、备份可回退、
// 彻底不可读时 fail-closed（绝不归零放行）。

// restoreAppealStorage 还原包级计数状态，避免污染同包其它用例（含 -count=N 重跑）。
func restoreAppealStorage() {
	appealMu.Lock()
	appealCount = map[int64]int{}
	appealPath = ""
	appealStorageDegraded = false
	appealMu.Unlock()
}

// newAppealStorageDir 让 appeal_data.json 落在独立临时目录，并注册状态还原。
func newAppealStorageDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CONFIG_PATH", filepath.Join(dir, "config.json"))
	restoreAppealStorage()
	t.Cleanup(restoreAppealStorage)
	return dir
}

// reloadAppealStorage 模拟进程重启：清空内存计数与路径缓存，触发重新加载。
func reloadAppealStorage() {
	appealMu.Lock()
	appealCount = map[int64]int{}
	appealPath = ""
	appealStorageDegraded = false
	appealMu.Unlock()
}

func writeAppealFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAppealCountPersistsAtomically(t *testing.T) {
	dir := newAppealStorageDir(t)
	uid := int64(88001)
	if got := IncAppealCount(uid); got != 1 {
		t.Fatalf("首次计数应为 1, got %d", got)
	}
	if got := IncAppealCount(uid); got != 2 {
		t.Fatalf("第二次计数应为 2, got %d", got)
	}

	path := filepath.Join(dir, "appeal_data.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("计数应已落盘: %v", err)
	}
	var m map[string]int
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("落盘内容应为合法 JSON（原子写不得留下半截文件）: %v", err)
	}
	if m[strconv.FormatInt(uid, 10)] != 2 {
		t.Fatalf("落盘计数错误: %v", m)
	}
	if _, err := os.Stat(path + appealCountBakSuffix); err != nil {
		t.Fatalf("每次落盘应刷新备份快照: %v", err)
	}

	reloadAppealStorage()
	if got := GetAppealCount(uid); got != 2 {
		t.Fatalf("重启后计数应保持 2, got %d", got)
	}
}

func TestAppealCountSurvivesTruncatedFile(t *testing.T) {
	dir := newAppealStorageDir(t)
	// 模拟写入中断留下的半截 JSON：尾部条目缺失，已写出的完整条目应被抢救。
	writeAppealFile(t, filepath.Join(dir, "appeal_data.json"), `{"88002": 3, "88003": 1`)
	reloadAppealStorage()

	if got := GetAppealCount(88002); got != 3 {
		t.Fatalf("截断文件中已写出的计数应被抢救（不得归零）: got %d", got)
	}
	if got := GetAppealCount(88003); got != 1 {
		t.Fatalf("截断文件中已写出的计数应被抢救（不得归零）: got %d", got)
	}
	if appealStorageDegraded {
		t.Fatal("抢救成功时不应进入 degraded")
	}
}

func TestAppealCountRecoversFromBackupWhenCorrupt(t *testing.T) {
	dir := newAppealStorageDir(t)
	path := filepath.Join(dir, "appeal_data.json")
	writeAppealFile(t, path, "not-json{{{")
	writeAppealFile(t, path+appealCountBakSuffix, `{"88004": 2}`)
	reloadAppealStorage()

	if got := GetAppealCount(88004); got != 2 {
		t.Fatalf("主文件损坏时应从备份恢复计数, got %d", got)
	}
	if appealStorageDegraded {
		t.Fatal("备份可用时不应进入 degraded")
	}
}

func TestAppealCountDegradesClosedWhenUnrecoverable(t *testing.T) {
	dir := newAppealStorageDir(t)
	writeAppealFile(t, filepath.Join(dir, "appeal_data.json"), "corrupted-beyond-repair")
	reloadAppealStorage()

	if got := GetAppealCount(88005); got != MaxAppealCount {
		t.Fatalf("计数不可信时必须 fail-closed（返回上限而不是 0）, got %d", got)
	}
	if msg, ok := preAppealCheck(88005); ok {
		t.Fatalf("计数不可信时申诉应转人工而不是放行: %s", msg)
	}
}
