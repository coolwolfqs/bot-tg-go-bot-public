package model

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
)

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

// UpsertRoute updates one existing built-in route using an optimistic version
// check. Moderation is primary-only; observer must exactly match its primary
// and cannot configure fallback models.
func UpsertRoute(expectedVersion int64, input RouteInput) (Profile, error) {
	state.Lock()
	defer state.Unlock()
	if err := ensureReadyLocked(); err != nil {
		return publicProfileLocked(state.cfg), err
	}
	if state.cfg.Version != expectedVersion {
		return publicProfileLocked(state.cfg), fmt.Errorf("resource version conflict: current=%d expected=%d", state.cfg.Version, expectedVersion)
	}
	id := strings.TrimSpace(input.ID)
	if id == "" || id != "moderation" && id != "moderation-observer" {
		return publicProfileLocked(state.cfg), errors.New("only built-in moderation routes can be updated")
	}
	index := -1
	for i := range state.cfg.Routes {
		if state.cfg.Routes[i].ID == id {
			index = i
			break
		}
	}
	if index < 0 {
		return publicProfileLocked(state.cfg), fmt.Errorf("model route does not exist: %s", id)
	}
	route := Route{ID: id, Name: state.cfg.Routes[index].Name, Enabled: input.Enabled,
		Primary: input.Primary, Fallback: append([]ModelRef(nil), input.Fallback...)}
	if name := strings.TrimSpace(input.Name); name != "" {
		route.Name = name
	}
	if id == "moderation" {
		if len(route.Fallback) != 0 {
			return publicProfileLocked(state.cfg), errors.New("moderation route cannot configure semantic fallback")
		}
		for i := range state.cfg.Routes {
			if state.cfg.Routes[i].ID == "moderation-observer" && state.cfg.Routes[i].Enabled &&
				(route.Primary != state.cfg.Routes[i].Primary || len(state.cfg.Routes[i].Fallback) != 0) {
				return publicProfileLocked(state.cfg), errors.New("disable or align observer route before changing moderation primary")
			}
		}
	}
	if id == "moderation-observer" {
		for i := range state.cfg.Routes {
			if state.cfg.Routes[i].ID == "moderation" && (route.Primary != state.cfg.Routes[i].Primary || len(route.Fallback) != 0) {
				return publicProfileLocked(state.cfg), errors.New("observer route must use the moderation primary with no fallback")
			}
		}
	}
	channel, ok := findChannelLocked(route.Primary.ChannelID)
	if !ok || !channel.Enabled || channel.APIKey == "" || route.Primary.ModelID == "" ||
		channel.DefaultModel != route.Primary.ModelID && !catalogHas(state.cfg.Catalog, route.Primary.ChannelID, route.Primary.ModelID) {
		return publicProfileLocked(state.cfg), errors.New("route primary must reference an enabled channel and configured model")
	}
	state.cfg.Routes[index] = route
	return publishLocked("route_upsert")
}

func ensureObserverRoute(cfg *Config) bool {
	if cfg == nil {
		return false
	}
	var moderation Route
	moderationIndex := -1
	observerIndex := -1
	for i := range cfg.Routes {
		switch cfg.Routes[i].ID {
		case "moderation":
			moderation, moderationIndex = cfg.Routes[i], i
		case "moderation-observer":
			observerIndex = i
		}
	}
	if moderationIndex < 0 || moderation.Primary.ModelID == "" {
		return false
	}
	if observerIndex < 0 {
		cfg.Routes = append(cfg.Routes, Route{ID: "moderation-observer", Name: "内容审核观察", Enabled: false, Primary: moderation.Primary})
		return true
	}
	observer := &cfg.Routes[observerIndex]
	changed := false
	if observer.Name == "" {
		observer.Name = "内容审核观察"
		changed = true
	}
	if observer.Enabled && (observer.Primary != moderation.Primary || len(observer.Fallback) != 0) {
		observer.Enabled = false
		changed = true
	}
	return changed
}

