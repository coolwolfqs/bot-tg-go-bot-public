package controlapi

import (
	"sort"
	"strings"
	"sync"
	"time"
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

type HealthProfile struct {
	GeneratedAt string            `json:"generatedAt"`
	Service     string            `json:"service"`
	Contract    string            `json:"contract"`
	OK          bool              `json:"ok"`
	Checks      []ComponentHealth `json:"checks"`
}

var healthState = struct {
	sync.RWMutex
	checks map[string]ComponentHealth
}{checks: map[string]ComponentHealth{}}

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
	if status == "failed" || status == "degraded" {
		item.LastFailureAt = now
	}
	healthState.checks[key] = item
	healthState.Unlock()
}

func SetComponentBlocking(key string, blocking bool) {
	healthState.Lock()
	item := healthState.checks[key]
	if item.Key == "" {
		item.Key = key
		item.Status = "unknown"
		item.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	item.Blocking = blocking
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
	items := make([]ComponentHealth, 0, len(checks))
	ok := true
	for _, item := range checks {
		items = append(items, item)
		if item.Blocking && item.Status != "ready" {
			ok = false
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Key < items[j].Key })
	return HealthProfile{GeneratedAt: time.Now().UTC().Format(time.RFC3339Nano), Service: "tg-bot-go", Contract: "control/v1", OK: ok, Checks: items}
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
