package moderation

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

// Ingress and vote lane capacities are part of the runtime contract exposed
// to 8099. Same-chat updates remain sharded; callbacks/actions use their own
// bounded lanes so Telegram latency cannot serialize ordinary message review.
const (
	messageWorkerCount  = 8
	callbackWorkerCount = 4
)

type RuntimeMetrics struct {
	AIWorkers          int               `json:"aiWorkers"`
	AIQueueDepth       int               `json:"aiQueueDepth"`
	AIQueueCapacity    int               `json:"aiQueueCapacity"`
	FallbackDepth      int               `json:"fallbackDepth"`
	AIDegraded         bool              `json:"aiDegraded"`
	PendingVotes       int               `json:"pendingVotes"`
	MessageWorkers     int               `json:"messageWorkers"`
	CallbackWorkers    int               `json:"callbackWorkers"`
	VoteActionWorkers  int               `json:"voteActionWorkers"`
	VoteSendWorkers    int               `json:"voteSendWorkers"`
	VoteActionDepth    int               `json:"voteActionDepth"`
	VoteActionCapacity int               `json:"voteActionCapacity"`
	VoteSendDepth      int               `json:"voteSendDepth"`
	VoteSendCapacity   int               `json:"voteSendCapacity"`
	Window             StatsWindow       `json:"window"`
	AdminCache         AdminCacheRuntime `json:"adminCache"`
}

type StatsWindow struct {
	Messages           int     `json:"messages"`
	Warns              int     `json:"warns"`
	Bans               int     `json:"bans"`
	Votes              int     `json:"votes"`
	AICalls            int     `json:"aiCalls"`
	AIFailures         int     `json:"aiFailures"`
	AIFailRate         string  `json:"aiFailRate"`
	AIDeleted          int     `json:"aiDeleted"`
	QueueDepth         int     `json:"queueDepth"`
	QueueFull          int     `json:"queueFull"`
	OverloadDrop       int     `json:"overloadDrop"`
	Degraded           bool    `json:"degraded"`
	CacheHits          int     `json:"cacheHits"`
	AdminUnknown       int     `json:"adminUnknown"`
	ProfileUnavailable int     `json:"profileUnavailable"`
	HandlerAvgMs       float64 `json:"handlerAvgMs"`
	HandlerMaxMs       float64 `json:"handlerMaxMs"`
}

type AdminCacheRuntime struct {
	Groups        int    `json:"groups"`
	LastSuccessAt string `json:"lastSuccessAt,omitempty"`
	LastFailureAt string `json:"lastFailureAt,omitempty"`
	Refreshes     int64  `json:"refreshes"`
	Failures      int64  `json:"failures"`
	Stale         bool   `json:"stale"`
}

var statsWindowState struct {
	sync.RWMutex
	window StatsWindow
}

// RuntimeMetricsSnapshot 只做无阻塞内存读取，供 Control API 高频采样。
func RuntimeMetricsSnapshot() RuntimeMetrics {
	votesMu.RLock()
	pending := len(votes)
	votesMu.RUnlock()
	depth, fallbackDepth := 0, 0
	if aiTaskCh != nil {
		depth = aiTaskCh.depth()
	}
	if aiFallbackCh != nil {
		fallbackDepth = len(aiFallbackCh)
	}
	return RuntimeMetrics{
		AIWorkers: aiWorkerCount, AIQueueDepth: depth, AIQueueCapacity: aiQueueSize,
		FallbackDepth: fallbackDepth, AIDegraded: aiDegraded(), PendingVotes: pending,
		MessageWorkers: messageWorkerCount, CallbackWorkers: callbackWorkerCount,
		VoteActionWorkers: voteActionWorkerCount, VoteSendWorkers: voteSendWorkerCount,
		VoteActionDepth: voteActionQueueDepth(), VoteActionCapacity: voteActionQueueCapacity,
		VoteSendDepth: voteSendQueueDepth(), VoteSendCapacity: voteSendQueueCapacity,
		Window: statsWindowSnapshot(), AdminCache: adminCacheRuntimeSnapshot(),
	}
}

func statsWindowSnapshot() StatsWindow {
	statsWindowState.RLock()
	defer statsWindowState.RUnlock()
	return statsWindowState.window
}

// ── 周期统计日志（08-09 P10） ─────────────────────────────
//
// 原系统只有散落日志，无任何指标。加一个 5 分钟周期的聚合统计日志，
// 对「漏判复盘」「性能回归」「AI 链路健康」都有直接价值：
// 处理/警告/封禁/投票/AI 调用/AI 失败率/队列深度/队列满/缓存命中/降级状态。
// 计数为周期内增量（Swap 清零），只打日志不落库（无 IO 负担）。

