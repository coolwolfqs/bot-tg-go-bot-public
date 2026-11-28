// Package model owns model channels, discovered model catalogs, credentials,
// application routes and the provider-neutral completion runtime.
//
// Business modules never store BaseURL/API keys/model failover chains. They
// resolve a route or a model reference through this package instead. The
// public registry and the credential store are deliberately separate files:
// the former is safe to expose through the Control API, the latter is never
// returned to a caller or copied into version history/audit records.
package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"tg-go-bot/internal/common"
)

const (
	registryVersion     = 1
	maxChannels         = 64
	maxModelsPerChannel = 512
	maxIDRunes          = 96
	maxNameRunes        = 160
	maxURLRunes         = 2048
	maxKeyRunes         = 4096
	maxTimeoutSeconds   = 120
	minTimeoutSeconds   = 5
	maxTokensLimit      = 4096
	minTokensLimit      = 32
	maxTemperature      = 2
	maxMessageCount     = 64
	maxMessageRunes     = 30000
	maxContextRunes     = 160000
	// 多模态（R94 图片进 AI）：单条消息图片张数与 data URL 上限。
	// 512KB 原图 → base64 ≈ 699KB，留出 prompt 余量，避免网关请求体限制。
	maxImagesPerMessage     = 1
	maxImageURLChars        = 700 << 10
	registryFileMode        = 0600
	secretDirectoryMode     = 0700
	secretFileMode          = 0600
	discoveryTimeout        = 15 * time.Second
	maxDiscoveryBodyBytes   = 2 << 20
	minimumHealthTestTokens = 800
)

// ModelRef identifies a discovered model without carrying any credential or
// endpoint information into business configuration.
type ModelRef struct {
	ChannelID string `json:"channelId"`
	ModelID   string `json:"modelId"`
}

// Channel is the private runtime representation. APIKey is intentionally
// excluded from JSON; it is persisted only in the separate secret store.
type Channel struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Provider       string    `json:"provider"`
	BaseURL        string    `json:"baseUrl"`
	Enabled        bool      `json:"enabled"`
	Default        bool      `json:"default"`
	DefaultModel   string    `json:"defaultModel"`
	TimeoutSeconds int       `json:"timeoutSeconds"`
	MaxTokens      int       `json:"maxTokens"`
	Temperature    float64   `json:"temperature"`
	UpdatedAt      string    `json:"updatedAt,omitempty"`
	APIKey         string    `json:"-"`
	SecretVersion  int64     `json:"-"`
	Models         []Catalog `json:"-"`
}

// ChannelInput is accepted by the authenticated Control API. Empty APIKey
// on update means keep the existing secret; APIKey is never echoed back.
type ChannelInput struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Provider       string  `json:"provider"`
	BaseURL        string  `json:"baseUrl"`
	APIKey         string  `json:"apiKey"`
	Enabled        bool    `json:"enabled"`
	Default        bool    `json:"default"`
	DefaultModel   string  `json:"defaultModel"`
	TimeoutSeconds int     `json:"timeoutSeconds"`
	MaxTokens      int     `json:"maxTokens"`
	Temperature    float64 `json:"temperature"`
}

// PublicChannel is safe for the browser and logs. It contains no key, URL
// credentials, or provider response body.
type PublicChannel struct {
	ID               string  `json:"id"`
	Name             string  `json:"name"`
	Provider         string  `json:"provider"`
	BaseURL          string  `json:"baseUrl"`
	APIKeyConfigured bool    `json:"apiKeyConfigured"`
	Enabled          bool    `json:"enabled"`
	Default          bool    `json:"default"`
	DefaultModel     string  `json:"defaultModel"`
	TimeoutSeconds   int     `json:"timeoutSeconds"`
	MaxTokens        int     `json:"maxTokens"`
	Temperature      float64 `json:"temperature"`
	SecretVersion    int64   `json:"secretVersion,omitempty"`
	UpdatedAt        string  `json:"updatedAt,omitempty"`
	DiscoveryAt      string  `json:"discoveryAt,omitempty"`
	ModelCount       int     `json:"modelCount"`
}

