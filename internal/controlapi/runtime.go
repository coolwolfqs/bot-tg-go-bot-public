package controlapi

import (
	"bufio"
	"net"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/model"
	"tg-go-bot/internal/telemetry"
)

type RuntimeWindow struct {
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

type EngineRuntime struct {
	AIWorkers                     int               `json:"aiWorkers"`
	AIQueueDepth                  int               `json:"aiQueueDepth"`
	AIQueueCapacity               int               `json:"aiQueueCapacity"`
	FallbackDepth                 int               `json:"fallbackDepth"`
	AIDegraded                    bool              `json:"aiDegraded"`
	PendingVotes                  int               `json:"pendingVotes"`
	MessageWorkers                int               `json:"messageWorkers"`
	CallbackWorkers               int               `json:"callbackWorkers"`
	VoteActionWorkers             int               `json:"voteActionWorkers"`
	VoteSendWorkers               int               `json:"voteSendWorkers"`
	VoteActionDepth               int               `json:"voteActionDepth"`
	VoteActionCapacity            int               `json:"voteActionCapacity"`
	VoteSendDepth                 int               `json:"voteSendDepth"`
	VoteSendCapacity              int               `json:"voteSendCapacity"`
	DeletePending                 int               `json:"deletePending"`
	DeleteInFlight                int               `json:"deleteInFlight"`
	DeleteSuccess                 int64             `json:"deleteSuccess"`
	DeleteFailures                int64             `json:"deleteFailures"`
	ActionPending                 int               `json:"actionPending"`
	ActionInFlight                int               `json:"actionInFlight"`
	ActionReleasePending          int               `json:"actionReleasePending"`
	ActionEnforcementPending      int               `json:"actionEnforcementPending"`
	ActionOldestPendingAgeSeconds int64             `json:"actionOldestPendingAgeSeconds"`
	ActionSuccess                 int64             `json:"actionSuccess"`
	ActionFailures                int64             `json:"actionFailures"`
	Window                        RuntimeWindow     `json:"window"`
	AdminCache                    AdminCacheRuntime `json:"adminCache"`
}

type LearningRuntime struct {
	SchemaVersion int         `json:"schemaVersion"`
	GeneratedAt   string      `json:"generatedAt"`
	EventCount    int         `json:"eventCount"`
	SpamCount     int         `json:"spamCount"`
	NormalCount   int         `json:"normalCount"`
	Summary       string      `json:"summary"`
	Proposals     interface{} `json:"proposals"`
	Warnings      []string    `json:"warnings"`
}

type RuntimeProvider interface {
	EngineRuntime() EngineRuntime
	LearningRuntime() LearningRuntime
}

var runtimeProviderState struct {
	sync.RWMutex
	provider RuntimeProvider
}

// SetRuntimeProvider 由组合根注入审核引擎快照，Control API 不反向依赖业务实现。
func SetRuntimeProvider(provider RuntimeProvider) {
	runtimeProviderState.Lock()
	runtimeProviderState.provider = provider
	runtimeProviderState.Unlock()
	primeRuntimeSampler()
}

type HostRuntime struct {
	CPUPercent        float64 `json:"cpuPercent"`
	MemoryUsedPercent float64 `json:"memoryUsedPercent"`
	MemoryUsedBytes   uint64  `json:"memoryUsedBytes"`
	MemoryTotalBytes  uint64  `json:"memoryTotalBytes"`
	NetworkRxBps      float64 `json:"networkRxBps"`
	NetworkTxBps      float64 `json:"networkTxBps"`
}

type ProcessRuntime struct {
	RSSBytes   uint64 `json:"rssBytes"`
	HeapBytes  uint64 `json:"heapBytes"`
	Goroutines int    `json:"goroutines"`
	GCCycles   uint32 `json:"gcCycles"`
}

type Connectivity struct {
	Telegram bool `json:"telegram"`
	AI       bool `json:"ai"`
	Control  bool `json:"control"`
}

type RuntimeProfile struct {
	GeneratedAt     string                       `json:"generatedAt"`
	Source          string                       `json:"source"`
	Host            HostRuntime                  `json:"host"`
	Process         ProcessRuntime               `json:"process"`
	Engine          EngineRuntime                `json:"engine"`
	Model           model.RuntimeSnapshot        `json:"model"`
	Learning        LearningRuntime              `json:"learning"`
	Connectivity    Connectivity                 `json:"connectivity"`
	TelegramNetwork TelegramNetworkSnapshot      `json:"telegramNetwork"`
	Operations      telemetry.OperationsSnapshot `json:"operations"`
}

type rawSample struct {
	at             time.Time
	cpuTotal       uint64
	cpuIdle        uint64
	networkRxBytes uint64
	networkTxBytes uint64
}

var runtimeSampler struct {
	sync.Mutex
	previous rawSample
}

var connectivityCache struct {
	sync.Mutex
	at   time.Time
	data Connectivity
}

var connectivityRefreshMu sync.Mutex

func primeRuntimeSampler() {
	totalCPU, idleCPU := readCPU()
	rx, tx := readNetwork()
	runtimeSampler.Lock()
	runtimeSampler.previous = rawSample{at: time.Now(), cpuTotal: totalCPU, cpuIdle: idleCPU, networkRxBytes: rx, networkTxBytes: tx}
	runtimeSampler.Unlock()
}

func readCPU() (total, idle uint64) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	if !s.Scan() {
		return 0, 0
	}
	fields := strings.Fields(s.Text())
	for i, field := range fields[1:] {
		v, _ := strconv.ParseUint(field, 10, 64)
		total += v
		if i == 3 || i == 4 {
			idle += v
		}
	}
	return total, idle
}

