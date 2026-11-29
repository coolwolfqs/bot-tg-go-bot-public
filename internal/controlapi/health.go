package controlapi

import (
	"sort"
	"strings"
	"sync"
	"time"

	"tg-go-bot/internal/model"
)

// ComponentHealth is intentionally independent from the aggregate health
// result. A model outage, a stale admin cache and a Telegram polling outage
// must be diagnosable separately instead of becoming one misleading boolean.
type ComponentHealth struct {
	Key           string `json:"key"`
	Status        string `json:"status"`
	Blocking      bool   `json:"blocking"`
	Detail        string `json:"detail,omitempty"`
	LastSuccessAt string `json:"lastSuccessAt,omitempty"`
	LastFailureAt string `json:"lastFailureAt,omitempty"`
	UpdatedAt     string `json:"updatedAt"`
}

// BuildInfo is the additive build self-description exposed as `data.build` in
// GET /control/v1/health. cmd/bot installs it once at startup from the same
// source as `tg-bot --version` (see cmd/bot/version.go buildProvenance), so the
// console can read the running version/revision without executing the binary.
//
// It deliberately carries no secrets: only build stamps, the module path and
// the running executable's digest. When it is never installed the whole `build`
// field is omitted (pointer + omitempty), so old behaviour is unchanged.
type BuildInfo struct {
	Version   string `json:"version"`
	Revision  string `json:"revision"`
	SHA256    string `json:"sha256,omitempty"`
	GoVersion string `json:"goVersion,omitempty"`
	Modified  bool   `json:"modified"`
	Module    string `json:"module,omitempty"`
}

var buildInfoState = struct {
	sync.RWMutex
	info *BuildInfo
}{}

// SetBuildInfo installs the process build provenance. Called once by cmd/bot
// before the Control API starts serving; safe to call again (last write wins).
func SetBuildInfo(info BuildInfo) {
	copied := info
	buildInfoState.Lock()
	buildInfoState.info = &copied
	buildInfoState.Unlock()
}

// buildInfoSnapshot returns a copy for JSON projection, or nil when the
// provenance was never installed (the field is then omitted entirely).
func buildInfoSnapshot() *BuildInfo {
	buildInfoState.RLock()
	defer buildInfoState.RUnlock()
	if buildInfoState.info == nil {
		return nil
	}
	copied := *buildInfoState.info
	return &copied
}

// resetBuildInfoForTest clears the injected provenance so tests can assert the
// "not installed" contract without depending on execution order.
func resetBuildInfoForTest() {
	buildInfoState.Lock()
	buildInfoState.info = nil
	buildInfoState.Unlock()
}

type HealthProfile struct {
	GeneratedAt string            `json:"generatedAt"`
	Service     string            `json:"service"`
	Contract    string            `json:"contract"`
	OK          bool              `json:"ok"`
	Checks      []ComponentHealth `json:"checks"`
	// Build is additive (R116) and omitted when cmd/bot did not install it.
	Build *BuildInfo `json:"build,omitempty"`
}

var healthState = struct {
	sync.RWMutex
	checks map[string]ComponentHealth
}{checks: map[string]ComponentHealth{}}

// ResetComponentHealthForTest 清空包级组件健康表（测试专用；生产勿用）。
//
// R117（TEST_FLAKINESS_2026-10-18.md 补项）：组件健康是运行期全局状态，测试里
// SetComponentHealth("polling","degraded",…) 会改变后续用例 /health 的 ok 语义
// （blocking 组件非 ready → ok=false），使 `-count≥2` 下 health_build_test 的
// 三条断言全挂。测试夹具在用例开始/结束调用本函数即可获得"全新世界"。
func ResetComponentHealthForTest() {
	healthState.Lock()
	healthState.checks = map[string]ComponentHealth{}
	healthState.Unlock()
}

