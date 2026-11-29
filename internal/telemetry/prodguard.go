package telemetry

// R125：数据写入护栏在 telemetry 的**最小副本**（telemetry 是零内部依赖的基础设施包，
// 不能 import internal/common）。行为与 canonical 实现 `internal/common.GuardTestWrite`
// 一致；两侧单测保证不分叉。events.jsonl 位于生产数据目录，必须受保护。

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	telemetryProdDataDirDefault = "/opt/tg-unban-bot"
	telemetryProdDirEnv         = "TG_BOT_PROD_DATA_DIR"
	telemetryAllowProdEnv       = "TG_BOT_ALLOW_PROD_WRITES_IN_TESTS"
)

func telemetryProductionDataDirs() []string {
	dirs := []string{telemetryProdDataDirDefault}
	if raw := strings.TrimSpace(os.Getenv(telemetryProdDirEnv)); raw != "" {
		for _, part := range strings.Split(raw, string(os.PathListSeparator)) {
			if p := strings.TrimSpace(part); p != "" {
				dirs = append(dirs, p)
			}
		}
	}
	return dirs
}

func telemetryIsProductionDataPath(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return false
	}
	for _, dir := range telemetryProductionDataDirs() {
		dir = filepath.Clean(dir)
		if clean == dir || strings.HasPrefix(clean, dir+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

func guardProdWriteAt(path string, isTest bool) error {
	if !isTest || !telemetryIsProductionDataPath(path) {
		return nil
	}
	if strings.TrimSpace(os.Getenv(telemetryAllowProdEnv)) == "1" {
		log.Printf("[数据保护] ⚠️ 逃生口 %s=1 已启用：测试进程允许写生产路径 %s", telemetryAllowProdEnv, path)
		return nil
	}
	log.Printf("[数据保护] 拒绝写入生产路径（测试进程）: %s —— 未设置隔离数据路径（见 R125）", path)
	return fmt.Errorf("refusing production data write in test binary: %s", path)
}

func guardProdWrite(path string) error {
	return guardProdWriteAt(path, testing.Testing())
}

func guardedOpenFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0 {
		if err := guardProdWrite(path); err != nil {
			return nil, err
		}
	}
	return os.OpenFile(path, flag, perm)
}
