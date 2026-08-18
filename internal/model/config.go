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
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"tg-go-bot/internal/common"
)

const (
	registryVersion       = 1
	maxChannels           = 64
	maxModelsPerChannel   = 512
	maxIDRunes            = 96
	maxNameRunes          = 160
	maxURLRunes           = 2048
	maxKeyRunes           = 4096
	maxTimeoutSeconds     = 120
	minTimeoutSeconds     = 5
	maxTokensLimit        = 4096
	minTokensLimit        = 32
	maxTemperature        = 2
	maxMessageCount       = 64
	maxMessageRunes       = 30000
	maxContextRunes       = 160000
	registryFileMode      = 0600
	secretDirectoryMode   = 0700
	secretFileMode        = 0600
	discoveryTimeout      = 15 * time.Second
	maxDiscoveryBodyBytes = 2 << 20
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
	LastSeenAt    string   `json:"lastSeenAt,omitempty"`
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
	return "/var/lib/tg-go-bot/model-registry.json"
}

func DefaultSecretPath() string {
	if p := strings.TrimSpace(os.Getenv("MODEL_SECRETS_PATH")); p != "" {
		return p
	}
	if p := strings.TrimSpace(common.GetConfigPath()); p != "" {
		return filepath.Join(filepath.Dir(p), "model-secrets.json")
	}
	return "/var/lib/tg-go-bot/model-secrets.json"
}

