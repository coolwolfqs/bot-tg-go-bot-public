package tgapi

// R125：数据写入护栏在本包的**最小副本**。
//
// 为什么复制而不是 import internal/common：架构约束（scripts/check_architecture.sh）
// 规定 `tgapi` 只允许依赖 `telemetry` + `safego`（R116 起 tgapi 不再依赖 common），
// 而 outbox/DLQ 落在生产数据目录，必须受护栏保护。行为与 canonical 实现
// `internal/common.GuardTestWrite` 一致；两侧单测保证不分叉。

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	tgapiProdDataDirDefault = "/opt/tg-unban-bot"
	tgapiProdDirEnv         = "TG_BOT_PROD_DATA_DIR"
	tgapiAllowProdEnv       = "TG_BOT_ALLOW_PROD_WRITES_IN_TESTS"
)

func tgapiProductionDataDirs() []string {
	dirs := []string{tgapiProdDataDirDefault}
	if raw := strings.TrimSpace(os.Getenv(tgapiProdDirEnv)); raw != "" {
		for _, part := range strings.Split(raw, string(os.PathListSeparator)) {
			if p := strings.TrimSpace(part); p != "" {
				dirs = append(dirs, p)
			}
		}
	}
	return dirs
}

func tgapiIsProductionDataPath(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return false
	}
	for _, dir := range tgapiProductionDataDirs() {
		dir = filepath.Clean(dir)
		if clean == dir || strings.HasPrefix(clean, dir+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

// guardProdWriteAt 纯判定（便于单测注入 isTest）。
func guardProdWriteAt(path string, isTest bool) error {
	if !isTest || !tgapiIsProductionDataPath(path) {
		return nil
	}
	if strings.TrimSpace(os.Getenv(tgapiAllowProdEnv)) == "1" {
		log.Printf("[数据保护] ⚠️ 逃生口 %s=1 已启用：测试进程允许写生产路径 %s", tgapiAllowProdEnv, path)
		return nil
	}
	log.Printf("[数据保护] 拒绝写入生产路径（测试进程）: %s —— 未设置隔离数据路径（见 R125）", path)
	return fmt.Errorf("refusing production data write in test binary: %s", path)
}

// guardProdWrite 生产入口。
func guardProdWrite(path string) error {
	return guardProdWriteAt(path, testing.Testing())
}

// guardedOpenFile 是 os.OpenFile 的护栏版本（只拦截写模式）。
func guardedOpenFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0 {
		if err := guardProdWrite(path); err != nil {
			return nil, err
		}
	}
	return os.OpenFile(path, flag, perm)
}