func readMemory() (total, available uint64) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		v, _ := strconv.ParseUint(fields[1], 10, 64)
		switch fields[0] {
		case "MemTotal:":
			total = v * 1024
		case "MemAvailable:":
			available = v * 1024
		}
	}
	return total, available
}

func readNetwork() (rx, tx uint64) {
	raw, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "lo" {
			continue
		}
		fields := strings.Fields(parts[1])
		if len(fields) >= 9 {
			r, _ := strconv.ParseUint(fields[0], 10, 64)
			t, _ := strconv.ParseUint(fields[8], 10, 64)
			rx += r
			tx += t
		}
	}
	return rx, tx
}

func readRSS() uint64 {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				v, _ := strconv.ParseUint(fields[1], 10, 64)
				return v * 1024
			}
		}
	}
	return 0
}

func tcpReachable(address string) bool {
	if address == "" {
		return false
	}
	c, err := net.DialTimeout("tcp", address, 1200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func connectivity() Connectivity {
	connectivityCache.Lock()
	if time.Since(connectivityCache.at) < 15*time.Second {
		cached := connectivityCache.data
		connectivityCache.Unlock()
		return cached
	}
	connectivityCache.Unlock()
	connectivityRefreshMu.Lock()
	defer connectivityRefreshMu.Unlock()
	connectivityCache.Lock()
	if time.Since(connectivityCache.at) < 15*time.Second {
		cached := connectivityCache.data
		connectivityCache.Unlock()
		return cached
	}
	connectivityCache.Unlock()
	aiAddress := ""
	if cfg := common.GetConfig(); cfg != nil && cfg.APIBase != "" {
		if parsed, err := url.Parse(cfg.APIBase); err == nil {
			aiAddress = parsed.Host
			if !strings.Contains(aiAddress, ":") {
				if parsed.Scheme == "https" {
					aiAddress += ":443"
				} else {
					aiAddress += ":80"
				}
			}
		}
	}
	var result Connectivity
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); result.Telegram = tcpReachable("api.telegram.org:443") }()
	go func() { defer wg.Done(); result.AI = tcpReachable(aiAddress) }()
	wg.Wait()
	result.Control = true
	connectivityCache.Lock()
	connectivityCache.at, connectivityCache.data = time.Now(), result
	connectivityCache.Unlock()
	return result
}

func collectRuntimeProfile() RuntimeProfile {
	now := time.Now()
	var engine EngineRuntime
	var learning LearningRuntime
	runtimeProviderState.RLock()
	provider := runtimeProviderState.provider
	runtimeProviderState.RUnlock()
	if provider != nil {
		engine = provider.EngineRuntime()
		learning = provider.LearningRuntime()
	}
	totalCPU, idleCPU := readCPU()
	rx, tx := readNetwork()
	totalMem, availableMem := readMemory()
	current := rawSample{at: now, cpuTotal: totalCPU, cpuIdle: idleCPU, networkRxBytes: rx, networkTxBytes: tx}
	host := HostRuntime{MemoryTotalBytes: totalMem, MemoryUsedBytes: totalMem - availableMem}
	if totalMem > 0 {
		host.MemoryUsedPercent = float64(host.MemoryUsedBytes) / float64(totalMem) * 100
	}
	runtimeSampler.Lock()
	previous := runtimeSampler.previous
	runtimeSampler.previous = current
	runtimeSampler.Unlock()
	if previous.cpuTotal > 0 && totalCPU > previous.cpuTotal {
		deltaTotal, deltaIdle := totalCPU-previous.cpuTotal, idleCPU-previous.cpuIdle
		host.CPUPercent = float64(deltaTotal-deltaIdle) / float64(deltaTotal) * 100
	}
	if seconds := now.Sub(previous.at).Seconds(); !previous.at.IsZero() && seconds > 0 && rx >= previous.networkRxBytes && tx >= previous.networkTxBytes {
		host.NetworkRxBps = float64(rx-previous.networkRxBytes) / seconds
		host.NetworkTxBps = float64(tx-previous.networkTxBytes) / seconds
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	return RuntimeProfile{
		GeneratedAt: now.Format(time.RFC3339Nano), Source: "linux_procfs_and_bot_memory",
		Host: host, Process: ProcessRuntime{RSSBytes: readRSS(), HeapBytes: mem.HeapAlloc, Goroutines: runtime.NumGoroutine(), GCCycles: mem.NumGC},
		Engine: engine, Model: model.RuntimeStatus(), Learning: learning, Connectivity: connectivity(), TelegramNetwork: telegramNetworkSnapshot(), Operations: telemetry.Snapshot(),
	}
}