func SetComponentHealth(key, status, detail string) {
	key = strings.TrimSpace(key)
	status = strings.TrimSpace(status)
	if key == "" {
		return
	}
	if status == "" {
		status = "unknown"
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	healthState.Lock()
	item := healthState.checks[key]
	if item.Key == "" {
		item.Key = key
		item.Blocking = defaultBlocking(key)
	}
	item.Status, item.Detail, item.UpdatedAt = status, strings.TrimSpace(detail), now
	if status == "ready" {
		item.LastSuccessAt = now
	}
	if status == "failed" || status == "degraded" || status == "warning" {
		item.LastFailureAt = now
	}
	healthState.checks[key] = item
	healthState.Unlock()
}

func defaultBlocking(key string) bool {
	switch key {
	case "control-api", "bot", "telegram", "polling":
		return true
	default:
		return false
	}
}

func healthSnapshot() HealthProfile {
	healthState.RLock()
	checks := make(map[string]ComponentHealth, len(healthState.checks))
	for key, item := range healthState.checks {
		checks[key] = item
	}
	healthState.RUnlock()
	if _, ok := checks["control-api"]; !ok {
		checks["control-api"] = ComponentHealth{Key: "control-api", Status: "ready", Blocking: true, Detail: "Control API 请求可用", UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	}
	refreshRuntimeHealth(checks)
	refreshModelHealth(checks)
	refreshTelegramNetworkHealth(checks)
	items := make([]ComponentHealth, 0, len(checks))
	ok := true
	for _, item := range checks {
		items = append(items, item)
		// R151：warning 表示瞬时抖动（如 polling 1-2 次超时），保留可观测性但不把服务判离线；
		// 仅 degraded/failed/starting/stopped/unknown 等非健康态才将阻塞项置 ok=false。
		if item.Blocking && item.Status != "ready" && item.Status != "warning" {
			ok = false
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Key < items[j].Key })
	return HealthProfile{
		GeneratedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Service:     "tg-bot-go",
		Contract:    "control/v1",
		OK:          ok,
		Checks:      items,
		Build:       buildInfoSnapshot(),
	}
}

// refreshTelegramNetworkHealth exposes transport-level Telegram failures as a
// non-blocking component. Polling or bot startup health remains authoritative
// for the service; a getChat outage is reported separately instead of making a
// healthy moderation process look offline.
func refreshTelegramNetworkHealth(checks map[string]ComponentHealth) {
	snapshot := telegramNetworkSnapshot()
	item := checks["telegram-network"]
	if item.Key == "" {
		item = ComponentHealth{Key: "telegram-network", Blocking: false}
	}
	item.Blocking = false
	switch snapshot.State {
	case "healthy":
		item.Status = "ready"
		item.Detail = "Telegram API 传输层最近请求正常"
	case "degraded", "unavailable":
		item.Status = "degraded"
		item.Detail = "Telegram API 存在网络/上游失败；不计入规则命中"
		if snapshot.LastFailureMethod != "" {
			item.Detail += "，失败方法=" + snapshot.LastFailureMethod
		}
		if snapshot.LastError != "" {
			item.Detail += "，原因=" + snapshot.LastError
		}
	default:
		item.Status = "unknown"
		item.Detail = "尚未观察到 Telegram API 请求"
	}
	item.LastSuccessAt = snapshot.LastSuccessAt
	item.LastFailureAt = snapshot.LastFailureAt
	item.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	checks["telegram-network"] = item
}

func refreshModelHealth(checks map[string]ComponentHealth) {
	item := checks["model"]
	if item.Key == "" {
		item = ComponentHealth{Key: "model", Blocking: false}
	}
	item.Blocking = false
	if !model.Ready() {
		item.Status = "starting"
		item.Detail = "模型中心尚未加载"
	} else {
		snapshot := model.RuntimeStatus()
		item.Status = snapshot.PrimaryState
		item.Detail = snapshot.PrimaryDetail
		if snapshot.PrimaryChannelID != "" && snapshot.PrimaryModelID != "" {
			item.Detail = "主模型=" + snapshot.PrimaryChannelID + "/" + snapshot.PrimaryModelID + "；" + item.Detail
		}
		item.LastSuccessAt = snapshot.LastSuccessAt
		item.LastFailureAt = snapshot.LastFailureAt
	}
	if item.Status == "" {
		item.Status = "unknown"
	}
	item.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	checks["model"] = item
}

func refreshRuntimeHealth(checks map[string]ComponentHealth) {
	runtimeProviderState.RLock()
	provider := runtimeProviderState.provider
	runtimeProviderState.RUnlock()
	if provider == nil {
		return
	}
	cache := provider.EngineRuntime().AdminCache
	item := checks["admin-cache"]
	if item.Key == "" {
		item = ComponentHealth{Key: "admin-cache", Blocking: false}
	}
	if cache.Stale {
		item.Status, item.Detail = "degraded", "管理员缓存已过期"
	} else if cache.LastSuccessAt != "" {
		item.Status, item.Detail, item.LastSuccessAt = "ready", "管理员缓存最近刷新成功", cache.LastSuccessAt
	} else if item.Status == "" {
		item.Status, item.Detail = "starting", "管理员缓存尚未完成首次刷新"
	}
	item.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	checks["admin-cache"] = item
}
