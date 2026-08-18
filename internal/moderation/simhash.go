package moderation

import (
	"hash/fnv"
	"math/bits"
)

// ── SimHash 近似重复检测 ─────────────────────────────────
//
// 垃圾号常批量群发近似文案（改几个字/加 emoji/换顺序）规避精确匹配。
// SimHash 把文本压缩成 64 位指纹，汉明距离 ≤ 阈值 → 近似重复。
// 复杂度：O(文本长度) 哈希 + O(指纹库大小) 异或比较，微秒级。
//
// 实现：中文按 2-gram（bigram）分 token，每个 token 哈希 64 位，
// 按位加权累加，符号取位生成指纹。

// simhashToken 文本转 token 列表（中文单字符 + bigram）
// 只保留 CJK/字母/数字（忽略 emoji/符号/空白——变体常在这些地方变化）
func simhashToken(text string) []string {
	runes := []rune(text)
	var clean []rune
	for _, r := range runes {
		if isTokenRune(r) {
			clean = append(clean, r)
		}
	}
	if len(clean) == 0 {
		return nil
	}
	var tokens []string
	for _, r := range clean {
		tokens = append(tokens, string(r))
	}
	for i := 0; i+1 < len(clean); i++ {
		tokens = append(tokens, string(clean[i:i+2]))
	}
	return tokens
}

// isTokenRune 是否保留为特征字符（CJK/字母/数字）
func isTokenRune(r rune) bool {
	if r >= 0x4e00 && r <= 0x9fff {
		return true
	}
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

// simhash 计算文本的 64 位 SimHash 指纹
func simhash(text string) uint64 {
	tokens := simhashToken(text)
	if len(tokens) == 0 {
		return 0
	}
	const bits = 64
	v := make([]int, bits)
	for _, t := range tokens {
		h := fnvHash64(t)
		for i := 0; i < bits; i++ {
			if h&(1<<uint(i)) != 0 {
				v[i]++
			} else {
				v[i]--
			}
		}
	}
	var f uint64
	for i := 0; i < bits; i++ {
		if v[i] > 0 {
			f |= 1 << uint(i)
		}
	}
	return f
}

func fnvHash64(s string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(s))
	return h.Sum64()
}

// hammingDistance 汉明距离（不同位个数）
func hammingDistance(a, b uint64) int {
	return bits.OnesCount64(a ^ b)
}

// ── 垃圾指纹库 ────────────────────────────────────────────
//
// 记录近期拦截的垃圾消息指纹，新消息与库中近似匹配（距离 ≤ 阈值）
// → 判定为垃圾变体。容量有限，先进先出。

type spamFingerprintStore struct {
	fps     []uint64 // 垃圾指纹队列（FIFO）
	texts   []string // 与指纹对应的原文；测试/旧数据可能只有指纹
	maxSize int
}

// ── 08-09 复查（R38 后）：5.3 分桶索引已回退线性扫描 ──
//
// 回退原因（属性测试实锤）：8 张 8-bit 分块索引在汉明距离=8 边界丢失召回
// （实测 99.58% < 100%，等价性测试 TestSimHashBucketEquivalence 失败）——
// 8 个差异位可恰好分布于 8 个分块各 1 位 → 全部分块不同 → 命中桶不含真匹配；
// 且此时桶内通常有无关指纹（candidates>0），「全空回退全量扫描」兜底不触发。
// 数学上：不相交分块 k 个、阈值 T=k 时无法保证召回；要保证需全量扫描 → 优化失效。
//
// 结论：指纹库上限 512，全量线性汉明比较仅 ~2.6µs（50µs 热点路径的 5%），
// 为省这点开销牺牲「近似垃圾变体拦截」的召回不可接受（拦截=封禁）。
// 回退为线性扫描，100% 召回；TestSimHashBucketRecallAtBoundary 作为永久护栏。

func newSpamFingerprintStore(maxSize int) *spamFingerprintStore {
	return &spamFingerprintStore{fps: make([]uint64, 0, maxSize), texts: make([]string, 0, maxSize), maxSize: maxSize}
}

func (s *spamFingerprintStore) add(fp uint64) {
	if len(s.texts) != len(s.fps) {
		s.texts = make([]string, len(s.fps))
	}
	s.fps = append(s.fps, fp)
	s.texts = append(s.texts, "")
	if len(s.fps) > s.maxSize {
		s.fps = s.fps[len(s.fps)-s.maxSize:]
		s.texts = s.texts[len(s.texts)-s.maxSize:]
	}
}

func (s *spamFingerprintStore) addText(text string) {
	if len(s.texts) != len(s.fps) {
		s.texts = make([]string, len(s.fps))
	}
	s.fps = append(s.fps, simhash(text))
	s.texts = append(s.texts, text)
	if len(s.fps) > s.maxSize {
		s.fps = s.fps[len(s.fps)-s.maxSize:]
		s.texts = s.texts[len(s.texts)-s.maxSize:]
	}
}

// match 与库中任一指纹汉明距离 ≤ threshold → 近似垃圾（全量线性，100% 召回）
func (s *spamFingerprintStore) match(fp uint64, threshold int) bool {
	for _, known := range s.fps {
		if hammingDistance(fp, known) <= threshold {
			return true
		}
	}
	return false
}

// matchText adds a lexical-overlap guard to the approximate fingerprint match.
// SimHash alone is intentionally recall-heavy; short natural-language messages
// that share only one topical word with an ad must not inherit a ban decision.
func (s *spamFingerprintStore) matchText(text string, threshold int) bool {
	fp := simhash(text)
	for i, known := range s.fps {
		if hammingDistance(fp, known) > threshold {
			continue
		}
		if i >= len(s.texts) || s.texts[i] == "" {
			return true
		}
		if fingerprintTokenOverlap(text, s.texts[i]) >= 0.45 {
			return true
		}
	}
	return false
}

func fingerprintTokenOverlap(a, b string) float64 {
	aa, bb := map[string]struct{}{}, map[string]struct{}{}
	for _, token := range simhashToken(a) {
		aa[token] = struct{}{}
	}
	for _, token := range simhashToken(b) {
		bb[token] = struct{}{}
	}
	if len(aa) == 0 || len(bb) == 0 {
		return 0
	}
	shared := 0
	for token := range aa {
		if _, ok := bb[token]; ok {
			shared++
		}
	}
	denom := len(aa)
	if len(bb) < denom {
		denom = len(bb)
	}
	return float64(shared) / float64(denom)
}
