package moderation

import (
	"log"
	"sync"
	"time"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

// ── 判定结果缓存 ──────────────────────────────────────────
//
// 垃圾号群发相同文案时，第一条走完整检测（可能调 AI），
// 结果缓存后，后续相同文案 O(1) 直接命中，不再调 AI / 重新计算。
// 容量有限（LRU 近似：超时淘汰），避免内存增长。

type verdictCache struct {
	mu     sync.RWMutex
	items  map[string]cachedVerdict
	maxCap int
	ttl    time.Duration
}

type cachedVerdict struct {
	category   string
	confidence float64
	ts         time.Time
}

func newVerdictCache(maxCap int, ttl time.Duration) *verdictCache {
	return &verdictCache{
		items:  make(map[string]cachedVerdict, maxCap),
		maxCap: maxCap,
		ttl:    ttl,
	}
}

func (c *verdictCache) get(text string) (string, float64, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	v, ok := c.items[text]
	if !ok {
		return "", 0, false
	}
	// 过期不删（RLock 下 delete 会与并发读构成 map 竞态，08-05 修复）：
	// 只视为未命中，清理交给 put 的淘汰逻辑，语义不变。
	if time.Since(v.ts) > c.ttl {
		return "", 0, false
	}
	return v.category, v.confidence, true
}

func (c *verdictCache) put(text string, category string, confidence float64) {
	if utf8.RuneCountInString(text) < 3 {
		return // 短文本缓存价值低
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) >= c.maxCap {
		// 淘汰最旧的一半
		now := time.Now()
		for k, v := range c.items {
			if now.Sub(v.ts) > c.ttl/2 {
				delete(c.items, k)
			}
		}
		if len(c.items) >= c.maxCap {
			c.items = map[string]cachedVerdict{}
		}
	}
	c.items[text] = cachedVerdict{category: category, confidence: confidence, ts: time.Now()}
}

// 全局实例：判定缓存 + 垃圾指纹库
var (
	verdictCacheInst = newVerdictCache(1024, time.Hour)
	fpMu             sync.Mutex
	fpStore          = newSpamFingerprintStore(512)
)

// 缓存判定 → 处理（命中时返回 true 表示已处理）
// handleAdminVerdict 管理员判定长期记忆（08-07 R26/R28）：人工权威结论最优先——
// 判 🚫垃圾 → 同文案直接封禁；判 ✅正常 → 同文案直接放行。
// 08-09 拆分：从 handleCachedVerdict 独立出来，使 handler 可按「管理员判定 →
// 跨用户重复（协调信号）→ AI 判定缓存」的顺序执行（见 HandleGroupMessage）。
func handleAdminVerdict(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID, userID int64, userName, text string, repeatCount int) bool {
	verdict, ok := adminVerdictOf(text)
	if !ok {
		return false
	}
	switch verdict {
	case "spam":
		log.Printf("[管理员记忆] %s(%d) in %s 命中管理员判定(垃圾) -> 直接封禁 | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 40))
		handleSpam(bot, msg, chatID, userID, userName, text, "ad", repeatCount)
		return true
	case "normal":
		log.Printf("[管理员记忆] %s(%d) in %s 命中管理员判定(正常) -> 直接放行 | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 40))
		return true
	}
	return true
}

// handleCachedVerdict AI 判定缓存（不含管理员记忆；08-09 拆分）
func handleCachedVerdict(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID, userID int64, userName, text string, repeatCount int) bool {
	category, confidence, ok := verdictCacheInst.get(text)
	if !ok {
		return false
	}
	incStats(&statsCacheHit) // 08-09 P10：周期统计
	switch {
	case category == "normal":
		// 缓存放行：直接放行（不再提示）
		return true
	case confidence >= 0.70:
		// 缓存拦截：封禁
		handleSpam(bot, msg, chatID, userID, userName, text, category, repeatCount)
	default:
		// 缓存低置信：投票（不封禁群 → 降级为删除+警告）；isForward=false（缓存命中多源同文案）
		startVoteFlow(bot, msg, chatID, userID, userName, text, text, 0, 0, repeatCount, false, "缓存低置信")
	}
	return true
}

// 垃圾指纹库：记录拦截的垃圾指纹
func addSpamFingerprint(text string) {
	if len(text) < 8 {
		return
	}
	fpMu.Lock()
	fpStore.addText(text)
	fpMu.Unlock()
}

// 检查是否近似垃圾变体（命中指纹库）
func isSimilarToKnownSpam(text string) bool {
	if len(text) < 8 {
		return false
	}
	fpMu.Lock()
	defer fpMu.Unlock()
	return fpStore.matchText(text, 8)
}