// Catalog is the sanitized result of a server-side /models discovery.
type Catalog struct {
	ChannelID     string   `json:"channelId"`
	ID            string   `json:"id"`
	Name          string   `json:"name,omitempty"`
	OwnedBy       string   `json:"ownedBy,omitempty"`
	Capabilities  []string `json:"capabilities,omitempty"`
	ContextWindow int      `json:"contextWindow,omitempty"`
	Available     bool     `json:"available"`
	// Source distinguishes a model returned by the provider from a model kept
	// only because the current configuration still references it. The latter
	// must remain visible for diagnosis, but must never be presented as a
	// successfully discovered/available model.
	Source             string `json:"source,omitempty"`
	AvailabilityReason string `json:"availabilityReason,omitempty"`
	LastSeenAt         string `json:"lastSeenAt,omitempty"`
}

type Route struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Enabled  bool       `json:"enabled"`
	Primary  ModelRef   `json:"primary"`
	Fallback []ModelRef `json:"fallback,omitempty"`
}

type PublicRoute struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Enabled  bool       `json:"enabled"`
	Primary  ModelRef   `json:"primary"`
	Fallback []ModelRef `json:"fallback,omitempty"`
}

// RouteInput is the versioned control-plane shape for changing an application
// route. Model references remain owned and validated by the model center.
type RouteInput struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Enabled  bool       `json:"enabled"`
	Primary  ModelRef   `json:"primary"`
	Fallback []ModelRef `json:"fallback,omitempty"`
}

type Profile struct {
	Version   int64           `json:"version"`
	UpdatedAt string          `json:"updatedAt,omitempty"`
	Channels  []PublicChannel `json:"channels"`
	Models    []Catalog       `json:"models"`
	Routes    []PublicRoute   `json:"routes"`
	Harnesses []PublicHarness `json:"harnesses"`
}

type Config struct {
	Version   int64
	UpdatedAt string
	Channels  []Channel
	Catalog   []Catalog
	Routes    []Route
	Harnesses []Harness
}

type diskChannel struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Provider       string  `json:"provider"`
	BaseURL        string  `json:"base_url"`
	Enabled        bool    `json:"enabled"`
	Default        bool    `json:"default"`
	DefaultModel   string  `json:"default_model"`
	TimeoutSeconds int     `json:"timeout_seconds"`
	MaxTokens      int     `json:"max_tokens"`
	Temperature    float64 `json:"temperature"`
	UpdatedAt      string  `json:"updated_at,omitempty"`
}

type diskConfig struct {
	Version   int64         `json:"version"`
	UpdatedAt string        `json:"updated_at,omitempty"`
	Channels  []diskChannel `json:"channels"`
	Catalog   []Catalog     `json:"catalog,omitempty"`
	Routes    []Route       `json:"routes,omitempty"`
	Harnesses []Harness     `json:"harnesses,omitempty"`
}

type stateStore struct {
	sync.RWMutex
	registryPath string
	secretPath   string
	legacyPath   string
	cfg          Config
	secrets      map[string]string
	loaded       bool
}

var state = stateStore{cfg: Config{Version: registryVersion}, secrets: map[string]string{}}

func DefaultRegistryPath() string {
	if p := strings.TrimSpace(os.Getenv("MODEL_REGISTRY_PATH")); p != "" {
		return p
	}
	if p := strings.TrimSpace(common.GetConfigPath()); p != "" {
		return filepath.Join(filepath.Dir(p), "model-registry.json")
	}
	return "/opt/tg-unban-bot/model-registry.json"
}

func DefaultSecretPath() string {
	if p := strings.TrimSpace(os.Getenv("MODEL_SECRETS_PATH")); p != "" {
		return p
	}
	if p := strings.TrimSpace(common.GetConfigPath()); p != "" {
		return filepath.Join(filepath.Dir(p), "model-secrets.json")
	}
	return "/opt/tg-unban-bot/model-secrets.json"
}

func DefaultLegacyAgentPath() string {
	if p := strings.TrimSpace(os.Getenv("AGENT_SERVICES_PATH")); p != "" {
		return p
	}
	if p := strings.TrimSpace(common.GetConfigPath()); p != "" {
		return filepath.Join(filepath.Dir(p), "agent-services.json")
	}
	return "/opt/tg-unban-bot/agent-services.json"
}

