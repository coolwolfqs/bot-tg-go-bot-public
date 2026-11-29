package admin

import (
	"os"
	"testing"
	"time"
)

// tolerantTempDir 返回自管临时目录，清理时容忍后台 worker 的迟到写入。
//
// R117：`t.TempDir()` 的内置清理在测试结束瞬间做 RemoveAll，而动作/删除队列 worker
// 可能仍在向该目录落盘，导致偶发 `TempDir RemoveAll cleanup: directory not empty`
// （与 blackbox harness 早先修过的是同一类竞态，这里用同款"重试清理"处理）。
func tolerantTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "tgadm-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 20; i++ {
			if err := os.RemoveAll(dir); err == nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	return dir
}
