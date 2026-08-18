package punish

import (
	"encoding/json"
	"testing"
	"time"
)

// ── 08-06 自动警告计数：多次删除+警告 → 升级封禁 ──

func resetWarnCounts() {
	warnMu.Lock()
	warnCounts = map[string]warnEntry{}
	warnDirty = false
	warnMu.Unlock()
}


func TestBumpWarnCount(t *testing.T) {
	resetWarnCounts()
	// 初始 0
	if n := WarnCount(12345); n != 0 {
		t.Fatalf("初始应为 0, got %d", n)
	}
	// 累计
	for i := 1; i <= 3; i++ {
		if n := BumpWarnCount(12345); n != i {
			t.Fatalf("第%d次应返回 %d, got %d", i, i, n)
		}
	}
	if n := WarnCount(12345); n != 3 {
		t.Fatalf("应为 3, got %d", n)
	}
	// 不同用户隔离
	if n := WarnCount(99999); n != 0 {
		t.Fatalf("不同用户应隔离, got %d", n)
	}
}

func TestWarnEscalationThreshold(t *testing.T) {
	resetWarnCounts()
	// 2 次未达阈值
	BumpWarnCount(777)
	BumpWarnCount(777)
	if WarnCount(777) >= WarnBanThreshold {
		t.Fatal("2 次不应达到封禁阈值")
	}
	// 第 3 次达到
	if n := BumpWarnCount(777); n < WarnBanThreshold {
		t.Fatalf("第 3 次应达到阈值, got %d", n)
	}
	if WarnCount(777) < WarnBanThreshold {
		t.Fatal("warnCount 应 >= 阈值")
	}
}

func TestWarnWindowReset(t *testing.T) {
	resetWarnCounts()
	// 窗口内计数
	BumpWarnCount(555)
	if WarnCount(555) != 1 {
		t.Fatal("窗口内应计数")
	}
	// 模拟窗口过期：直接改 LastTs 为 72h 前
	warnMu.Lock()
	e := warnCounts["w:555"]
	e.LastTs -= int64(warnWindow/time.Second) + 10
	warnCounts["w:555"] = e
	warnMu.Unlock()
	if n := WarnCount(555); n != 0 {
		t.Fatalf("窗口过期应清零, got %d", n)
	}
	if n := BumpWarnCount(555); n != 1 {
		t.Fatalf("过期后重新计数应为 1, got %d", n)
	}
}

func TestWarnStatePersistRoundTrip(t *testing.T) {
	resetWarnCounts()
	// 直接验证 JSON 序列化/反序列化往返
	BumpWarnCount(111)
	BumpWarnCount(111)

	warnMu.Lock()
	f := warnStateFile{Users: warnCounts}
	data, err := json.Marshal(f)
	warnMu.Unlock()
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}

	warnMu.Lock()
	warnCounts = map[string]warnEntry{}
	warnMu.Unlock()
	var f2 warnStateFile
	if err := json.Unmarshal(data, &f2); err != nil {
		t.Fatalf("反序列化失败: %v", err)
	}
	warnMu.Lock()
	for k, v := range f2.Users {
		warnCounts[k] = v
	}
	warnMu.Unlock()
	if n := WarnCount(111); n != 2 {
		t.Fatalf("往返后应为 2, got %d", n)
	}
}