func Configure(registryPath, secretPath, legacyPath string) error {
	registryPath = strings.TrimSpace(registryPath)
	secretPath = strings.TrimSpace(secretPath)
	legacyPath = strings.TrimSpace(legacyPath)
	if registryPath == "" || secretPath == "" {
		return errors.New("模型注册表或凭据路径为空")
	}
	state.Lock()
	state.registryPath = registryPath
	state.secretPath = secretPath
	state.legacyPath = legacyPath
	state.cfg = Config{Version: registryVersion}
	state.secrets = map[string]string{}
	state.loaded = false
	state.Unlock()
	return nil
}

func Ready() bool {
	state.RLock()
	defer state.RUnlock()
	return state.loaded
}

func Load() error {
	state.Lock()
	defer state.Unlock()
	if state.registryPath == "" || state.secretPath == "" {
		return errors.New("模型中心尚未初始化")
	}

	next := Config{Version: registryVersion, Channels: []Channel{}, Catalog: []Catalog{}, Routes: []Route{}, Harnesses: []Harness{}}
	registryExists := false
	registryNeedsPersist := false
	if raw, err := os.ReadFile(state.registryPath); err == nil {
		registryExists = true
		var disk diskConfig
		if err := json.Unmarshal(raw, &disk); err != nil {
			return fmt.Errorf("解析模型注册表失败: %w", err)
		}
		next.Version = disk.Version
		if next.Version < registryVersion {
			next.Version = registryVersion
		}
		next.UpdatedAt = disk.UpdatedAt
		next.Catalog = dedupeCatalog(append([]Catalog(nil), disk.Catalog...))
		next.Routes = append([]Route(nil), disk.Routes...)
		next.Harnesses = cloneHarnesses(disk.Harnesses)
		for _, item := range disk.Channels {
			next.Channels = append(next.Channels, normalizeChannel(Channel{ID: item.ID, Name: item.Name, Provider: item.Provider, BaseURL: item.BaseURL, Enabled: item.Enabled, Default: item.Default, DefaultModel: item.DefaultModel, TimeoutSeconds: item.TimeoutSeconds, MaxTokens: item.MaxTokens, Temperature: item.Temperature, UpdatedAt: item.UpdatedAt}))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("读取模型注册表失败: %w", err)
	}

	secrets := map[string]string{}
	if raw, err := os.ReadFile(state.secretPath); err == nil {
		if err := json.Unmarshal(raw, &secrets); err != nil {
			return errors.New("解析模型凭据失败")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("读取模型凭据失败: %w", err)
	}

	if !registryExists {
		legacyChannels, legacySecrets, legacyRoutes := importLegacyLocked(state.legacyPath)
		next.Channels = legacyChannels
		next.Routes = legacyRoutes
		for _, channel := range legacyChannels {
			next.Catalog = append(next.Catalog, channel.Models...)
		}
		for id, key := range legacySecrets {
			secrets[id] = key
		}
		registryNeedsPersist = len(next.Channels) > 0
	}
	// R81 migration: old Agent profiles stored model references and Harness
	// behavior beside the Agent scenario. Import them into the model center
	// before Agent loads its scenario registry, preserving the old choices but
	// making this registry the only runtime owner going forward.
	if len(next.Harnesses) == 0 || !registryExists {
		legacyHarnesses, legacyRoutes := importLegacyHarnesses(filepath.Join(filepath.Dir(state.legacyPath), "agent-profiles.json"), next.Channels, next.Routes)
		if len(legacyRoutes) > 0 {
			next.Routes = appendUniqueRoutes(next.Routes, legacyRoutes)
			registryNeedsPersist = true
		}
		if len(legacyHarnesses) > 0 {
			next.Harnesses = append(next.Harnesses, legacyHarnesses...)
			registryNeedsPersist = true
		}
	}
	for i := range next.Channels {
		next.Channels[i].APIKey = secrets[next.Channels[i].ID]
		next.Channels[i].SecretVersion = secretVersion(next.Channels[i].APIKey)
	}
	if normalizeDefaults(&next) {
		registryNeedsPersist = true
	}
	if normalizeModelReferences(&next) {
		// Model IDs are opaque and case-sensitive at the provider boundary. A
		// legacy registry may contain the same logical ID with different casing;
		// when the discovered catalog has one unambiguous match, persist the
		// provider's exact spelling instead of sending a 403/404 request.
		registryNeedsPersist = true
	}
	if syncDefaultRoutes(&next) {
		registryNeedsPersist = true
	}
	if enforceModerationRouteBoundaries(&next) {
		registryNeedsPersist = true
	}
	if ensureObserverRoute(&next) {
		registryNeedsPersist = true
	}
	if ensureConfiguredCatalogEntries(&next) {
		registryNeedsPersist = true
	}
	if ensureDefaultHarnesses(&next) {
		registryNeedsPersist = true
	}
	if err := validateConfig(next); err != nil {
		return err
	}
	state.cfg = next
	state.secrets = secrets
	state.loaded = true
	if registryNeedsPersist || !registryExists && len(next.Channels) > 0 {
		// The first boot performs a safe migration into the new split store.
		// The legacy file remains untouched until the deployment migration has
		// been verified, so a rollback can still use it.
		if err := persistLocked(next, secrets); err != nil {
			return fmt.Errorf("写入模型迁移结果失败: %w", err)
		}
	}
	return nil
}

// enforceModerationRouteBoundaries keeps semantic moderation on its configured
// primary model. The optional observer is strictly an independent telemetry
// route and is disabled unless it names that same model with no fallback.
// Agent routes retain their configured fallback behavior.
func enforceModerationRouteBoundaries(cfg *Config) bool {
	changed := false
	var primary ModelRef
	for i := range cfg.Routes {
		if cfg.Routes[i].ID == "moderation" {
			primary = cfg.Routes[i].Primary
			if len(cfg.Routes[i].Fallback) != 0 {
				cfg.Routes[i].Fallback = nil
				changed = true
			}
			break
		}
	}
	for i := range cfg.Routes {
		route := &cfg.Routes[i]
		if route.ID != "moderation-observer" || !route.Enabled {
			continue
		}
		if primary.ModelID == "" || route.Primary != primary || len(route.Fallback) != 0 {
			route.Enabled = false
			changed = true
		}
	}
	return changed
}

func importLegacyLocked(path string) ([]Channel, map[string]string, []Route) {
	channels := []Channel{}
	secrets := map[string]string{}
	routes := []Route{}
	type legacyService struct {
		ID             string  `json:"id"`
		Name           string  `json:"name"`
		Provider       string  `json:"provider"`
		BaseURL        string  `json:"baseUrl"`
		BaseURLSnake   string  `json:"base_url"`
		Model          string  `json:"model"`
		APIKey         string  `json:"apiKey"`
		APIKeySnake    string  `json:"api_key"`
		Enabled        bool    `json:"enabled"`
		Default        bool    `json:"default"`
		TimeoutSeconds int     `json:"timeoutSeconds"`
		TimeoutSnake   int     `json:"timeout_seconds"`
		MaxTokens      int     `json:"maxTokens"`
		MaxTokensSnake int     `json:"max_tokens"`
		Temperature    float64 `json:"temperature"`
	}
	var legacy struct {
		Services []legacyService `json:"services"`
	}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &legacy)
	}
	for _, item := range legacy.Services {
		base := item.BaseURL
		if base == "" {
			base = item.BaseURLSnake
		}
		key := item.APIKey
		if key == "" {
			key = item.APIKeySnake
		}
		timeout := item.TimeoutSeconds
		if timeout == 0 {
			timeout = item.TimeoutSnake
		}
		maxTokens := item.MaxTokens
		if maxTokens == 0 {
			maxTokens = item.MaxTokensSnake
		}
		if item.ID == "" || base == "" || item.Model == "" {
			continue
		}
		if item.Name == "" {
			item.Name = item.ID
		}
		channels = append(channels, normalizeChannel(Channel{ID: item.ID, Name: item.Name, Provider: item.Provider, BaseURL: base, Enabled: item.Enabled, Default: item.Default, DefaultModel: item.Model, TimeoutSeconds: timeout, MaxTokens: maxTokens, Temperature: item.Temperature}))
		if key != "" {
			secrets[item.ID] = key
		}
		addCatalog(&channels, item.ID, item.Model)
	}
	cfg := common.GetConfig()
	if cfg != nil && cfg.APIBase != "" && cfg.AIModel != "" {
		id := "moderation-default"
		if len(channels) == 0 {
			channels = append(channels, normalizeChannel(Channel{ID: id, Name: "内容审核网关", Provider: "openai-compatible", BaseURL: cfg.APIBase, Enabled: true, Default: true, DefaultModel: cfg.AIModel, TimeoutSeconds: 45, MaxTokens: 800, Temperature: .1}))
		} else {
			found := false
			for i := range channels {
				if channels[i].BaseURL == cfg.APIBase {
					id = channels[i].ID
					found = true
					if channels[i].DefaultModel == "" {
						channels[i].DefaultModel = cfg.AIModel
					}
					break
				}
			}
			if !found {
				channels = append(channels, normalizeChannel(Channel{ID: id, Name: "内容审核网关", Provider: "openai-compatible", BaseURL: cfg.APIBase, Enabled: true, Default: false, DefaultModel: cfg.AIModel, TimeoutSeconds: 45, MaxTokens: 800, Temperature: .1}))
			}
		}
		if _, ok := secrets[id]; !ok && strings.TrimSpace(cfg.APIKey) != "" {
			secrets[id] = strings.TrimSpace(cfg.APIKey)
		}
		addCatalog(&channels, id, cfg.AIModel)
		fallback := make([]ModelRef, 0, len(cfg.AIFallbackModels))
		for _, modelID := range cfg.AIFallbackModels {
			if strings.TrimSpace(modelID) == "" {
				continue
			}
			addCatalog(&channels, id, modelID)
			fallback = append(fallback, ModelRef{ChannelID: id, ModelID: modelID})
		}
		routes = append(routes, Route{ID: "moderation", Name: "内容审核", Enabled: true, Primary: ModelRef{ChannelID: id, ModelID: cfg.AIModel}, Fallback: fallback})
	}
	if len(routes) == 0 && len(channels) > 0 {
		primary := firstDefaultRef(channels)
		if primary.ModelID != "" {
			routes = append(routes, Route{ID: "agent-default", Name: "Agent 默认", Enabled: true, Primary: primary})
		}
	}
	if len(routes) > 0 {
		primary := routes[0].Primary
		routes = append(routes, Route{ID: "moderation-observer", Name: "内容审核观察", Enabled: false, Primary: primary})
	}
	return channels, secrets, routes
}

