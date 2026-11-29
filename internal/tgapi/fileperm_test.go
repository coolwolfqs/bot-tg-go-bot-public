package tgapi

import (
	"os"
	"path/filepath"
	"testing"
)

// 回归测试：os.OpenFile 的权限位只在**新建**文件时生效。
// 若 outbox 是历史遗留的 0644 文件（本机任意用户可读），单纯依赖
// O_CREATE 的 0600 参数并不会收紧它——处罚队列里含 chat/user/原因，
// 会长期对非特权用户可见。appendActionEventLocked 必须显式 Chmod。
func TestAppendActionEventTightensExistingFilePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "action_outbox.jsonl")
	if err := os.WriteFile(path, []byte(""), 0o644); err != nil {
		t.Fatalf("准备文件失败: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("chmod 0644 失败: %v", err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("前置条件不成立: err=%v", err)
	}

	t.Setenv("ACTION_OUTBOX_PATH", path)
	resetActionQueueForTest(path)

	appendActionEventLocked(actionEvent{Op: "done", Key: "regression-key"})

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat 失败: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("既有 0644 文件未被收紧: got %04o, want 0600", got)
	}
}

// 新建文件同样必须是 0600。
func TestAppendActionEventCreatesPrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "action_outbox.jsonl")
	t.Setenv("ACTION_OUTBOX_PATH", path)
	resetActionQueueForTest(path)

	appendActionEventLocked(actionEvent{Op: "done", Key: "new-key"})

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat 失败: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("新建文件权限错误: got %04o, want 0600", got)
	}
}

// 压缩/重写路径曾用 os.Create（0666&~umask=0644）建临时文件再 rename，
// 于是每次队列排空都会把 outbox 重新变成世界可读——这是生产上实际
// 观测到的复现路径（文件被重写后回到 0644）。
func TestCompactActionOutboxCreatesPrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "action_outbox.jsonl")
	t.Setenv("ACTION_OUTBOX_PATH", path)
	resetActionQueueForTest(path)

	actionMu.Lock()
	actionTasks["regression-key"] = &actionTask{
		ChatID: -100, UserID: 1, Type: ActionType("ban"), CreatedAt: 1, NextAt: 1,
	}
	actionMu.Unlock()

	compactActionOutbox()

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat 失败: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("压缩后文件权限错误: got %04o, want 0600", got)
	}
}
