// Package agent owns the optional conversational Agent runtime.
//
// Agent configuration is deliberately separate from moderation settings and
// from the Telegram control contract. The control API is only an adapter;
// this package remains usable by the bot runtime without importing 8099 code.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/model"
)

const (
	configVersion       = 1
	maxServices         = 32
	maxIDRunes          = 64
	maxNameRunes        = 120
	maxPromptRunes      = 4000
	maxServiceKeyRunes  = 4096
	maxMessageRunes     = 8000
	maxSessionTurns     = 20
	maxTimeoutSeconds   = 120
	minTimeoutSeconds   = 5
	maxTokensLimit      = 4096
	minTokensLimit      = 32
	maxTemperature      = 2
	configFileMode      = 0600
	configDirectoryMode = 0700
)

// Service is the runtime representation. APIKey is intentionally excluded
// from JSON so public profiles can never accidentally expose it.
type Service struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Provider       string  `json:"provider"`
	BaseURL        string  `json:"baseUrl"`
	Model          string  `json:"model"`
	APIKey         string  `json:"-"`
	Enabled        bool    `json:"enabled"`
	Default        bool    `json:"default"`
	TimeoutSeconds int     `json:"timeoutSeconds"`
	MaxTokens      int     `json:"maxTokens"`
	Temperature    float64 `json:"temperature"`
	SystemPrompt   string  `json:"systemPrompt,omitempty"`
	UpdatedAt      string  `json:"updatedAt,omitempty"`
	KeyFromEnv     bool    `json:"-"`
}

// ServiceInput is the write payload accepted by the Control API. An empty
// APIKey means “keep the existing key” for an update.
type ServiceInput struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Provider       string  `json:"provider"`
	BaseURL        string  `json:"baseUrl"`
	Model          string  `json:"model"`
	APIKey         string  `json:"apiKey"`
	Enabled        bool    `json:"enabled"`
	Default        bool    `json:"default"`
	TimeoutSeconds int     `json:"timeoutSeconds"`
	MaxTokens      int     `json:"maxTokens"`
	Temperature    float64 `json:"temperature"`
	SystemPrompt   string  `json:"systemPrompt"`
}

// PublicService never contains the credential. It is the only service shape
// returned from the control surface.
type PublicService struct {
	ID               string  `json:"id"`
	Name             string  `json:"name"`
	Provider         string  `json:"provider"`
	BaseURL          string  `json:"baseUrl"`
	Model            string  `json:"model"`
	APIKeyConfigured bool    `json:"apiKeyConfigured"`
	Enabled          bool    `json:"enabled"`
	Default          bool    `json:"default"`
	TimeoutSeconds   int     `json:"timeoutSeconds"`
	MaxTokens        int     `json:"maxTokens"`
	Temperature      float64 `json:"temperature"`
	SystemPrompt     string  `json:"systemPrompt,omitempty"`
	UpdatedAt        string  `json:"updatedAt,omitempty"`
}

// Policy controls where the conversation module can respond. Group messages
// require an explicit /chat command or a mention by default.
type Policy struct {
	Enabled             bool    `json:"enabled"`
	PrivateEnabled      bool    `json:"privateEnabled"`
	GroupEnabled        bool    `json:"groupEnabled"`
	GroupRequireMention bool    `json:"groupRequireMention"`
	GroupAllowCommands  bool    `json:"groupAllowCommands"`
	MaxTurns            int     `json:"maxTurns"`
	MaxMessageRunes     int     `json:"maxMessageRunes"`
	MaxReplyRunes       int     `json:"maxReplyRunes"`
	AllowedGroups       []int64 `json:"allowedGroups,omitempty"`
	UserCooldownSeconds int     `json:"userCooldownSeconds,omitempty"`
	UserDailyLimit      int     `json:"userDailyLimit,omitempty"`
}

func DefaultPolicy() Policy {
	return Policy{Enabled: true, PrivateEnabled: true, GroupEnabled: false, GroupRequireMention: true, GroupAllowCommands: true, MaxTurns: 8, MaxMessageRunes: 2000, MaxReplyRunes: 3800}
}

