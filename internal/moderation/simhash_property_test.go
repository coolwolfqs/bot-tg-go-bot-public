package moderation

import (
	"math/rand"
	"testing"
)

// ═══ SimHash 指纹库 属性测试（08-09 复查：5.3 分桶回退后加永久护栏） ═══
//
// 角度：等价性 + 召回率属性——指纹库的 match 必须与暴力全量比较**完全一致**
// （100% 召回），且对库内/近似/远离三类输入行为正确。
// 历史：5.3 分桶索引在汉明距离=8 边界丢失召回（实测 99.58%），等价性测试当场失败
// → 回退线性扫描。本测试锁定该属性，防止未来任何「省比较」优化再次牺牲召回。

// bruteForceMatch 测试内独立实现的暴力基准（与实现无关，防自证循环）
func bruteForceMatch(fps []uint64, fp uint64, threshold int) bool {
	for _, known := range fps {
		if hammingDistance(fp, known) <= threshold {
			return true
		}
	}
	return false
}

func TestSimHashEquivalenceBrute(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	const trials = 20000
	const storeSize = 300

	s := newSpamFingerprintStore(storeSize)
	var fps []uint64
	for i := 0; i < storeSize; i++ {
		fp := rng.Uint64()
		s.add(fp)
		fps = append(fps, fp)
	}

	// 1) 变体族：随机扰动 0-8 bit（近似变体，应命中）
	for i := 0; i < trials; i++ {
		base := fps[rng.Intn(storeSize)]
		q := base
		for j := 0; j < rng.Intn(9); j++ {
			q ^= 1 << uint(rng.Intn(64))
		}
		if expected := bruteForceMatch(fps, q, 8); s.match(q, 8) != expected {
			t.Fatalf("变体族等价性破坏: match=%v brute=%v", s.match(q, 8), expected)
		}
	}

	// 2) 远离族：全随机查询（应不误命中）
	fp := 0
	for i := 0; i < trials; i++ {
		q := rng.Uint64()
		expected := bruteForceMatch(fps, q, 8)
		if got := s.match(q, 8); got != expected {
			t.Fatalf("远离族等价性破坏: match=%v brute=%v", got, expected)
		}
		if got := s.match(q, 8); got {
			fp++
		}
	}

	// 3) 库内精确指纹必须命中
	for _, f := range fps {
		if !s.match(f, 8) {
			t.Fatal("库内精确指纹必须命中")
		}
	}

	// 4) FIFO 截断后一致性（滑动窗口语义）
	extra := make([]uint64, storeSize+50)
	for i := range extra {
		extra[i] = rng.Uint64()
		s.add(extra[i])
	}
	// 截断后剩余 = 最后 storeSize 条
	fps = append(fps, extra...)
	fps = fps[len(fps)-storeSize:]
	for i := 0; i < 5000; i++ {
		q := rng.Uint64()
		if expected := bruteForceMatch(fps, q, 8); s.match(q, 8) != expected {
			t.Fatalf("截断后等价性破坏")
		}
	}
	t.Logf("等价性全通过（变体/远离/精确/截断四族）")
}

// 距离≤8 变体召回率必须 100%（拦截=封禁，召回不可妥协）
func TestSimHashRecallRequirement(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	s := newSpamFingerprintStore(200)
	fps := make([]uint64, 0, 200)
	for i := 0; i < 200; i++ {
		fp := rng.Uint64()
		s.add(fp)
		fps = append(fps, fp)
	}
	miss := 0
	total := 0
	for d := 0; d <= 8; d++ {
		for i := 0; i < 2000; i++ {
			base := fps[rng.Intn(200)]
			q := base
			bits := rng.Perm(64)[:d]
			for _, b := range bits {
				q ^= 1 << uint(b)
			}
			if hammingDistance(q, base) != d {
				t.Fatal("构造错误")
			}
			total++
			if !s.match(q, 8) {
				miss++
			}
		}
	}
	t.Logf("距离 0-8 变体召回率: %.4f%% (%d/%d)", float64(total-miss)/float64(total)*100, total-miss, total)
	if miss > 0 {
		t.Fatalf("距离≤8 变体存在漏检 %d 条 — 召回必须 100%%（5.3 分桶曾在此处失败被回退）", miss)
	}
}