func addCatalog(channels *[]Channel, channelID, modelID string) {
	for i := range *channels {
		if (*channels)[i].ID == channelID {
			for _, item := range (*channels)[i].Models {
				if item.ID == modelID {
					return
				}
			}
			(*channels)[i].Models = append((*channels)[i].Models, Catalog{ChannelID: channelID, ID: modelID, Name: modelID, Available: false, Source: "configured", AvailabilityReason: "legacy_configuration"})
		}
	}
}

func firstDefaultRef(channels []Channel) ModelRef {
	for _, c := range channels {
		if c.Enabled && c.Default && c.DefaultModel != "" {
			return ModelRef{ChannelID: c.ID, ModelID: c.DefaultModel}
		}
	}
	for _, c := range channels {
		if c.Enabled && c.DefaultModel != "" {
			return ModelRef{ChannelID: c.ID, ModelID: c.DefaultModel}
		}
	}
	return ModelRef{}
}

func Snapshot() Config {
	state.RLock()
	defer state.RUnlock()
	return cloneConfig(state.cfg)
}

func PublicProfile() Profile {
	state.RLock()
	defer state.RUnlock()
	return publicProfileLocked(state.cfg)
}

func cloneConfig(in Config) Config {
	out := in
	out.Channels = append([]Channel(nil), in.Channels...)
	out.Catalog = append([]Catalog(nil), in.Catalog...)
	out.Routes = append([]Route(nil), in.Routes...)
	out.Harnesses = cloneHarnesses(in.Harnesses)
	return out
}