func validatePolicy(p Policy) error {
	if p.MaxTurns < 1 || p.MaxTurns > maxSessionTurns {
		return fmt.Errorf("对话轮数应在 1-%d", maxSessionTurns)
	}
	if p.MaxMessageRunes < 100 || p.MaxMessageRunes > maxMessageRunes {
		return fmt.Errorf("单条消息长度应在 100-%d 字", maxMessageRunes)
	}
	if p.UserCooldownSeconds < 0 || p.UserCooldownSeconds > 300 {
		return errors.New("单用户冷却时间应在 0-300 秒")
	}
	if p.UserDailyLimit < 0 || p.UserDailyLimit > 500 {
		return errors.New("单用户每日上限应在 0-500 次")
	}
	if len(p.AllowedGroups) > 200 {
		return errors.New("允许对话群组列表过长")
	}
	if p.MaxReplyRunes < 200 || p.MaxReplyRunes > maxMessageRunes {
		return fmt.Errorf("回复长度应在 200-%d 字", maxMessageRunes)
	}
	return nil
}

type diskService struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Provider       string  `json:"provider"`
	BaseURL        string  `json:"base_url"`
	Model          string  `json:"model"`
	APIKey         string  `json:"api_key,omitempty"`
	Enabled        bool    `json:"enabled"`
	Default        bool    `json:"default"`
	TimeoutSeconds int     `json:"timeout_seconds"`
	MaxTokens      int     `json:"max_tokens"`
	Temperature    float64 `json:"temperature"`
	SystemPrompt   string  `json:"system_prompt,omitempty"`
	UpdatedAt      string  `json:"updated_at,omitempty"`
}

type diskConfig struct {
	Version   int           `json:"version"`
	UpdatedAt string        `json:"updated_at,omitempty"`
	Policy    Policy        `json:"policy"`
	Services  []diskService `json:"services"`
}

type Config struct {
	Version   int64
	UpdatedAt string
	Policy    Policy
	Services  []Service
}

type Profile struct {
	Version   int64           `json:"version"`
	UpdatedAt string          `json:"updatedAt,omitempty"`
	Policy    Policy          `json:"policy"`
	Services  []PublicService `json:"services"`
}

var state = struct {
	sync.RWMutex
	path string
	cfg  Config
}{cfg: Config{Version: 1, Policy: DefaultPolicy()}}

func DefaultPath() string {
	if p := strings.TrimSpace(os.Getenv("AGENT_SERVICES_PATH")); p != "" {
		return p
	}
	if p := strings.TrimSpace(common.GetConfigPath()); p != "" {
		return filepath.Join(filepath.Dir(p), "agent-services.json")
	}
	return "/opt/tg-unban-bot/agent-services.json"
}

func Configure(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("Agent 配置路径为空")
	}
	state.Lock()
	state.path = path
	state.cfg = defaultConfig()
	state.Unlock()
	return nil
}

func defaultService() (Service, bool) {
	cfg := common.GetConfig()
	if cfg == nil || strings.TrimSpace(cfg.APIBase) == "" || strings.TrimSpace(cfg.AIModel) == "" {
		return Service{}, false
	}
	return Service{ID: "env-default", Name: "现有 AI 网关", Provider: "openai-compatible", BaseURL: strings.TrimSpace(cfg.APIBase), Model: strings.TrimSpace(cfg.AIModel), APIKey: cfg.APIKey, KeyFromEnv: true, Enabled: true, Default: true, TimeoutSeconds: 45, MaxTokens: 800, Temperature: .2}, true
}

func defaultConfig() Config {
	cfg := Config{Version: 1, Policy: DefaultPolicy()}
	if svc, ok := defaultService(); ok {
		cfg.Services = []Service{svc}
	}
	return cfg
}

