package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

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
	enforceModerationRouteBoundaries(&state.cfg)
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
	enforceModerationRouteBoundaries(&state.cfg)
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
	normalizeModelReferences(&state.cfg)
	ensureConfiguredCatalogEntriesForChannel(&state.cfg, strings.TrimSpace(id))
	for i := range state.cfg.Channels {
		if state.cfg.Channels[i].ID == strings.TrimSpace(id) {
			state.cfg.Channels[i].Models = catalogForChannel(state.cfg.Catalog, strings.TrimSpace(id))
			state.cfg.Channels[i].UpdatedAt = now
			if state.cfg.Channels[i].DefaultModel == "" && len(items) > 0 {
				state.cfg.Channels[i].DefaultModel = items[0].ID
			}
		}
	}
	syncDefaultRoutes(&state.cfg)
	enforceModerationRouteBoundaries(&state.cfg)
	ensureConfiguredCatalogEntriesForChannel(&state.cfg, strings.TrimSpace(id))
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
	result := TestResult{DiscoveryOK: true, ModelCount: len(items)}
	// The provider's catalog order is not a health or preference signal. Some
	// gateways return a reasoning-only/experimental model first, while the
	// channel's configured default is the model actually used by the primary
	// route. Test that default first, then try the remaining discovered models
	// as bounded fallbacks so the UI does not report a healthy channel as broken
	// merely because /models happened to sort an unusable entry first.
	testModels := make([]string, 0, len(items))
	seenModels := make(map[string]bool, len(items))
	addTestModel := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seenModels[id] {
			return
		}
		seenModels[id] = true
		testModels = append(testModels, id)
	}
	primaryModel := channel.DefaultModel
	if canonical, ok := canonicalCatalogModelID(items, primaryModel); ok {
		primaryModel = canonical
	}
	result.PrimaryModel = primaryModel
	addTestModel(primaryModel)
	for _, item := range items {
		addTestModel(item.ID)
	}
	if len(testModels) == 0 {
		return result, errors.New("模型目录为空")
	}
	// A successful /models response only proves that the gateway can serve its
	// catalog. It does not prove that the selected model accepts chat requests
	// or that the response can be normalized by our runtime. Run one bounded,
	// non-streaming completion against the discovered sample so the UI's
	// “测试” action represents the actual operation used by Agent and review.
	testMaxTokens := channel.MaxTokens
	if testMaxTokens < minimumHealthTestTokens {
		testMaxTokens = minimumHealthTestTokens
	}
	var completionErr error
	for _, sampleModel := range testModels {
		result.SampleModel = sampleModel
		completionStarted := time.Now()
		_, completionErr = completeOnce(ctx, channel, sampleModel, CompletionRequest{
			Messages:  []Message{{Role: "user", Content: "连接测试，请只回复 OK"}},
			MaxTokens: testMaxTokens,
		})
		result.CompletionLatencyMs = time.Since(completionStarted).Milliseconds()
		if sampleModel == channel.DefaultModel && channel.Default {
			ref := ModelRef{ChannelID: channel.ID, ModelID: sampleModel}
			if completionErr != nil {
				recordHealthFailure(ref, completionErr)
			} else {
				recordHealthSuccess(ref)
			}
		}
		if completionErr == nil {
			result.CompletionOK = true
			result.OK = true
			result.PrimaryOK = len(testModels) > 0 && sampleModel == testModels[0]
			result.FallbackUsed = !result.PrimaryOK
			result.FallbackOnly = !result.PrimaryOK
			result.LatencyMs = time.Since(start).Milliseconds()
			return result, nil
		}
	}
	result.LatencyMs = time.Since(start).Milliseconds()
	if completionErr != nil {
		return result, fmt.Errorf("模型对话测试失败: %w", completionErr)
	}
	return result, nil
}

type TestResult struct {
	OK                  bool   `json:"ok"`
	DiscoveryOK         bool   `json:"discoveryOk"`
	CompletionOK        bool   `json:"completionOk"`
	PrimaryOK           bool   `json:"primaryOk"`
	FallbackUsed        bool   `json:"fallbackUsed"`
	FallbackOnly        bool   `json:"fallbackOnly"`
	LatencyMs           int64  `json:"latencyMs"`
	CompletionLatencyMs int64  `json:"completionLatencyMs,omitempty"`
	ModelCount          int    `json:"modelCount"`
	PrimaryModel        string `json:"primaryModel,omitempty"`
	SampleModel         string `json:"sampleModel,omitempty"`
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