func publicProfileLocked(cfg Config) Profile {
	channels := make([]PublicChannel, 0, len(cfg.Channels))
	for _, channel := range cfg.Channels {
		catalog := catalogForChannel(cfg.Catalog, channel.ID)
		discoveryAt := ""
		for _, item := range catalog {
			if item.LastSeenAt > discoveryAt {
				discoveryAt = item.LastSeenAt
			}
		}
		channels = append(channels, PublicChannel{ID: channel.ID, Name: channel.Name, Provider: channel.Provider, BaseURL: channel.BaseURL, APIKeyConfigured: strings.TrimSpace(channel.APIKey) != "", Enabled: channel.Enabled, Default: channel.Default, DefaultModel: channel.DefaultModel, TimeoutSeconds: channel.TimeoutSeconds, MaxTokens: channel.MaxTokens, Temperature: channel.Temperature, SecretVersion: channel.SecretVersion, UpdatedAt: channel.UpdatedAt, DiscoveryAt: discoveryAt, ModelCount: len(catalog)})
	}
	sort.Slice(channels, func(i, j int) bool { return channels[i].ID < channels[j].ID })
	models := dedupeCatalog(append([]Catalog(nil), cfg.Catalog...))
	sort.Slice(models, func(i, j int) bool {
		if models[i].ChannelID == models[j].ChannelID {
			return models[i].ID < models[j].ID
		}
		return models[i].ChannelID < models[j].ChannelID
	})
	routes := make([]PublicRoute, 0, len(cfg.Routes))
	for _, route := range cfg.Routes {
		routes = append(routes, PublicRoute{ID: route.ID, Name: route.Name, Enabled: route.Enabled, Primary: route.Primary, Fallback: append([]ModelRef(nil), route.Fallback...)})
	}
	sort.Slice(routes, func(i, j int) bool { return routes[i].ID < routes[j].ID })
	harnesses := make([]PublicHarness, 0, len(cfg.Harnesses))
	for _, harness := range cfg.Harnesses {
		harnesses = append(harnesses, publicHarness(harness))
	}
	sortPublicHarnesses(harnesses)
	return Profile{Version: cfg.Version, UpdatedAt: cfg.UpdatedAt, Channels: channels, Models: models, Routes: routes, Harnesses: harnesses}
}