func Load() error {
	state.RLock()
	path := state.path
	state.RUnlock()
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取 Agent 配置失败: %w", err)
	}
	var disk diskConfig
	if err := json.Unmarshal(raw, &disk); err != nil {
		return fmt.Errorf("解析 Agent 配置失败: %w", err)
	}
	next := Config{Version: int64(disk.Version), UpdatedAt: disk.UpdatedAt, Policy: disk.Policy, Services: make([]Service, 0, len(disk.Services))}
	if next.Version < 1 {
		next.Version = 1
	}
	if next.Policy.MaxTurns == 0 {
		next.Policy = DefaultPolicy()
	}
	for _, item := range disk.Services {
		next.Services = append(next.Services, normalizeService(Service{ID: item.ID, Name: item.Name, Provider: item.Provider, BaseURL: item.BaseURL, Model: item.Model, APIKey: item.APIKey, Enabled: item.Enabled, Default: item.Default, TimeoutSeconds: item.TimeoutSeconds, MaxTokens: item.MaxTokens, Temperature: item.Temperature, SystemPrompt: item.SystemPrompt, UpdatedAt: item.UpdatedAt}))
	}
	if err := validateConfig(next); err != nil {
		return err
	}
	normalizeDefaults(&next)
	state.Lock()
	state.cfg = next
	state.Unlock()
	return nil
}

func Path() string { state.RLock(); defer state.RUnlock(); return state.path }

func Snapshot() Config {
	state.RLock()
	defer state.RUnlock()
	return cloneConfig(state.cfg)
}

func PublicProfile() Profile {
	if model.Ready() {
		return publicModelProfile()
	}
	cfg := Snapshot()
	services := make([]PublicService, 0, len(cfg.Services))
	for _, svc := range cfg.Services {
		services = append(services, publicService(svc))
	}
	sort.Slice(services, func(i, j int) bool { return services[i].ID < services[j].ID })
	return Profile{Version: cfg.Version, UpdatedAt: cfg.UpdatedAt, Policy: cfg.Policy, Services: services}
}

// publicModelProfile is the compatibility projection for old system/profile
// consumers. Once the model center is loaded, the Agent package does not
// expose or select its own service registry anymore.
func publicModelProfile() Profile {
	central := model.PublicProfile()
	local := Snapshot()
	services := make([]PublicService, 0, len(central.Channels))
	for _, channel := range central.Channels {
		services = append(services, PublicService{ID: channel.ID, Name: channel.Name, Provider: channel.Provider, BaseURL: channel.BaseURL, Model: channel.DefaultModel, APIKeyConfigured: channel.APIKeyConfigured, Enabled: channel.Enabled, Default: channel.Default, TimeoutSeconds: channel.TimeoutSeconds, MaxTokens: channel.MaxTokens, Temperature: channel.Temperature, UpdatedAt: channel.UpdatedAt})
	}
	sort.Slice(services, func(i, j int) bool { return services[i].ID < services[j].ID })
	// The compatibility Agent profile still carries the Agent policy resource
	// version. Model channel edits have their own model-center version and must
	// not invalidate an unrelated policy update through a shared counter.
	return Profile{Version: local.Version, UpdatedAt: local.UpdatedAt, Policy: local.Policy, Services: services}
}

func publicService(svc Service) PublicService {
	return PublicService{ID: svc.ID, Name: svc.Name, Provider: svc.Provider, BaseURL: svc.BaseURL, Model: svc.Model, APIKeyConfigured: strings.TrimSpace(svc.APIKey) != "", Enabled: svc.Enabled, Default: svc.Default, TimeoutSeconds: svc.TimeoutSeconds, MaxTokens: svc.MaxTokens, Temperature: svc.Temperature, SystemPrompt: svc.SystemPrompt, UpdatedAt: svc.UpdatedAt}
}

