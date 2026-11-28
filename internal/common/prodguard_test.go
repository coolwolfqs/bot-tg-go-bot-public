package common

// R125：数据写入护栏单测（确定性；四种场景 + 负向对照由 CHANGES-BOT 记录）。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ① 测试模式下对"假生产目录"写入被拒且文件不被创建/修改。
func TestGuardTestWriteRejectsTestWritesToProductionDir(t *testing.T) {
	prodDir := t.TempDir()
	t.Setenv(prodDataDirEnvOverride, prodDir)
	t.Setenv(allowProdWritesInTestsEnv, "")

	target := filepath.Join(prodDir, "appeal_data.json")
	if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(target)

	if err := guardTestWriteAt(target, true); err == nil {
		t.Fatal("测试进程写生产目录应被拒绝")
	} else if !strings.Contains(err.Error(), "refusing production data write") {
		t.Fatalf("拒绝错误应可识别: %v", err)
	}
	// 通过护栏写入口实际写入：必须失败且文件不变。
	if err := GuardedWriteFile(target, []byte("hacked"), 0o600); err == nil {
		t.Fatal("GuardedWriteFile 应拒绝写生产目录")
	}
	after, _ := os.ReadFile(target)
	if string(before) != string(after) {
		t.Fatalf("生产文件不得被修改: %q -> %q", before, after)
	}
	// 共享原子写原语（绝大多数 store 的落盘入口）同样必须被拒。
	if err := AtomicWriteFile(target, []byte("hacked2"), 0o600); err == nil {
		t.Fatal("AtomicWriteFile 应拒绝写生产目录")
	}
	if raw, _ := os.ReadFile(target); string(raw) != string(before) {
		t.Fatalf("AtomicWriteFile 被拒后生产文件不得改变: %q", raw)
	}
	if f, err := GuardedOpenFile(target, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		f.Close()
		t.Fatal("GuardedOpenFile 应拒绝写模式打开生产目录文件")
	}
	// 目录前缀匹配（子目录同样受保护）。
	if err := guardTestWriteAt(filepath.Join(prodDir, "backups", "x.json"), true); err == nil {
		t.Fatal("生产目录子路径也应被拒绝")
	}
	// 只读打开不拦截（读生产数据不造成事故）。
	if f, err := GuardedOpenFile(target, os.O_RDONLY, 0); err != nil {
		t.Fatalf("只读打开不应被拦截: %v", err)
	} else {
		f.Close()
	}
}

// ② 隔离路径（非生产目录）在测试模式下正常写入。
func TestGuardTestWriteAllowsIsolatedPath(t *testing.T) {
	isolated := filepath.Join(t.TempDir(), "testdata", "appeal_data.json")
	// 目录不存在时走共享原子写原语（会自建目录），这也是各 store 的真实写入路径。
	if err := AtomicWriteFile(isolated, []byte("ok"), 0o600); err != nil {
		t.Fatalf("隔离路径应允许写入: %v", err)
	}
	if raw, err := os.ReadFile(isolated); err != nil || string(raw) != "ok" {
		t.Fatalf("隔离路径写入结果不符: %q err=%v", raw, err)
	}
}

// ③ 逃生口生效（并打印告警）。
func TestGuardTestWriteEscapeHatch(t *testing.T) {
	prodDir := t.TempDir()
	t.Setenv(prodDataDirEnvOverride, prodDir)
	t.Setenv(allowProdWritesInTestsEnv, "1")
	target := filepath.Join(prodDir, "appeal_data.json")
	if err := GuardedWriteFile(target, []byte("deliberate"), 0o600); err != nil {
		t.Fatalf("逃生口启用后应允许写入: %v", err)
	}
	if raw, _ := os.ReadFile(target); string(raw) != "deliberate" {
		t.Fatalf("逃生口写入结果不符: %q", raw)
	}
}

// ④ 非测试进程（isTest=false）完全不受影响：生产路径也照常写。
func TestGuardTestWriteNonTestProcessUnaffected(t *testing.T) {
	prodDir := t.TempDir()
	t.Setenv(prodDataDirEnvOverride, prodDir)
	t.Setenv(allowProdWritesInTestsEnv, "")
	if err := guardTestWriteAt(filepath.Join(prodDir, "appeal_data.json"), false); err != nil {
		t.Fatalf("非测试进程不应被拦截: %v", err)
	}
	// 默认生产目录认知也覆盖。
	if !isProductionDataPath(filepath.Join(DefaultProductionDataDir, "appeal_data.json")) {
		t.Fatal("默认生产目录应被识别为生产路径")
	}
}

// 相对路径/空路径不视为生产路径（避免误拦）。
func TestGuardProductionPathRecognition(t *testing.T) {
	t.Setenv(prodDataDirEnvOverride, "/tmp/fake-prod")
	cases := map[string]bool{
		filepath.Join(DefaultProductionDataDir, "warn_state.json"): true,
		"/tmp/fake-prod/group_state.json":                          true,
		"/tmp/fake-prod/sub/events.jsonl":                          true,
		"/tmp/other/state.json":                                    false,
		"relative/state.json":                                      false,
		"":                                                         false,
	}
	for path, want := range cases {
		if got := isProductionDataPath(path); got != want {
			t.Fatalf("isProductionDataPath(%q)=%v want %v", path, got, want)
		}
	}
}