func catalogForChannel(catalog []Catalog, channelID string) []Catalog {
	items := make([]Catalog, 0)
	for _, item := range catalog {
		if item.ChannelID == channelID {
			item.Capabilities = append([]string(nil), item.Capabilities...)
			items = append(items, item)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items
}

func replaceCatalog(old []Catalog, channelID string, items []Catalog, at string) []Catalog {
	result := make([]Catalog, 0, len(old)+len(items))
	for _, item := range old {
		if item.ChannelID != channelID {
			result = append(result, item)
		}
	}
	if len(items) > maxModelsPerChannel {
		items = items[:maxModelsPerChannel]
	}
	for _, item := range items {
		item.ChannelID = channelID
		item.Available = true
		if item.Source == "" {
			item.Source = "provider"
		}
		item.AvailabilityReason = ""
		item.LastSeenAt = at
		result = append(result, item)
	}
	return dedupeCatalog(result)
}

// dedupeCatalog makes migration and provider responses idempotent. A legacy
// registry can contain the same model once from the old Agent service and
// once from environment discovery; the public catalog must present one
// selectable model per channel while retaining the richer metadata.
func dedupeCatalog(items []Catalog) []Catalog {
	result := make([]Catalog, 0, len(items))
	indexes := make(map[string]int, len(items))
	for _, item := range items {
		item.ChannelID = strings.TrimSpace(item.ChannelID)
		item.ID = strings.TrimSpace(item.ID)
		if item.ChannelID == "" || item.ID == "" {
			continue
		}
		if item.Name == "" {
			item.Name = item.ID
		}
		key := item.ChannelID + "\x00" + item.ID
		if index, ok := indexes[key]; ok {
			current := &result[index]
			if current.Name == "" {
				current.Name = item.Name
			}
			if current.OwnedBy == "" {
				current.OwnedBy = item.OwnedBy
			}
			if len(current.Capabilities) == 0 {
				current.Capabilities = append([]string(nil), item.Capabilities...)
			}
			if current.ContextWindow == 0 {
				current.ContextWindow = item.ContextWindow
			}
			if item.Available {
				current.Available = true
				if item.Source != "" {
					current.Source = item.Source
				}
				current.AvailabilityReason = ""
			} else if current.Source == "" && item.Source != "" {
				current.Source = item.Source
				current.AvailabilityReason = item.AvailabilityReason
			}
			if item.LastSeenAt > current.LastSeenAt {
				current.LastSeenAt = item.LastSeenAt
			}
			continue
		}
		indexes[key] = len(result)
		item.Capabilities = append([]string(nil), item.Capabilities...)
		result = append(result, item)
	}
	return result
}

func removeChannelRefs(routes []Route, channelID string) []Route {
	result := make([]Route, 0, len(routes))
	for _, route := range routes {
		if route.Primary.ChannelID == channelID {
			continue
		}
		fallback := route.Fallback[:0]
		for _, ref := range route.Fallback {
			if ref.ChannelID != channelID {
				fallback = append(fallback, ref)
			}
		}
		route.Fallback = fallback
		result = append(result, route)
	}
	return result
}

func publishLocked(action string) (Profile, error) {
	next := cloneConfig(state.cfg)
	next.Version++
	next.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	for i := range next.Channels {
		next.Channels[i].APIKey = state.secrets[next.Channels[i].ID]
		next.Channels[i].SecretVersion = secretVersion(next.Channels[i].APIKey)
	}
	normalizeModelReferences(&next)
	ensureConfiguredCatalogEntries(&next)
	if err := validateConfig(next); err != nil {
		return publicProfileLocked(state.cfg), err
	}
	if err := persistLocked(next, state.secrets); err != nil {
		return publicProfileLocked(state.cfg), err
	}
	state.cfg = next
	_ = action // action is intentionally not written to an audit row with secrets.
	return publicProfileLocked(next), nil
}

func persistLocked(cfg Config, secrets map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(state.registryPath), secretDirectoryMode); err != nil {
		return err
	}
	disk := diskConfig{Version: cfg.Version, UpdatedAt: cfg.UpdatedAt, Channels: make([]diskChannel, 0, len(cfg.Channels)), Catalog: cfg.Catalog, Routes: cfg.Routes, Harnesses: cloneHarnesses(cfg.Harnesses)}
	for _, channel := range cfg.Channels {
		disk.Channels = append(disk.Channels, diskChannel{ID: channel.ID, Name: channel.Name, Provider: channel.Provider, BaseURL: channel.BaseURL, Enabled: channel.Enabled, Default: channel.Default, DefaultModel: channel.DefaultModel, TimeoutSeconds: channel.TimeoutSeconds, MaxTokens: channel.MaxTokens, Temperature: channel.Temperature, UpdatedAt: channel.UpdatedAt})
	}
	publicRaw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicWrite(state.registryPath, publicRaw, registryFileMode); err != nil {
		return err
	}
	secretRaw, err := json.MarshalIndent(secrets, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicWrite(state.secretPath, secretRaw, secretFileMode); err != nil {
		return err
	}
	return nil
}

func atomicWrite(path string, raw []byte, mode os.FileMode) error {
	if err := common.GuardTestWrite(path); err != nil { // R125
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), secretDirectoryMode); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".model-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func secretVersion(key string) int64 {
	if strings.TrimSpace(key) == "" {
		return 0
	}
	// A stable non-secret marker lets operators see that a secret changed
	// without revealing a hash or the key itself through the public API.
	return 1
}

func ctxOrBackground(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// ResetForTest clears global state without touching files owned by a caller.
func ResetForTest() {
	state.Lock()
	state.registryPath = ""
	state.secretPath = ""
	state.legacyPath = ""
	state.cfg = Config{Version: registryVersion}
	state.secrets = map[string]string{}
	state.loaded = false
	state.Unlock()
	resetRuntimeForTest()
}

// StartAutoDiscovery refreshes enabled channel catalogs periodically. It is
// intentionally server-side: the browser never contacts a provider and never
// needs to hold a credential. A failed refresh keeps the last known catalog.
func StartAutoDiscovery(interval time.Duration) func() {
	if interval <= 0 {
		interval = 15 * time.Minute
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		refresh := func() {
			for _, channel := range Snapshot().Channels {
				if !channel.Enabled {
					continue
				}
				if _, err := Discover(ctx, channel.ID); err != nil && ctx.Err() == nil {
					log.Printf("[model-discovery] channel=%s refresh failed: %v", channel.ID, err)
				}
			}
		}
		// Populate a newly configured center immediately. The old behavior
		// waited for the first 15-minute tick, leaving the UI and Agent with a
		// stale/empty catalog after a restart.
		refresh()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				refresh()
			case <-ctx.Done():
				return
			}
		}
	}()
	return cancel
}