func serviceFromInput(in ServiceInput, old *Service) Service {
	key := strings.TrimSpace(in.APIKey)
	fromEnv := false
	if key == "" && old != nil {
		key, fromEnv = old.APIKey, old.KeyFromEnv
	}
	return Service{ID: strings.TrimSpace(in.ID), Name: strings.TrimSpace(in.Name), Provider: strings.TrimSpace(in.Provider), BaseURL: strings.TrimSpace(in.BaseURL), Model: strings.TrimSpace(in.Model), APIKey: key, KeyFromEnv: fromEnv, Enabled: in.Enabled, Default: in.Default, TimeoutSeconds: in.TimeoutSeconds, MaxTokens: in.MaxTokens, Temperature: in.Temperature, SystemPrompt: strings.TrimSpace(in.SystemPrompt)}
}

func UpsertService(expectedVersion int64, in ServiceInput) (Profile, error) {
	state.Lock()
	defer state.Unlock()
	if state.cfg.Version != expectedVersion {
		return publicProfileLocked(state.cfg), fmt.Errorf("resource version conflict: current=%d expected=%d", state.cfg.Version, expectedVersion)
	}
	var old *Service
	for i := range state.cfg.Services {
		if state.cfg.Services[i].ID == strings.TrimSpace(in.ID) {
			copy := state.cfg.Services[i]
			old = &copy
			break
		}
	}
	service := normalizeService(serviceFromInput(in, old))
	if old == nil && service.APIKey == "" {
		// A service can be saved without a key when the upstream gateway does
		// not require one; this is also useful for local OpenAI-compatible hosts.
	}
	if err := validateService(service); err != nil {
		return publicProfileLocked(state.cfg), err
	}
	found := false
	for i := range state.cfg.Services {
		if state.cfg.Services[i].ID == service.ID {
			state.cfg.Services[i] = service
			found = true
			break
		}
	}
	if !found {
		if len(state.cfg.Services) >= maxServices {
			return publicProfileLocked(state.cfg), fmt.Errorf("Agent 服务最多 %d 个", maxServices)
		}
		state.cfg.Services = append(state.cfg.Services, service)
	}
	normalizeDefaults(&state.cfg)
	return publishLocked("service_upsert", "更新 Agent 服务")
}

func UpdatePolicy(expectedVersion int64, policy Policy) (Profile, error) {
	state.Lock()
	if state.cfg.Version != expectedVersion {
		p := publicProfileLocked(state.cfg)
		state.Unlock()
		return p, fmt.Errorf("resource version conflict: current=%d expected=%d", state.cfg.Version, expectedVersion)
	}
	if err := validatePolicy(policy); err != nil {
		p := publicProfileLocked(state.cfg)
		state.Unlock()
		return p, err
	}
	state.cfg.Policy = policy
	p, err := publishLocked("policy_update", "更新 Agent 对话策略")
	state.Unlock()
	if err == nil {
		syncScenariosFromPolicy(policy)
	}
	return p, err
}

func GetService(id string) (Service, bool) {
	if model.Ready() {
		channel, ok := model.GetChannel(id)
		if !ok {
			return Service{}, false
		}
		return Service{ID: channel.ID, Name: channel.Name, Provider: channel.Provider, BaseURL: channel.BaseURL, Model: channel.DefaultModel, Enabled: channel.Enabled, Default: channel.Default, TimeoutSeconds: channel.TimeoutSeconds, MaxTokens: channel.MaxTokens, Temperature: channel.Temperature}, true
	}
	cfg := Snapshot()
	for _, svc := range cfg.Services {
		if svc.ID == id {
			return svc, true
		}
	}
	return Service{}, false
}

