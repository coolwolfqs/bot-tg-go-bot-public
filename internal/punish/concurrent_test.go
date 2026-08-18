package punish

import (
	"sync"
	"testing"
)

// ═══ R38 并发压力：惩罚域状态（封禁冷却 + 警告计数） ═══
// 验证状态从 moderation 迁出后，punish 自持状态在并发下安全（-race）。

func TestPunishConcurrentStress(t *testing.T) {
	ResetWarnForTest()
	var wg sync.WaitGroup
	const workers = 8
	const iters = 400

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				uid := int64(100000 + (w*iters+i)%8000)
				RecordBan(uid)
				_ = BanCooldownRemaining(uid)
				BumpWarnCount(uid)
				_ = WarnCount(uid)
			}
		}(w)
	}
	wg.Wait()
}

// 并发写 + 落盘（warn_state）不得竞态
func TestPunishPersistConcurrent(t *testing.T) {
	ResetWarnForTest()
	t.Setenv("WARN_STATE_PATH", t.TempDir()+"/warn.json")

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			BumpWarnCount(int64(300000 + i%200))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			saveWarnState()
		}
	}()
	wg.Wait()
}
