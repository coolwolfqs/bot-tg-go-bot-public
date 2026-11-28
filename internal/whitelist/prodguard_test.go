package whitelist

// R125：本包护栏副本的行为单测（与 canonical internal/common.GuardTestWrite 对齐）。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProdGuardLocalCopy(t *testing.T) {
	prodDir := t.TempDir()
	t.Setenv("TG_BOT_PROD_DATA_DIR", prodDir)
	t.Setenv("TG_BOT_ALLOW_PROD_WRITES_IN_TESTS", "")
	target := filepath.Join(prodDir, "state.json")
	if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}

	// ① 测试进程 + 生产目录 → 拒绝，文件不变。
	if err := guardProdWriteAt(target, true); err == nil {
		t.Fatal("测试进程写生产目录应被拒绝")
	} else if !strings.Contains(err.Error(), "refusing production data write") {
		t.Fatalf("拒绝错误应可识别: %v", err)
	}
	if raw, _ := os.ReadFile(target); string(raw) != "original" {
		t.Fatalf("被拒后文件不得改变: %q", raw)
	}
	// ② 隔离路径 → 放行。
	if err := guardProdWriteAt(filepath.Join(t.TempDir(), "isolated.json"), true); err != nil {
		t.Fatalf("隔离路径应放行: %v", err)
	}
	// ③ 逃生口 → 放行。
	t.Setenv("TG_BOT_ALLOW_PROD_WRITES_IN_TESTS", "1")
	if err := guardProdWriteAt(target, true); err != nil {
		t.Fatalf("逃生口应放行: %v", err)
	}
	t.Setenv("TG_BOT_ALLOW_PROD_WRITES_IN_TESTS", "")
	// ④ 非测试进程 → 放行。
	if err := guardProdWriteAt(target, false); err != nil {
		t.Fatalf("非测试进程不应被拦截: %v", err)
	}
	// 生产路径识别：默认目录始终在保护列表内。
	if !whitelistIsProductionDataPath(filepath.Join("/opt/tg-unban-bot", "warn_state.json")) {
		t.Fatal("默认生产目录应被识别")
	}
}