func DefaultLegacyAgentPath() string {
	if p := strings.TrimSpace(os.Getenv("AGENT_SERVICES_PATH")); p != "" {
		return p
	}
	if p := strings.TrimSpace(common.GetConfigPath()); p != "" {
		return filepath.Join(filepath.Dir(p), "agent-services.json")
	}
	return "/var/lib/tg-go-bot/agent-services.json"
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

func RegistryPath() string { state.RLock(); defer state.RUnlock(); return state.registryPath }
func SecretPath() string   { state.RLock(); defer state.RUnlock(); return state.secretPath }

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
	if syncDefaultRoutes(&next) {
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
			(*channels)[i].Models = append((*channels)[i].Models, Catalog{ChannelID: channelID, ID: modelID, Name: modelID, Available: true})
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

func GetHarness(id string) (Harness, bool) {
	state.RLock()
	defer state.RUnlock()
	id = strings.TrimSpace(id)
	for _, harness := range state.cfg.Harnesses {
		if harness.ID == id {
			harness.Tools = append([]string(nil), harness.Tools...)
			return harness, true
		}
	}
	return Harness{}, false
}

func UpsertHarness(expectedVersion int64, input HarnessInput) (Profile, error) {
	state.Lock()
	defer state.Unlock()
	if err := ensureReadyLocked(); err != nil {
		return publicProfileLocked(state.cfg), err
	}
	if state.cfg.Version != expectedVersion {
		return publicProfileLocked(state.cfg), fmt.Errorf("resource version conflict: current=%d expected=%d", state.cfg.Version, expectedVersion)
	}
	harness := normalizeHarness(Harness{ID: input.ID, Name: input.Name, RouteID: input.RouteID, SystemPrompt: input.SystemPrompt, OutputSchema: input.OutputSchema, Tools: input.Tools, ContextScope: input.ContextScope, MaxTurns: input.MaxTurns, MaxTokens: input.MaxTokens, Temperature: input.Temperature, RequireConfirmation: input.RequireConfirmation})
	routes := routesToMap(state.cfg.Routes)
	if route, ok := routes[harness.RouteID]; !ok || !route.Enabled {
		return publicProfileLocked(state.cfg), fmt.Errorf("Harness %s 关联的模型路由不可用: %s", harness.ID, harness.RouteID)
	}
	if err := validateHarness(harness, routes); err != nil {
		return publicProfileLocked(state.cfg), err
	}
	harness.UpdatedAt = harnessNow()
	if index := harnessIndex(state.cfg.Harnesses, harness.ID); index >= 0 {
		harness.UpdatedAt = state.cfg.Harnesses[index].UpdatedAt
		state.cfg.Harnesses[index] = harness
	} else {
		if len(state.cfg.Harnesses) >= maxHarnesses {
			return publicProfileLocked(state.cfg), fmt.Errorf("Harness 最多 %d 个", maxHarnesses)
		}
		state.cfg.Harnesses = append(state.cfg.Harnesses, harness)
	}
	return publishLocked("harness_upsert")
}

func DeleteHarness(expectedVersion int64, id string) (Profile, error) {
	state.Lock()
	defer state.Unlock()
	if err := ensureReadyLocked(); err != nil {
		return publicProfileLocked(state.cfg), err
	}
	if state.cfg.Version != expectedVersion {
		return publicProfileLocked(state.cfg), fmt.Errorf("resource version conflict: current=%d expected=%d", state.cfg.Version, expectedVersion)
	}
	id = strings.TrimSpace(id)
	if isBuiltinHarness(id) {
		return publicProfileLocked(state.cfg), fmt.Errorf("内置 Harness 不允许删除: %s", id)
	}
	index := harnessIndex(state.cfg.Harnesses, id)
	if index < 0 {
		return publicProfileLocked(state.cfg), fmt.Errorf("Harness 不存在: %s", id)
	}
	state.cfg.Harnesses = append(state.cfg.Harnesses[:index], state.cfg.Harnesses[index+1:]...)
	return publishLocked("harness_delete")
}

func harnessIndex(values []Harness, id string) int {
	for index, value := range values {
		if value.ID == id {
			return index
		}
	}
	return -1
}

func isBuiltinHarness(id string) bool {
	switch strings.TrimSpace(id) {
	case "console-config", "ban-judgement", "private-chat", "group-chat":
		return true
	default:
		return false
	}
}

func GetChannel(id string) (Channel, bool) {
	state.RLock()
	defer state.RUnlock()
	for _, channel := range state.cfg.Channels {
		if channel.ID == strings.TrimSpace(id) {
			channel.Models = catalogForChannel(state.cfg.Catalog, channel.ID)
			channel.APIKey = state.secrets[channel.ID]
			return channel, true
		}
	}
	return Channel{}, false
}

func UpsertChannel(expectedVersion int64, input ChannelInput) (Profile, error) {
	state.Lock()
	defer state.Unlock()
	if err := ensureReadyLocked(); err != nil {
		return publicProfileLocked(state.cfg), err
	}
	if state.cfg.Version != expectedVersion {
		return publicProfileLocked(state.cfg), fmt.Errorf("resource version conflict: current=%d expected=%d", state.cfg.Version, expectedVersion)
	}
	id := strings.TrimSpace(input.ID)
	var old *Channel
	for i := range state.cfg.Channels {
		if state.cfg.Channels[i].ID == id {
			copy := state.cfg.Channels[i]
			old = &copy
			break
		}
	}
	key := strings.TrimSpace(input.APIKey)
	if key == "" && old != nil {
		key = state.secrets[id]
	}
	channel := normalizeChannel(Channel{ID: id, Name: strings.TrimSpace(input.Name), Provider: strings.TrimSpace(input.Provider), BaseURL: strings.TrimSpace(input.BaseURL), Enabled: input.Enabled, Default: input.Default, DefaultModel: strings.TrimSpace(input.DefaultModel), TimeoutSeconds: input.TimeoutSeconds, MaxTokens: input.MaxTokens, Temperature: input.Temperature, APIKey: key})
	if err := validateChannel(channel); err != nil {
		return publicProfileLocked(state.cfg), err
	}
	if old == nil && len(state.cfg.Channels) >= maxChannels {
		return publicProfileLocked(state.cfg), fmt.Errorf("模型渠道最多 %d 个", maxChannels)
	}
	if old != nil {
		channel.UpdatedAt = old.UpdatedAt
		channel.Models = old.Models
		for i := range state.cfg.Channels {
			if state.cfg.Channels[i].ID == id {
				state.cfg.Channels[i] = channel
			}
		}
	} else {
		state.cfg.Channels = append(state.cfg.Channels, channel)
	}
	if key == "" {
		delete(state.secrets, id)
	} else {
		state.secrets[id] = key
	}
	normalizeDefaults(&state.cfg)
	syncDefaultRoutes(&state.cfg)
	return publishLocked("channel_upsert")
}

func DeleteChannel(expectedVersion int64, id string) (Profile, error) {
	state.Lock()
	defer state.Unlock()
	if err := ensureReadyLocked(); err != nil {
		return publicProfileLocked(state.cfg), err
	}
	if state.cfg.Version != expectedVersion {
		return publicProfileLocked(state.cfg), fmt.Errorf("resource version conflict: current=%d expected=%d", state.cfg.Version, expectedVersion)
	}
	id = strings.TrimSpace(id)
	index := -1
	for i := range state.cfg.Channels {
		if state.cfg.Channels[i].ID == id {
			index = i
			break
		}
	}
	if index < 0 {
		return publicProfileLocked(state.cfg), fmt.Errorf("模型渠道不存在: %s", id)
	}
	state.cfg.Channels = append(state.cfg.Channels[:index], state.cfg.Channels[index+1:]...)
	delete(state.secrets, id)
	filtered := state.cfg.Catalog[:0]
	for _, item := range state.cfg.Catalog {
		if item.ChannelID != id {
			filtered = append(filtered, item)
		}
	}
	state.cfg.Catalog = filtered
	state.cfg.Routes = removeChannelRefs(state.cfg.Routes, id)
	normalizeDefaults(&state.cfg)
	syncDefaultRoutes(&state.cfg)
	return publishLocked("channel_delete")
}

func SetSecret(expectedVersion int64, id, apiKey string) (Profile, error) {
	state.Lock()
	defer state.Unlock()
	if err := ensureReadyLocked(); err != nil {
		return publicProfileLocked(state.cfg), err
	}
	if state.cfg.Version != expectedVersion {
		return publicProfileLocked(state.cfg), fmt.Errorf("resource version conflict: current=%d expected=%d", state.cfg.Version, expectedVersion)
	}
	if _, ok := findChannelLocked(id); !ok {
		return publicProfileLocked(state.cfg), fmt.Errorf("模型渠道不存在: %s", id)
	}
	apiKey = strings.TrimSpace(apiKey)
	if utf8.RuneCountInString(apiKey) > maxKeyRunes {
		return publicProfileLocked(state.cfg), errors.New("Token 过长")
	}
	if apiKey == "" {
		delete(state.secrets, id)
	} else {
		state.secrets[strings.TrimSpace(id)] = apiKey
	}
	return publishLocked("secret_update")
}

func Discover(ctx context.Context, id string) (Profile, error) {
	state.RLock()
	channel, ok := findChannelLocked(id)
	key := state.secrets[strings.TrimSpace(id)]
	state.RUnlock()
	if !ok {
		return PublicProfile(), fmt.Errorf("模型渠道不存在: %s", id)
	}
	channel.APIKey = key
	ctx, cancel := context.WithTimeout(ctxOrBackground(ctx), discoveryTimeout)
	defer cancel()
	items, err := discoverChannel(ctx, channel)
	if err != nil {
		return PublicProfile(), err
	}
	state.Lock()
	defer state.Unlock()
	if _, ok := findChannelLocked(id); !ok {
		return publicProfileLocked(state.cfg), fmt.Errorf("模型渠道已删除: %s", id)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	state.cfg.Catalog = replaceCatalog(state.cfg.Catalog, strings.TrimSpace(id), items, now)
	for i := range state.cfg.Channels {
		if state.cfg.Channels[i].ID == strings.TrimSpace(id) {
			state.cfg.Channels[i].Models = items
			state.cfg.Channels[i].UpdatedAt = now
			if state.cfg.Channels[i].DefaultModel == "" && len(items) > 0 {
				state.cfg.Channels[i].DefaultModel = items[0].ID
			}
		}
	}
	syncDefaultRoutes(&state.cfg)
	return publishLocked("model_discover")
}

func TestChannel(ctx context.Context, id, oneTimeKey string) (TestResult, error) {
	state.RLock()
	channel, ok := findChannelLocked(id)
	storedKey := state.secrets[strings.TrimSpace(id)]
	state.RUnlock()
	if !ok {
		return TestResult{}, fmt.Errorf("模型渠道不存在: %s", id)
	}
	if strings.TrimSpace(oneTimeKey) != "" {
		storedKey = strings.TrimSpace(oneTimeKey)
	}
	channel.APIKey = storedKey
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctxOrBackground(ctx), discoveryTimeout)
	defer cancel()
	items, err := discoverChannel(ctx, channel)
	if err != nil {
		return TestResult{OK: false, LatencyMs: time.Since(start).Milliseconds()}, err
	}
	result := TestResult{OK: true, LatencyMs: time.Since(start).Milliseconds(), ModelCount: len(items)}
	if len(items) > 0 {
		result.SampleModel = items[0].ID
	}
	return result, nil
}

type TestResult struct {
	OK          bool   `json:"ok"`
	LatencyMs   int64  `json:"latencyMs"`
	ModelCount  int    `json:"modelCount"`
	SampleModel string `json:"sampleModel,omitempty"`
}

func updateCatalogLocked(channelID string, items []Catalog) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	state.cfg.Catalog = replaceCatalog(state.cfg.Catalog, channelID, items, now)
	for i := range state.cfg.Channels {
		if state.cfg.Channels[i].ID == channelID {
			state.cfg.Channels[i].Models = items
			state.cfg.Channels[i].UpdatedAt = now
		}
	}
}

func findChannelLocked(id string) (Channel, bool) {
	id = strings.TrimSpace(id)
	for _, channel := range state.cfg.Channels {
		if channel.ID == id {
			channel.Models = catalogForChannel(state.cfg.Catalog, id)
			channel.APIKey = state.secrets[id]
			return channel, true
		}
	}
	return Channel{}, false
}

func ensureReadyLocked() error {
	if !state.loaded {
		return errors.New("模型中心尚未加载")
	}
	return nil
}

func validateConfig(cfg Config) error {
	seen := map[string]bool{}
	channels := map[string]Channel{}
	for _, channel := range cfg.Channels {
		if seen[channel.ID] {
			return fmt.Errorf("模型渠道 ID 重复: %s", channel.ID)
		}
		seen[channel.ID] = true
		if err := validateChannel(channel); err != nil {
			return err
		}
		channels[channel.ID] = channel
	}
	routes := map[string]bool{}
	for _, route := range cfg.Routes {
		if route.ID == "" || routes[route.ID] {
			return errors.New("模型路由无效")
		}
		routes[route.ID] = true
		if route.Enabled {
			if route.Primary.ChannelID == "" || route.Primary.ModelID == "" {
				return errors.New("模型路由无效")
			}
			if err := validateRouteRef(channels, route.Primary, "主模型"); err != nil {
				return fmt.Errorf("模型路由 %s: %w", route.ID, err)
			}
			for _, ref := range route.Fallback {
				if err := validateRouteRef(channels, ref, "备用模型"); err != nil {
					return fmt.Errorf("模型路由 %s: %w", route.ID, err)
				}
			}
		}
	}
	harnesses := map[string]bool{}
	for _, harness := range cfg.Harnesses {
		if harnesses[harness.ID] {
			return fmt.Errorf("Harness ID 重复: %s", harness.ID)
		}
		harnesses[harness.ID] = true
		if err := validateHarness(harness, routesToMap(cfg.Routes)); err != nil {
			return err
		}
	}
	return nil
}

func routesToMap(routes []Route) map[string]Route {
	result := make(map[string]Route, len(routes))
	for _, route := range routes {
		result[route.ID] = route
	}
	return result
}

func validateRouteRef(channels map[string]Channel, ref ModelRef, label string) error {
	channel, ok := channels[strings.TrimSpace(ref.ChannelID)]
	if !ok {
		return fmt.Errorf("%s渠道不存在: %s", label, ref.ChannelID)
	}
	if !channel.Enabled {
		return fmt.Errorf("%s渠道未启用: %s", label, ref.ChannelID)
	}
	if strings.TrimSpace(ref.ModelID) == "" {
		return fmt.Errorf("%s模型不能为空", label)
	}
	return nil
}

func validateChannel(channel Channel) error {
	if channel.ID == "" || utf8.RuneCountInString(channel.ID) > maxIDRunes {
		return errors.New("模型渠道 ID 无效")
	}
	if channel.Name == "" || utf8.RuneCountInString(channel.Name) > maxNameRunes {
		return errors.New("模型渠道名称无效")
	}
	if channel.Provider == "" {
		channel.Provider = "openai-compatible"
	}
	if channel.Provider != "openai-compatible" {
		return fmt.Errorf("暂不支持模型协议: %s", channel.Provider)
	}
	if utf8.RuneCountInString(channel.BaseURL) > maxURLRunes {
		return errors.New("模型网关地址过长")
	}
	u, err := url.Parse(strings.TrimSpace(channel.BaseURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("模型网关地址必须是 http/https，且不能包含用户凭据、查询参数或片段")
	}
	if utf8.RuneCountInString(channel.DefaultModel) > maxNameRunes {
		return errors.New("默认模型名称无效")
	}
	if channel.TimeoutSeconds != 0 && (channel.TimeoutSeconds < minTimeoutSeconds || channel.TimeoutSeconds > maxTimeoutSeconds) {
		return fmt.Errorf("超时时间应在 %d-%d 秒", minTimeoutSeconds, maxTimeoutSeconds)
	}
	if channel.MaxTokens != 0 && (channel.MaxTokens < minTokensLimit || channel.MaxTokens > maxTokensLimit) {
		return fmt.Errorf("最大输出应在 %d-%d token", minTokensLimit, maxTokensLimit)
	}
	if channel.Temperature < 0 || channel.Temperature > maxTemperature {
		return fmt.Errorf("温度应在 0-%d", maxTemperature)
	}
	return nil
}

func normalizeChannel(channel Channel) Channel {
	if channel.Provider == "" {
		channel.Provider = "openai-compatible"
	}
	if channel.TimeoutSeconds == 0 {
		channel.TimeoutSeconds = 45
	}
	if channel.MaxTokens == 0 {
		channel.MaxTokens = 800
	}
	return channel
}

func normalizeDefaults(cfg *Config) bool {
	changed := false
	defaultIndex := -1
	first := -1
	for i := range cfg.Channels {
		if cfg.Channels[i].Enabled && first < 0 {
			first = i
		}
		if cfg.Channels[i].Enabled && cfg.Channels[i].Default && defaultIndex < 0 {
			defaultIndex = i
		}
	}
	if defaultIndex < 0 {
		defaultIndex = first
	}
	for i := range cfg.Channels {
		want := i == defaultIndex
		if cfg.Channels[i].Default != want {
			changed = true
		}
		cfg.Channels[i].Default = want
	}
	return changed
}

// syncDefaultRoutes keeps the built-in moderation route aligned with the
// global default channel. Agent profiles may opt into an explicit model
// reference, but moderation should not retain a stale legacy env model after
// an administrator changes the default in the model center.
func syncDefaultRoutes(cfg *Config) bool {
	before := append([]Route(nil), cfg.Routes...)
	primary := firstDefaultRef(cfg.Channels)
	if primary.ModelID == "" {
		for _, builtIn := range []struct{ id, name string }{{id: "moderation", name: "内容审核"}, {id: "agent-default", name: "Agent 默认"}} {
			found := false
			for i := range cfg.Routes {
				if cfg.Routes[i].ID != builtIn.id {
					continue
				}
				cfg.Routes[i].Enabled = false
				found = true
				break
			}
			if !found {
				cfg.Routes = append(cfg.Routes, Route{ID: builtIn.id, Name: builtIn.name, Enabled: false})
			}
		}
		return !reflect.DeepEqual(before, cfg.Routes)
	}
	fallback := make([]ModelRef, 0, len(cfg.Channels)+3)
	for _, channel := range cfg.Channels {
		if channel.Enabled && channel.ID != primary.ChannelID && channel.DefaultModel != "" {
			fallback = append(fallback, ModelRef{ChannelID: channel.ID, ModelID: channel.DefaultModel})
		}
	}
	// A single provider channel can expose several discovered models. Keep
	// built-in routes resilient when the selected reasoning model returns a
	// truncated response: use only models already discovered for this channel,
	// with the known low-latency fallbacks first. This remains model-center
	// state, not a business-module dependency or a second Agent configuration.
	fallback = append(fallback, sameChannelFallbacks(*cfg, primary)...)
	moderationRoute := false
	for i := range cfg.Routes {
		if cfg.Routes[i].ID == "moderation" {
			cfg.Routes[i].Enabled = true
			cfg.Routes[i].Primary = primary
			cfg.Routes[i].Fallback = fallback
			moderationRoute = true
			break
		}
	}
	if !moderationRoute {
		cfg.Routes = append(cfg.Routes, Route{ID: "moderation", Name: "内容审核", Enabled: true, Primary: primary, Fallback: fallback})
	}
	for i := range cfg.Routes {
		if cfg.Routes[i].ID == "agent-default" {
			cfg.Routes[i].Enabled = true
			cfg.Routes[i].Primary = primary
			cfg.Routes[i].Fallback = append([]ModelRef(nil), fallback...)
			return !reflect.DeepEqual(before, cfg.Routes)
		}
	}
	cfg.Routes = append(cfg.Routes, Route{ID: "agent-default", Name: "Agent 默认", Enabled: true, Primary: primary, Fallback: fallback})
	return !reflect.DeepEqual(before, cfg.Routes)
}

func sameChannelFallbacks(cfg Config, primary ModelRef) []ModelRef {
	if strings.TrimSpace(primary.ChannelID) == "" {
		return nil
	}
	available := map[string]bool{}
	for _, item := range catalogForChannel(cfg.Catalog, primary.ChannelID) {
		if strings.TrimSpace(item.ID) != "" && item.ID != primary.ModelID {
			available[item.ID] = true
		}
	}
	for _, channel := range cfg.Channels {
		if channel.ID != primary.ChannelID {
			continue
		}
		for _, item := range channel.Models {
			if strings.TrimSpace(item.ID) != "" && item.ID != primary.ModelID {
				available[item.ID] = true
			}
		}
	}
	if len(available) == 0 {
		return nil
	}
	preferred := []string{"deepseek-v4-flash", "Hermes3.6-35B-A3B", "qwen3.6-35b-a3b"}
	result := make([]ModelRef, 0, 3)
	seen := map[string]bool{}
	add := func(modelID string) {
		if !available[modelID] || seen[modelID] || len(result) >= 3 {
			return
		}
		seen[modelID] = true
		result = append(result, ModelRef{ChannelID: primary.ChannelID, ModelID: modelID})
	}
	for _, modelID := range preferred {
		add(modelID)
	}
	remaining := make([]string, 0, len(available))
	for modelID := range available {
		if !seen[modelID] {
			remaining = append(remaining, modelID)
		}
	}
	sort.Strings(remaining)
	for _, modelID := range remaining {
		add(modelID)
	}
	return result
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
