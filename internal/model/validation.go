package model

import (
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"
)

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
		channel.Models = catalogForChannel(cfg.Catalog, channel.ID)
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
	if len(channel.Models) > 0 {
		if _, ok := canonicalCatalogModelID(channel.Models, ref.ModelID); !ok {
			return fmt.Errorf("%s模型未在渠道 %s 的已发现目录中配置，模型 ID 区分大小写: %s", label, ref.ChannelID, ref.ModelID)
		}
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

// canonicalCatalogModelID returns the exact provider spelling for a model
// reference when the channel catalog contains one unambiguous case-insensitive
// match. Provider model IDs are otherwise opaque/case-sensitive, so callers
// must not lowercase or otherwise rewrite an ID without catalog evidence.
func canonicalCatalogModelID(items []Catalog, modelID string) (string, bool) {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return "", false
	}
	for _, item := range items {
		if item.ID == modelID {
			return item.ID, true
		}
	}
	var match string
	for _, item := range items {
		if strings.EqualFold(item.ID, modelID) {
			if match != "" && match != item.ID {
				// Two provider IDs that differ only by case are ambiguous. Do not
				// choose one silently; validation will ask the operator to select
				// the exact catalog entry.
				return "", false
			}
			match = item.ID
		}
	}
	return match, match != ""
}

func normalizeModelReferences(cfg *Config) bool {
	changed := false
	for index := range cfg.Channels {
		items := catalogForChannel(cfg.Catalog, cfg.Channels[index].ID)
		if modelID, ok := canonicalCatalogModelID(items, cfg.Channels[index].DefaultModel); ok && modelID != cfg.Channels[index].DefaultModel {
			cfg.Channels[index].DefaultModel = modelID
			changed = true
		}
	}
	for index := range cfg.Routes {
		if modelID, ok := canonicalCatalogModelID(catalogForChannel(cfg.Catalog, cfg.Routes[index].Primary.ChannelID), cfg.Routes[index].Primary.ModelID); ok && modelID != cfg.Routes[index].Primary.ModelID {
			cfg.Routes[index].Primary.ModelID = modelID
			changed = true
		}
		for fallbackIndex := range cfg.Routes[index].Fallback {
			ref := &cfg.Routes[index].Fallback[fallbackIndex]
			if modelID, ok := canonicalCatalogModelID(catalogForChannel(cfg.Catalog, ref.ChannelID), ref.ModelID); ok && modelID != ref.ModelID {
				ref.ModelID = modelID
				changed = true
			}
		}
	}
	return changed
}

