package common

// R125：数据写入护栏（事故驱动，见 docs/INCIDENT-20261019-APPEAL-DATA.md）。
//
// 事故：一次**测试进程**没有设置 CONFIG_PATH，`initAppealStorage()` 回落到硬编码生产默认
// 路径 `/opt/tg-unban-bot/appeal_data.json`，把生产文件覆盖成测试数据。
// 根因是系统性的：所有 store 的路径都是"硬编码生产默认 + 环境变量覆盖"，任何测试进程忘记
// 设置变量就具备写生产的能力。
//
// 本文件提供两个**写入口护栏**：测试二进制（testing.Testing()）试图写生产数据目录时
// **fail closed**——记一条明确日志并返回错误，调用方据此跳过写入（绝不写坏数据）。
// 非测试进程完全不受影响（GuardTestWrite 直接返回 nil）。
//
// 逃生口：TG_BOT_ALLOW_PROD_WRITES_IN_TESTS=1（供刻意做的集成测试），命中也只放行并**显式告警**。
//
// 生产目录认知：默认 /opt/tg-unban-bot；可用 TG_BOT_PROD_DATA_DIR（可写多个，用 os.PathListSeparator 分隔）覆盖。

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// DefaultProductionDataDir 生产数据目录（与所有 store 的硬编码默认一致）。
const DefaultProductionDataDir = "/opt/tg-unban-bot"

// allowProdWritesInTestsEnv 逃生口（显式集成测试用；必须记为告警）。
const allowProdWritesInTestsEnv = "TG_BOT_ALLOW_PROD_WRITES_IN_TESTS"

// prodDataDirEnvOverride 覆盖"生产目录认知"（用于单测注入假生产目录）。
const prodDataDirEnvOverride = "TG_BOT_PROD_DATA_DIR"

// productionDataDirs 返回当前认定的生产数据目录列表（默认值 + env 覆盖，均去重）。
func productionDataDirs() []string {
	dirs := []string{DefaultProductionDataDir}
	if raw := strings.TrimSpace(os.Getenv(prodDataDirEnvOverride)); raw != "" {
		for _, part := range strings.Split(raw, string(os.PathListSeparator)) {
			if p := strings.TrimSpace(part); p != "" {
				dirs = append(dirs, p)
			}
		}
	}
	seen := make(map[string]bool, len(dirs))
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		clean := filepath.Clean(d)
		if seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

// isProductionDataPath 报告 path 是否落在某个生产数据目录内（含目录本身）。
func isProductionDataPath(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	clean := filepath.Clean(path)
	// 相对路径无法判断 → 视为非生产（生产路径都是绝对的）。
	if !filepath.IsAbs(clean) {
		return false
	}
	for _, dir := range productionDataDirs() {
		if clean == dir {
			return true
		}
		if strings.HasPrefix(clean, dir+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

// allowProdWritesInTests 报告逃生口是否已启用。
func allowProdWritesInTests() bool {
	return strings.TrimSpace(os.Getenv(allowProdWritesInTestsEnv)) == "1"
}

// guardTestWriteAt 是护栏的**纯判定**（便于确定性单测；isTest 由调用方注入）：
//   - 非测试进程 → nil（生产行为完全不变）；
//   - 测试进程 + 非生产路径 → nil；
//   - 测试进程 + 生产路径 + 逃生口 → nil（并打告警）；
//   - 测试进程 + 生产路径 → 错误（并打"拒绝写入生产路径"日志）。
func guardTestWriteAt(path string, isTest bool) error {
	if !isTest {
		return nil
	}
	if !isProductionDataPath(path) {
		return nil
	}
	if allowProdWritesInTests() {
		log.Printf("[数据保护] ⚠️ 逃生口 %s=1 已启用：测试进程允许写生产路径 %s（仅限刻意集成测试）", allowProdWritesInTestsEnv, path)
		return nil
	}
	log.Printf("[数据保护] 拒绝写入生产路径（测试进程）: %s —— 未设置隔离数据路径（见 R125 / remote-go.sh）", path)
	return fmt.Errorf("refusing production data write in test binary: %s (set an isolated data path, or %s=1 for deliberate integration tests)", path, allowProdWritesInTestsEnv)
}

// GuardTestWrite 是护栏的**生产入口**：测试二进制写生产数据目录时返回错误。
func GuardTestWrite(path string) error {
	return guardTestWriteAt(path, testing.Testing())
}

// GuardedWriteFile 是 os.WriteFile 的护栏版本：被拒时不写文件并返回错误（fail closed）。
func GuardedWriteFile(path string, data []byte, perm os.FileMode) error {
	if err := GuardTestWrite(path); err != nil {
		return err
	}
	return os.WriteFile(path, data, perm)
}

// GuardedOpenFile 是 os.OpenFile 的护栏版本。只拦截**写模式**（含 O_WRONLY/O_RDWR/O_CREATE/O_TRUNC）；
// 只读打开不拦截（读生产数据不造成事故，且事故记录需要读取）。
func GuardedOpenFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	writeMode := flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0
	if writeMode {
		if err := GuardTestWrite(path); err != nil {
			return nil, err
		}
	}
	return os.OpenFile(path, flag, perm)
}
