package common

import (
	"sync"
	"sync/atomic"
)

// Aho-Corasick 多模式匹配自动机。
//
// 传统做法是每条消息对每个关键词做 strings.Contains（O(关键词数 × 消息长度)），
// 关键词一多检索量线性爆炸。AC 自动机把全部关键词编译成 Trie + 失败指针，
// 单次扫描文本即可同时命中所有关键词，复杂度 O(文本长度 + 命中数)，
// 与关键词数量无关——关键词可以持续增加而不影响性能。

// KeywordHit 一次匹配命中的关键词
type KeywordHit struct {
	Pattern    string
	Category   string
	Confidence float64
}

// acNode AC 自动机节点
type acNode struct {
	next   map[rune]int // 转移表（按 rune 转移，支持中文）
	fail   int          // 失败指针
	output []int        // 该节点命中的模式索引
}

// ACAutomaton 自动机（构建后只读，可并发使用）
type ACAutomaton struct {
	nodes    []acNode
	patterns []KeywordHit
}

// NewACAutomaton 由关键词列表构建自动机（一次性构建，可复用）
func NewACAutomaton(patterns []KeywordHit) *ACAutomaton {
	// The compiled catalogue is immutable; callers may safely retain their input
	// slice without being able to change a live matcher behind its lock.
	patterns = append([]KeywordHit(nil), patterns...)
	a := &ACAutomaton{patterns: patterns}
	a.nodes = []acNode{{next: make(map[rune]int)}}

	// 1. 构建 Trie
	for idx, p := range patterns {
		if p.Pattern == "" {
			continue
		}
		node := 0
		for _, r := range p.Pattern {
			nxt, ok := a.nodes[node].next[r]
			if !ok {
				a.nodes = append(a.nodes, acNode{next: make(map[rune]int)})
				nxt = len(a.nodes) - 1
				a.nodes[node].next[r] = nxt
			}
			node = nxt
		}
		a.nodes[node].output = append(a.nodes[node].output, idx)
	}

	// 2. BFS 构建失败指针
	queue := make([]int, 0, len(a.nodes))
	for _, nxt := range a.nodes[0].next {
		a.nodes[nxt].fail = 0
		queue = append(queue, nxt)
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for r, nxt := range a.nodes[cur].next {
			queue = append(queue, nxt)
			// 沿 fail 链找第一个有 r 转移的节点
			f := a.nodes[cur].fail
			for f != 0 {
				if nf, ok := a.nodes[f].next[r]; ok {
					f = nf
					break
				}
				f = a.nodes[f].fail
			}
			if f == 0 {
				if nf, ok := a.nodes[0].next[r]; ok {
					f = nf
				}
			}
			a.nodes[nxt].fail = f
			// 继承 fail 节点的输出（后缀命中）
			a.nodes[nxt].output = append(a.nodes[nxt].output, a.nodes[f].output...)
		}
	}
	return a
}

// Search 扫描文本，返回所有命中的关键词（每个模式最多一次）
func (a *ACAutomaton) Search(text string) []KeywordHit {
	if len(a.nodes) == 0 {
		return nil
	}
	seen := make(map[int]bool, 4)
	var hits []KeywordHit
	node := 0
	for _, r := range text {
		// 沿失败指针找到可转移状态
		for node != 0 {
			if _, ok := a.nodes[node].next[r]; ok {
				break
			}
			node = a.nodes[node].fail
		}
		if nxt, ok := a.nodes[node].next[r]; ok {
			node = nxt
		}
		// 输出该状态及其 fail 链上的所有命中
		for _, idx := range a.nodes[node].output {
			if !seen[idx] {
				seen[idx] = true
				hits = append(hits, a.patterns[idx])
			}
		}
	}
	return hits
}

// keywordAC 全局关键词自动机（init 时由 KeywordPatterns 构建；08-09 支持热加载重建）
var (
	acMu            sync.RWMutex
	keywordAC       *ACAutomaton
	keywordRevision atomic.Uint64
)

func init() {
	ReloadKeywordAC(defaultKeywordPatterns())
}

// defaultKeywordPatterns 内置默认关键词（types.go KeywordPatterns）
func defaultKeywordPatterns() []KeywordHit {
	kws := make([]KeywordHit, 0, len(KeywordPatterns))
	for _, p := range KeywordPatterns {
		kws = append(kws, KeywordHit{Pattern: p.Pattern, Category: p.Category, Confidence: p.Confidence})
	}
	return kws
}

// ReloadKeywordAC 用新词表重建自动机并原子替换（08-09 词表热加载：
// 构建 ~ms 级，替换后 Search 立即生效，零重启）
func ReloadKeywordAC(patterns []KeywordHit) {
	ac := NewACAutomaton(patterns)
	acMu.Lock()
	keywordAC = ac
	keywordRevision.Add(1)
	acMu.Unlock()
}

// KeywordCatalogRevision increments whenever the active matcher is replaced.
func KeywordCatalogRevision() uint64 { return keywordRevision.Load() }

// SearchKeywords 用全局自动机扫描文本，返回命中关键词列表（O(文本长度)）
func SearchKeywords(text string) []KeywordHit {
	acMu.RLock()
	ac := keywordAC
	acMu.RUnlock()
	if ac == nil {
		return nil
	}
	return ac.Search(text)
}

// KeywordCatalogSnapshot returns the exact active pattern catalogue as a copy.
// It supports deterministic strategy fingerprinting without exposing the
// automaton's mutable internals or any message content.
func KeywordCatalogSnapshot() []KeywordHit {
	acMu.RLock()
	ac := keywordAC
	if ac == nil {
		acMu.RUnlock()
		return nil
	}
	patterns := append([]KeywordHit(nil), ac.patterns...)
	acMu.RUnlock()
	return patterns
}
