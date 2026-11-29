package common

import (
	"sync"
	"testing"
)

// ═══ R38 并发压力：群审核开关（common.GroupPrefs） ═══
// 验证重构后状态归一到 common 的并发安全（-race 下运行）。

func TestGroupPrefsConcurrentStress(t *testing.T) {
	resetPrefs()
	var wg sync.WaitGroup
	const workers = 16
	const iters = 2000

	// 并发写（不同群）+ 并发读
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			cid := int64(-100000 - w)
			for i := 0; i < iters; i++ {
				SetModeration(cid, i%2 == 0)
				_ = IsModerationEnabled(cid)
				_ = IsModerationEnabled(int64(-200000 - i%100))
			}
		}(w)
	}
	wg.Wait()
}

// R38 持久化并发：写开关的同时周期落盘不得竞态
func TestGroupPrefsPersistConcurrent(t *testing.T) {
	resetPrefs()
	tmp := t.TempDir() + "/gs.json"
	groupStatePathForTest = tmp
	defer func() { groupStatePathForTest = "" }()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			SetModeration(int64(-100000+i%50), i%2 == 0)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			FlushGroupState()
		}
	}()
	wg.Wait()
}
