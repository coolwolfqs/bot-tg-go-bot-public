package main

import (
	"errors"
	"strings"
	"testing"

	"tg-go-bot/internal/controlapi"
)

// 说明：原 TestNextBackoff（指数退避序列 3s→6s→…→30s 封顶）已删除——
// pollUpdatesLoop 的退避为内联实现（1s 起倍增、30s 封顶，polling.go），
// nextBackoff 助手在本代码树任何版本中均不存在，该测试从未可编译（残留）。

// TestLoadAlertChatID 告警目标解析：未配置=0，非法=0，合法=解析值
func TestLoadAlertChatID(t *testing.T) {
	t.Setenv("ALERT_CHAT_ID", "")
	if got := loadAlertChatID(); got != 0 {
		t.Errorf("未配置应返回 0, got %d", got)
	}
	t.Setenv("ALERT_CHAT_ID", "abc")
	if got := loadAlertChatID(); got != 0 {
		t.Errorf("非法值应返回 0, got %d", got)
	}
	t.Setenv("ALERT_CHAT_ID", "100000001")
	if got := loadAlertChatID(); got != 100000001 {
		t.Errorf("合法值应返回 100000001, got %d", got)
	}
}

// TestPollingHealthDebounce R151：单次/两次 GetUpdates 超时仅标 warning（不判离线），
// 连续失败 ≥3 次才判 degraded（离线）。
func TestPollingHealthDebounce(t *testing.T) {
	controlapi.ResetComponentHealthForTest()
	t.Cleanup(controlapi.ResetComponentHealthForTest)

	err := errors.New("context deadline exceeded")
	for attempt := 1; attempt < pollingDegradedThreshold; attempt++ {
		status, detail := pollingHealthForFailure(attempt, err)
		if status != "warning" {
			t.Fatalf("第 %d 次失败应为 warning，got %q", attempt, status)
		}
		if !strings.Contains(detail, "瞬时失败") {
			t.Fatalf("第 %d 次失败 detail 异常: %q", attempt, detail)
		}
	}

	status, detail := pollingHealthForFailure(pollingDegradedThreshold, err)
	if status != "degraded" {
		t.Fatalf("第 %d 次连续失败应为 degraded，got %q", pollingDegradedThreshold, status)
	}
	if !strings.Contains(detail, "连续失败") {
		t.Fatalf("连续失败 detail 异常: %q", detail)
	}
}

func TestResolveUpdateOffsetPath(t *testing.T) {
	t.Setenv("UPDATE_OFFSET_PATH", "")
	t.Setenv("CONFIG_PATH", "/var/lib/tg-bot-staging/config.json")
	if got := resolveUpdateOffsetPath(); got != "/var/lib/tg-bot-staging/update_offset.txt" {
		t.Fatalf("应跟随 CONFIG_PATH 同目录, got %q", got)
	}
	t.Setenv("UPDATE_OFFSET_PATH", "/tmp/custom_offset.txt")
	if got := resolveUpdateOffsetPath(); got != "/tmp/custom_offset.txt" {
		t.Fatalf("应优先 UPDATE_OFFSET_PATH, got %q", got)
	}
}