// syncDefaultRoutes keeps the built-in moderation and Agent routes aligned
// with the global default channel. Harnesses that have been explicitly
// assigned a model use their own model-center route and are not rewritten.
// The old agent-console route is also kept as a projection for compatibility.
func syncDefaultRoutes(cfg *Config) bool {
	before := append([]Route(nil), cfg.Routes...)
	primary := firstDefaultRef(cfg.Channels)
	if primary.ModelID == "" {
		for _, builtIn := range []struct{ id, name string }{{id: "moderation", name: "内容审核"}, {id: defaultAgentRouteID, name: "Agent 默认"}} {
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
		for i := range cfg.Routes {
			if cfg.Routes[i].ID == legacyConsoleRouteID || cfg.Routes[i].ID == "moderation-observer" {
				cfg.Routes[i].Enabled = false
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
			if len(cfg.Routes[i].Fallback) == 0 {
				cfg.Routes[i].Fallback = fallback
			}
			moderationRoute = true
			break
		}
	}
	if !moderationRoute {
		cfg.Routes = append(cfg.Routes, Route{ID: "moderation", Name: "内容审核", Enabled: true, Primary: primary, Fallback: fallback})
	}
	observerRoute := false
	for i := range cfg.Routes {
		if cfg.Routes[i].ID != "moderation-observer" {
			continue
		}
		if cfg.Routes[i].Enabled && (cfg.Routes[i].Primary != primary || len(cfg.Routes[i].Fallback) != 0) {
			cfg.Routes[i].Enabled = false
		}
		if cfg.Routes[i].Name == "" {
			cfg.Routes[i].Name = "内容审核观察"
		}
		observerRoute = true
		break
	}
	if !observerRoute {
		cfg.Routes = append(cfg.Routes, Route{ID: "moderation-observer", Name: "内容审核观察", Enabled: false, Primary: primary})
	}
	agentRoute := false
	for i := range cfg.Routes {
		switch cfg.Routes[i].ID {
		case defaultAgentRouteID, legacyConsoleRouteID:
			cfg.Routes[i].Enabled = true
			cfg.Routes[i].Primary = primary
			if len(cfg.Routes[i].Fallback) == 0 {
				cfg.Routes[i].Fallback = append([]ModelRef(nil), fallback...)
			}
			if cfg.Routes[i].ID == defaultAgentRouteID {
				agentRoute = true
			}
		}
	}
	if !agentRoute {
		cfg.Routes = append(cfg.Routes, Route{ID: defaultAgentRouteID, Name: "Agent 默认", Enabled: true, Primary: primary, Fallback: fallback})
	}
	return !reflect.DeepEqual(before, cfg.Routes)
}

// ensureConfiguredCatalogEntries keeps configuration references visible after
// a provider refresh replaces the discovered catalog. Gateways commonly hide
// models based on token permissions or expose aliases inconsistently; dropping
// a referenced model from the public profile would make the UI look as if the
// route changed silently. These entries are explicitly unavailable and carry a
// reason so callers can distinguish them from provider-discovered models.
func ensureConfiguredCatalogEntries(cfg *Config) bool {
	changed := false
	for _, channel := range cfg.Channels {
		if ensureConfiguredCatalogEntriesForChannel(cfg, channel.ID) {
			changed = true
		}
	}
	return changed
}

func ensureConfiguredCatalogEntriesForChannel(cfg *Config, channelID string) bool {
	channelID = strings.TrimSpace(channelID)
	if channelID == "" {
		return false
	}
	channelExists := false
	for _, channel := range cfg.Channels {
		if channel.ID == channelID {
			channelExists = true
			break
		}
	}
	if !channelExists {
		return false
	}
	references := map[string]bool{}
	for _, channel := range cfg.Channels {
		if channel.ID == channelID && strings.TrimSpace(channel.DefaultModel) != "" {
			references[channel.DefaultModel] = true
		}
	}
	for _, route := range cfg.Routes {
		if route.Primary.ChannelID == channelID && strings.TrimSpace(route.Primary.ModelID) != "" {
			references[route.Primary.ModelID] = true
		}
		for _, ref := range route.Fallback {
			if ref.ChannelID == channelID && strings.TrimSpace(ref.ModelID) != "" {
				references[ref.ModelID] = true
			}
		}
	}
	if len(references) == 0 {
		return false
	}
	existing := map[string]bool{}
	for _, item := range cfg.Catalog {
		if item.ChannelID == channelID {
			existing[item.ID] = true
		}
	}
	changed := false
	for modelID := range references {
		if existing[modelID] {
			continue
		}
		cfg.Catalog = append(cfg.Catalog, Catalog{
			ChannelID:          channelID,
			ID:                 modelID,
			Name:               modelID,
			Available:          false,
			Source:             "configured",
			AvailabilityReason: "provider_did_not_return_model",
		})
		existing[modelID] = true
		changed = true
	}
	if changed {
		cfg.Catalog = dedupeCatalog(cfg.Catalog)
	}
	return changed
}

func sameChannelFallbacks(cfg Config, primary ModelRef) []ModelRef {
	if strings.TrimSpace(primary.ChannelID) == "" {
		return nil
	}
	available := map[string]bool{}
	for _, item := range catalogForChannel(cfg.Catalog, primary.ChannelID) {
		if item.Available && strings.TrimSpace(item.ID) != "" && item.ID != primary.ModelID {
			available[item.ID] = true
		}
	}
	for _, channel := range cfg.Channels {
		if channel.ID != primary.ChannelID {
			continue
		}
		for _, item := range channel.Models {
			if item.Available && strings.TrimSpace(item.ID) != "" && item.ID != primary.ModelID {
				available[item.ID] = true
			}
		}
	}
	if len(available) == 0 {
		return nil
	}
	preferred := []string{"deepseek-v4-flash", "hermes3.6-35b-a3b", "qwen3.6-35b-a3b"}
	result := make([]ModelRef, 0, 3)
	seen := map[string]bool{}
	add := func(modelID string) {
		if len(result) >= 3 {
			return
		}
		resolved := ""
		for availableID := range available {
			if strings.EqualFold(availableID, modelID) {
				if resolved != "" && resolved != availableID {
					return
				}
				resolved = availableID
			}
		}
		if resolved == "" || seen[resolved] {
			return
		}
		modelID = resolved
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
