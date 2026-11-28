package whitelist

// R125：数据写入护栏在 whitelist 的**最小副本**（架构约束要求 whitelist 零内部依赖，
// 不能 import internal/common）。行为与 canonical 实现 `internal/common.GuardTestWrite`
// 一致；各包单测保证不分叉。whitelist.json 位于生产数据目录，必须受保护。

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	whitelistProdDataDirDefault = "/opt/tg-unban-bot"
	whitelistProdDirEnv         = "TG_BOT_PROD_DATA_DIR"
	whitelistAllowProdEnv       = "TG_BOT_ALLOW_PROD_WRITES_IN_TESTS"
)

func whitelistProductionDataDirs() []string {
	dirs := []string{whitelistProdDataDirDefault}
	if raw := strings.TrimSpace(os.Getenv(whitelistProdDirEnv)); raw != "" {
		for _, part := range strings.Split(raw, string(os.PathListSeparator)) {
			if p := strings.TrimSpace(part); p != "" {
				dirs = append(dirs, p)
			}
		}
	}
	return dirs
}

func whitelistIsProductionDataPath(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return false
	}
	for _, dir := range whitelistProductionDataDirs() {
		dir = filepath.Clean(dir)
		if clean == dir || strings.HasPrefix(clean, dir+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

func guardProdWriteAt(path string, isTest bool) error {
	if !isTest || !whitelistIsProductionDataPath(path) {
		return nil
	}
	if strings.TrimSpace(os.Getenv(whitelistAllowProdEnv)) == "1" {
		log.Printf("[数据保护] ⚠️ 逃生口 %s=1 已启用：测试进程允许写生产路径 %s", whitelistAllowProdEnv, path)
		return nil
	}
	log.Printf("[数据保护] 拒绝写入生产路径（测试进程）: %s —— 未设置隔离数据路径（见 R125）", path)
	return fmt.Errorf("refusing production data write in test binary: %s", path)
}

func guardProdWrite(path string) error {
	return guardProdWriteAt(path, testing.Testing())
}