// SelectHarnessModel lets the Agent service choose a model from the model
// center without accepting a second endpoint, credential or failover chain.
// Custom selections use one stable, Harness-owned route so changing the
// global default only affects Harnesses that explicitly follow that default.
func SelectHarnessModel(expectedVersion int64, harnessID string, selection HarnessModelSelection) (Profile, error) {
	state.Lock()
	defer state.Unlock()
	if err := ensureReadyLocked(); err != nil {
		return publicProfileLocked(state.cfg), err
	}
	if state.cfg.Version != expectedVersion {
		return publicProfileLocked(state.cfg), fmt.Errorf("resource version conflict: current=%d expected=%d", state.cfg.Version, expectedVersion)
	}
	harnessID = strings.TrimSpace(harnessID)
	harnessIndex := harnessIndex(state.cfg.Harnesses, harnessID)
	if harnessIndex < 0 {
		return publicProfileLocked(state.cfg), fmt.Errorf("Harness 不存在: %s", harnessID)
	}
	harness := state.cfg.Harnesses[harnessIndex]
	oldRouteID := harness.RouteID
	targetRouteID := ""
	var desiredRoute Route
	if selection.FollowDefault {
		targetRouteID = defaultRouteIDForHarness(harnessID)
		route, ok := routesToMap(state.cfg.Routes)[targetRouteID]
		if !ok || !route.Enabled || route.Primary.ChannelID == "" || route.Primary.ModelID == "" {
			return publicProfileLocked(state.cfg), errors.New("默认 Agent 模型路由不可用，请先在模型配置中启用渠道并设置默认模型")
		}
	} else {
		channelID := strings.TrimSpace(selection.ChannelID)
		modelID := strings.TrimSpace(selection.ModelID)
		if channelID == "" || modelID == "" {
			return publicProfileLocked(state.cfg), errors.New("请选择模型中心中的渠道和模型")
		}
		channel, ok := findChannelLocked(channelID)
		if !ok {
			return publicProfileLocked(state.cfg), fmt.Errorf("模型渠道不存在: %s", channelID)
		}
		if !channel.Enabled {
			return publicProfileLocked(state.cfg), fmt.Errorf("模型渠道未启用: %s", channelID)
		}
		if canonical, found := canonicalCatalogModelID(channel.Models, modelID); found {
			modelID = canonical
		} else if channel.DefaultModel != modelID && !catalogHas(state.cfg.Catalog, channelID, modelID) {
			return publicProfileLocked(state.cfg), fmt.Errorf("模型未在渠道 %s 中配置，请先在模型配置中获取模型", channelID)
		}
		targetRouteID = customHarnessRouteID(harnessID)
		fallbacks := sameChannelFallbacks(state.cfg, ModelRef{ChannelID: channelID, ModelID: modelID})
		if selection.HasFallback {
			fallbacks = make([]ModelRef, 0, len(selection.Fallback))
			seen := map[string]bool{channelID + "\x00" + modelID: true}
			for _, fb := range selection.Fallback {
				fbChID := strings.TrimSpace(fb.ChannelID)
				fbModID := strings.TrimSpace(fb.ModelID)
				if fbChID == "" || fbModID == "" {
					continue
				}
				fbCh, ok := findChannelLocked(fbChID)
				if !ok || !fbCh.Enabled {
					return publicProfileLocked(state.cfg), fmt.Errorf("备选模型渠道不可用: %s", fbChID)
				}
				if canonical, found := canonicalCatalogModelID(fbCh.Models, fbModID); found {
					fbModID = canonical
				} else if fbCh.DefaultModel != fbModID && !catalogHas(state.cfg.Catalog, fbChID, fbModID) {
					return publicProfileLocked(state.cfg), fmt.Errorf("备选模型未在渠道 %s 中配置: %s", fbChID, fbModID)
				}
				key := fbChID + "\x00" + fbModID
				if seen[key] {
					continue
				}
				seen[key] = true
				fallbacks = append(fallbacks, ModelRef{ChannelID: fbChID, ModelID: fbModID})
				if len(fallbacks) >= 5 {
					break
				}
			}
		}
		desiredRoute = Route{
			ID:       targetRouteID,
			Name:     fmt.Sprintf("Agent 服务 · %s", harness.Name),
			Enabled:  true,
			Primary:  ModelRef{ChannelID: channelID, ModelID: modelID},
			Fallback: fallbacks,
		}
	}
	if oldRouteID == targetRouteID {
		if selection.FollowDefault {
			return publicProfileLocked(state.cfg), nil
		}
		for _, route := range state.cfg.Routes {
			if route.ID == targetRouteID && reflect.DeepEqual(route, desiredRoute) {
				return publicProfileLocked(state.cfg), nil
			}
		}
	}
	if !selection.FollowDefault {
		found := false
		for i := range state.cfg.Routes {
			if state.cfg.Routes[i].ID == targetRouteID {
				state.cfg.Routes[i] = desiredRoute
				found = true
				break
			}
		}
		if !found {
			state.cfg.Routes = append(state.cfg.Routes, desiredRoute)
		}
	}
	state.cfg.Harnesses[harnessIndex].RouteID = targetRouteID
	removeUnusedHarnessRouteLocked(oldRouteID)
	return publishLocked("harness_model_select")
}

func removeUnusedHarnessRouteLocked(routeID string) {
	if !strings.HasPrefix(routeID, customHarnessPrefix) {
		return
	}
	for _, harness := range state.cfg.Harnesses {
		if harness.RouteID == routeID {
			return
		}
	}
	for index, route := range state.cfg.Routes {
		if route.ID == routeID {
			state.cfg.Routes = append(state.cfg.Routes[:index], state.cfg.Routes[index+1:]...)
			return
		}
	}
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