var (
	statsMessages           atomic.Int64 // 进入 HandleGroupMessage 的群消息数
	statsBans               atomic.Int64 // 封禁（handleSpam）
	statsWarns              atomic.Int64 // 删除+警告（handleWarn）
	statsVotes              atomic.Int64 // 发起投票（StartVote）
	statsAICalls            atomic.Int64 // AI 分析调用次数（aiAnalyze）
	statsAIFail             atomic.Int64 // AI 全部模型失败次数（主备全挂）
	statsQueueFull          atomic.Int64 // AI 队列满降级次数
	statsCacheHit           atomic.Int64 // 判定缓存命中次数
	statsAIDeleted          atomic.Int64 // 进入 AI 前已删除
	statsAdminUnknown       atomic.Int64 // 管理员身份未命中缓存，但按普通成员继续审核
	statsProfileUnavailable atomic.Int64 // 画像因 Telegram 网络/API 状态不可用而进入保守复核
	statsOverloadDrop       atomic.Int64 // 两级审核队列均满，已删消息但未追加处罚
	statsHandlerNs          atomic.Int64 // 审核处理总耗时（不含异步 AI）
	statsHandlerMaxNs       atomic.Int64
)

func incStats(p *atomic.Int64) { p.Add(1) }

func observeHandlerDuration(d time.Duration) {
	n := d.Nanoseconds()
	statsHandlerNs.Add(n)
	for old := statsHandlerMaxNs.Load(); n > old && !statsHandlerMaxNs.CompareAndSwap(old, n); old = statsHandlerMaxNs.Load() {
	}
}

// LogStatsLoop 周期统计日志（5 分钟一个周期，main 调用一次）
func LogStatsLoop() {
	LogStatsLoopContext(context.Background())
}

// LogStatsLoopContext makes periodic metric-window rotation stop with the
// process instead of relying on an abrupt runtime exit.
func LogStatsLoopContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[统计] 定时日志 panic 已恢复: %v", r)
			}
		}()
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				msgs := statsMessages.Swap(0)
				bans := statsBans.Swap(0)
				warns := statsWarns.Swap(0)
				votes := statsVotes.Swap(0)
				aiCalls := statsAICalls.Swap(0)
				aiFail := statsAIFail.Swap(0)
				qfull := statsQueueFull.Swap(0)
				ch := statsCacheHit.Swap(0)
				aiDeleted := statsAIDeleted.Swap(0)
				adminUnknown := statsAdminUnknown.Swap(0)
				profileUnavailable := statsProfileUnavailable.Swap(0)
				overloadDrop := statsOverloadDrop.Swap(0)
				totalNs := statsHandlerNs.Swap(0)
				maxNs := statsHandlerMaxNs.Swap(0)
				depth := 0
				if aiTaskCh != nil {
					depth = aiTaskCh.depth()
				}
				degraded := aiDegraded()
				aiFailRate := 0.0
				if aiCalls > 0 {
					aiFailRate = float64(aiFail) / float64(aiCalls) * 100
				}
				avgMs := 0.0
				if msgs > 0 {
					avgMs = float64(totalNs) / float64(msgs) / float64(time.Millisecond)
				}
				window := StatsWindow{Messages: int(msgs), Warns: int(warns), Bans: int(bans), Votes: int(votes), AICalls: int(aiCalls), AIFailures: int(aiFail), AIFailRate: fmt.Sprintf("%.1f%%", aiFailRate), AIDeleted: int(aiDeleted), QueueDepth: depth, QueueFull: int(qfull), OverloadDrop: int(overloadDrop), Degraded: degraded, CacheHits: int(ch), AdminUnknown: int(adminUnknown), ProfileUnavailable: int(profileUnavailable), HandlerAvgMs: avgMs, HandlerMaxMs: float64(maxNs) / float64(time.Millisecond)}
				statsWindowState.Lock()
				statsWindowState.window = window
				statsWindowState.Unlock()
				if raw, err := json.Marshal(window); err == nil {
					log.Printf("[运行统计] %s", raw)
				}
				log.Printf("[统计] 5min: 消息%d 警告%d 封禁%d 投票%d | 审核avg=%.1fms max=%.1fms | AI调用%d 待判先删%d 全挂%d(%.1f%%) 队列深度%d 满%d 过载丢弃%d 降级%v | 缓存命中%d 身份未确认继续审查%d 画像网络不可用%d",
					msgs, warns, bans, votes, avgMs, float64(maxNs)/float64(time.Millisecond), aiCalls, aiDeleted, aiFail, aiFailRate, depth, qfull, overloadDrop, degraded, ch, adminUnknown, profileUnavailable)
			}
		}
	}()
}