// TestService performs a bounded, non-persistent connectivity check. A
// supplied key is used only for this request and is never written to disk.
func TestService(id, apiKey string) (string, error) {
	svc, ok := GetService(id)
	if !ok {
		return "", fmt.Errorf("Agent 服务不存在: %s", id)
	}
	if strings.TrimSpace(apiKey) != "" {
		svc.APIKey = strings.TrimSpace(apiKey)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return testService(ctx, svc)
}

func SelectService() (Service, bool) {
	if model.Ready() {
		profile := model.PublicProfile()
		for _, channel := range profile.Channels {
			if channel.Enabled && channel.Default && strings.TrimSpace(channel.DefaultModel) != "" {
				return Service{ID: channel.ID, Name: channel.Name, Provider: channel.Provider, BaseURL: channel.BaseURL, Model: channel.DefaultModel, Enabled: true, Default: true, TimeoutSeconds: channel.TimeoutSeconds, MaxTokens: channel.MaxTokens, Temperature: channel.Temperature}, true
			}
		}
		for _, channel := range profile.Channels {
			if channel.Enabled && strings.TrimSpace(channel.DefaultModel) != "" {
				return Service{ID: channel.ID, Name: channel.Name, Provider: channel.Provider, BaseURL: channel.BaseURL, Model: channel.DefaultModel, Enabled: true, TimeoutSeconds: channel.TimeoutSeconds, MaxTokens: channel.MaxTokens, Temperature: channel.Temperature}, true
			}
		}
		return Service{}, false
	}
	cfg := Snapshot()
	for _, svc := range cfg.Services {
		if svc.Enabled && svc.Default && strings.TrimSpace(svc.Model) != "" {
			return svc, true
		}
	}
	for _, svc := range cfg.Services {
		if svc.Enabled && strings.TrimSpace(svc.Model) != "" {
			return svc, true
		}
	}
	return Service{}, false
}

func validateConfig(cfg Config) error {
	if err := validatePolicy(cfg.Policy); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, svc := range cfg.Services {
		if seen[svc.ID] {
			return fmt.Errorf("Agent 服务 ID 重复: %s", svc.ID)
		}
		seen[svc.ID] = true
		if err := validateService(svc); err != nil {
			return err
		}
	}
	return nil
}

func validateService(svc Service) error {
	if svc.ID == "" || utf8.RuneCountInString(svc.ID) > maxIDRunes {
		return errors.New("Agent 服务 ID 无效")
	}
	if utf8.RuneCountInString(svc.Name) == 0 || utf8.RuneCountInString(svc.Name) > maxNameRunes {
		return errors.New("Agent 服务名称无效")
	}
	if svc.Provider == "" {
		svc.Provider = "openai-compatible"
	}
	if svc.Provider != "openai-compatible" {
		return fmt.Errorf("暂不支持 Agent 服务协议: %s", svc.Provider)
	}
	u, err := url.Parse(strings.TrimSpace(svc.BaseURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return errors.New("Base URL 必须是 http/https 地址，且不能包含用户凭据")
	}
	if strings.TrimSpace(svc.Model) == "" || utf8.RuneCountInString(svc.Model) > maxNameRunes {
		return errors.New("模型名称无效")
	}
	if utf8.RuneCountInString(svc.APIKey) > maxServiceKeyRunes {
		return errors.New("API Key 过长")
	}
	if svc.TimeoutSeconds == 0 {
		svc.TimeoutSeconds = 45
	}
	if svc.TimeoutSeconds < minTimeoutSeconds || svc.TimeoutSeconds > maxTimeoutSeconds {
		return fmt.Errorf("超时时间应在 %d-%d 秒", minTimeoutSeconds, maxTimeoutSeconds)
	}
	if svc.MaxTokens == 0 {
		svc.MaxTokens = 800
	}
	if svc.MaxTokens < minTokensLimit || svc.MaxTokens > maxTokensLimit {
		return fmt.Errorf("最大输出应在 %d-%d token", minTokensLimit, maxTokensLimit)
	}
	if svc.Temperature < 0 || svc.Temperature > maxTemperature {
		return fmt.Errorf("温度应在 0-%d", maxTemperature)
	}
	if utf8.RuneCountInString(svc.SystemPrompt) > maxPromptRunes {
		return errors.New("系统提示词过长")
	}
	return nil
}

func normalizeService(svc Service) Service {
	if svc.Provider == "" {
		svc.Provider = "openai-compatible"
	}
	if svc.TimeoutSeconds == 0 {
		svc.TimeoutSeconds = 45
	}
	if svc.MaxTokens == 0 {
		svc.MaxTokens = 800
	}
	return svc
}

func normalizeDefaults(cfg *Config) {
	firstEnabled := -1
	defaultIndex := -1
	for i := range cfg.Services {
		if cfg.Services[i].Enabled && firstEnabled < 0 {
			firstEnabled = i
		}
		if cfg.Services[i].Default && cfg.Services[i].Enabled {
			defaultIndex = i
		}
	}
	if defaultIndex < 0 && firstEnabled >= 0 {
		defaultIndex = firstEnabled
	}
	for i := range cfg.Services {
		cfg.Services[i].Default = i == defaultIndex
	}
}

func cloneConfig(in Config) Config {
	out := in
	out.Policy.AllowedGroups = append([]int64(nil), in.Policy.AllowedGroups...)
	out.Services = append([]Service(nil), in.Services...)
	return out
}

func publicProfileLocked(cfg Config) Profile {
	services := make([]PublicService, 0, len(cfg.Services))
	for _, svc := range cfg.Services {
		services = append(services, publicService(svc))
	}
	sort.Slice(services, func(i, j int) bool { return services[i].ID < services[j].ID })
	return Profile{Version: cfg.Version, UpdatedAt: cfg.UpdatedAt, Policy: cfg.Policy, Services: services}
}

func publishLocked(action, note string) (Profile, error) {
	next := cloneConfig(state.cfg)
	next.Version++
	next.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	next.Policy = state.cfg.Policy
	if err := validateConfig(next); err != nil {
		return publicProfileLocked(state.cfg), err
	}
	if err := persistLocked(next, action, note); err != nil {
		return publicProfileLocked(state.cfg), err
	}
	state.cfg = next
	return publicProfileLocked(next), nil
}

func persistLocked(cfg Config, action, note string) error {
	path := state.path
	if path == "" {
		return errors.New("Agent 配置尚未初始化")
	}
	disk := diskConfig{Version: int(cfg.Version), UpdatedAt: cfg.UpdatedAt, Policy: cfg.Policy, Services: make([]diskService, 0, len(cfg.Services))}
	for _, svc := range cfg.Services {
		disk.Services = append(disk.Services, diskService{ID: svc.ID, Name: svc.Name, Provider: svc.Provider, BaseURL: svc.BaseURL, Model: svc.Model, APIKey: svc.APIKey, Enabled: svc.Enabled, Default: svc.Default, TimeoutSeconds: svc.TimeoutSeconds, MaxTokens: svc.MaxTokens, Temperature: svc.Temperature, SystemPrompt: svc.SystemPrompt, UpdatedAt: cfg.UpdatedAt})
	}
	raw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), configDirectoryMode); err != nil {
		return err
	}
	if previous, err := os.ReadFile(path); err == nil {
		versions := filepath.Join(filepath.Dir(path), "agent-services-versions")
		if err := os.MkdirAll(versions, configDirectoryMode); err != nil {
			return err
		}
		if err := common.GuardedWriteFile(filepath.Join(versions, fmt.Sprintf("v%d.json", cfg.Version-1)), previous, configFileMode); err != nil {
			return err
		}
	}
	if err := common.GuardTestWrite(path); err != nil { // R125
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".agent-services-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(configFileMode); err != nil {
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
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	auditPath := filepath.Join(filepath.Dir(path), "agent-audit.jsonl")
	if row, err := json.Marshal(map[string]any{"at": cfg.UpdatedAt, "action": action, "version": cfg.Version, "note": note}); err == nil {
		if f, openErr := common.GuardedOpenFile(auditPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, configFileMode); openErr == nil {
			// 既有文件不会被 O_CREATE 的权限位改写，显式收紧
			_ = f.Chmod(configFileMode)
			_, _ = f.Write(append(row, '\n'))
			_ = f.Close()
		}
	}
	return nil
}

// ResetForTest resets only in-memory state. Tests should configure a temp
// path before loading or publishing.
func ResetForTest() {
	state.Lock()
	state.path = ""
	state.cfg = Config{Version: 1, Policy: DefaultPolicy()}
	state.Unlock()
}
