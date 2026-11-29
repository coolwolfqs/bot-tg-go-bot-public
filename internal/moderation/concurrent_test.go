package moderation

import (
	"sync"
	"testing"
)

// ═══ R37 并发压力：history / fpStore / 跨群表（重构后共享状态） ═══
// 验证惰性过期 + 定时清扫 + 分桶回退后的并发安全（-race 下运行）。

func TestHistoryConcurrentStress(t *testing.T) {
	historyMu.Lock()
	history = map[[2]int64]*histEntry{}
	historyMu.Unlock()

	var wg sync.WaitGroup
	const workers = 8
	const iters = 2000
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				cid := int64(-1000 - w)
				uid := int64(50000 + (w*iters+i)%40000)
				addToHistory(cid, uid, "并发消息")
				_ = getHistory(cid, uid)
				_ = countRepeats(cid, uid, "并发消息")
			}
		}(w)
	}
	wg.Wait()

	// 并发 + 清扫（写/读/删三路交叉）
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				CleanExpiredHistory()
			}
		}()
	}
	wg.Wait()
}

func TestFingerprintStoreConcurrentStress(t *testing.T) {
	fpMu.Lock()
	fpStore = newSpamFingerprintStore(512)
	fpMu.Unlock()

	var wg sync.WaitGroup
	const workers = 8
	const iters = 2000
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				fp := simhash("并发垃圾样本变体" + string(rune('a'+i%26)))
				fpMu.Lock()
				fpStore.add(fp)
				fpMu.Unlock()
				fpMu.Lock()
				_ = fpStore.match(fp, 8)
				fpMu.Unlock()
			}
		}(w)
	}
	wg.Wait()
}

func TestCrossGroupConcurrentStress(t *testing.T) {
	crossGroupMu.Lock()
	crossGroupSeen = map[int64]map[int64]int64{}
	crossGroupMu.Unlock()

	var wg sync.WaitGroup
	const workers = 8
	const iters = 1500
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				uid := int64(70000 + (w*iters+i)%50000)
				cid := int64(-1000 - (i % 5))
				recordCrossGroupShort(uid, cid)
				_ = crossGroupActive(uid)
			}
		}(w)
	}
	wg.Wait()
}
