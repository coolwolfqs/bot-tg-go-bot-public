package moderation

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tg-go-bot/internal/common"
)

// R155（P3-2）：词条级（Per-Pattern）30 天命中遥测。
// 仅记录词表中的 rule pattern（不记录用户消息原文），去抖落盘到 word_hits.json，
// 为 scripts/rule-audit.sh 与控制台「规则 → 健康度与盘点」提供真实的 30 天死词与高命中词依据。

const (
	wordHitsRetention  = 30 * 24 * time.Hour
	wordHitsFlushDelay = 5 * time.Second
	wordHitsMaxEntries = 4096
)

type wordHitEntry struct {
	Hits      int64  `json:"hits"`
	LastHitAt string `json:"last_hit_at"`
}

type wordHitsFile struct {
	UpdatedAt string                  `json:"updated_at"`
	Patterns  map[string]wordHitEntry `json:"patterns"`
}

var (
	wordHitsMu     sync.Mutex
	wordHitsLoaded bool
	wordHitsPath   string
	wordHitsMap    = map[string]wordHitEntry{}
	wordHitsDirty  bool
	wordHitsTimer  *time.Timer
)

func resetWordHitsForTest() {
	wordHitsMu.Lock()
	if wordHitsTimer != nil {
		wordHitsTimer.Stop()
		wordHitsTimer = nil
	}
	wordHitsLoaded = false
	wordHitsPath = ""
	wordHitsMap = map[string]wordHitEntry{}
	wordHitsDirty = false
	wordHitsMu.Unlock()
}

func resolveWordHitsPath() string {
	if p := strings.TrimSpace(os.Getenv("WORD_HITS_PATH")); p != "" {
		return p
	}
	if wp := strings.TrimSpace(common.WordlistsPath()); wp != "" {
		return filepath.Join(filepath.Dir(wp), "word_hits.json")
	}
	return "/opt/tg-unban-bot/word_hits.json"
}

func ensureWordHitsLoadedLocked() {
	path := resolveWordHitsPath()
	if wordHitsLoaded && wordHitsPath == path {
		return
	}
	wordHitsPath = path
	wordHitsLoaded = true
	wordHitsMap = map[string]wordHitEntry{}

	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var f wordHitsFile
	if json.Unmarshal(raw, &f) != nil || f.Patterns == nil {
		return
	}
	cutoff := time.Now().Add(-wordHitsRetention)
	for k, v := range f.Patterns {
		if k == "" || v.Hits <= 0 {
			continue
		}
		if ts, err := time.Parse(time.RFC3339, v.LastHitAt); err == nil && ts.Before(cutoff) {
			continue
		}
		wordHitsMap[k] = v
	}
}

func recordWordPatternHits(patterns []string) {
	if len(patterns) == 0 {
		return
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	wordHitsMu.Lock()
	defer wordHitsMu.Unlock()
	ensureWordHitsLoadedLocked()

	changed := false
	for _, raw := range patterns {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if len(wordHitsMap) >= wordHitsMaxEntries {
			if _, ok := wordHitsMap[p]; !ok {
				continue
			}
		}
		entry := wordHitsMap[p]
		entry.Hits++
		entry.LastHitAt = nowStr
		wordHitsMap[p] = entry
		changed = true
	}
	if changed {
		wordHitsDirty = true
		if wordHitsTimer == nil {
			wordHitsTimer = time.AfterFunc(wordHitsFlushDelay, flushWordHits)
		}
	}
}

var wordHitsPersistMu sync.Mutex

func flushWordHits() {
	wordHitsMu.Lock()
	wordHitsTimer = nil
	if !wordHitsDirty || !wordHitsLoaded || wordHitsPath == "" {
		wordHitsMu.Unlock()
		return
	}
	cutoff := time.Now().Add(-wordHitsRetention)
	pruned := make(map[string]wordHitEntry, len(wordHitsMap))
	snapshot := make(map[string]wordHitEntry, len(wordHitsMap))
	for k, v := range wordHitsMap {
		if ts, err := time.Parse(time.RFC3339, v.LastHitAt); err == nil && ts.Before(cutoff) {
			continue
		}
		pruned[k] = v
		snapshot[k] = v
	}
	wordHitsMap = pruned
	wordHitsDirty = false
	path := wordHitsPath
	wordHitsMu.Unlock()

	wordHitsPersistMu.Lock()
	defer wordHitsPersistMu.Unlock()
	payload, err := json.MarshalIndent(wordHitsFile{
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		Patterns:  snapshot,
	}, "", "  ")
	if err != nil {
		return
	}
	payload = append(payload, '\n')
	if err := common.AtomicWriteFile(path, payload, 0o600); err != nil {
		log.Printf("[词条命中] 持久化失败: %v", err)
		wordHitsMu.Lock()
		wordHitsDirty = true
		wordHitsMu.Unlock()
	}
}
