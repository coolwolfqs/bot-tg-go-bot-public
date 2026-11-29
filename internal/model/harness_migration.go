package model

import (
	"encoding/json"
	"os"
	"strings"
)

// These shapes are intentionally local to the migration boundary. The model
// package must not import Agent just to understand a retired on-disk format.
type legacyHarnessProfile struct {
	ID       string             `json:"id"`
	Name     string             `json:"name"`
	Model    ModelRef           `json:"model"`
	Fallback []ModelRef         `json:"fallback"`
	Harness  legacyHarnessShape `json:"harness"`
}

type legacyHarnessShape struct {
	SystemPrompt        string   `json:"systemPrompt"`
	OutputSchema        string   `json:"outputSchema"`
	Tools               []string `json:"tools"`
	ContextScope        string   `json:"contextScope"`
	MaxTurns            int      `json:"maxTurns"`
	MaxTokens           int      `json:"maxTokens"`
	Temperature         float64  `json:"temperature"`
	RequireConfirmation bool     `json:"requireConfirmation"`
}

func importLegacyHarnesses(path string, channels []Channel, routes []Route) ([]Harness, []Route) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil
	}
	var disk struct {
		Profiles []legacyHarnessProfile `json:"profiles"`
	}
	if json.Unmarshal(raw, &disk) != nil {
		return nil, nil
	}
	knownChannels := map[string]bool{}
	for _, channel := range channels {
		knownChannels[channel.ID] = channel.Enabled
	}
	knownRoutes := map[string]bool{}
	for _, route := range routes {
		knownRoutes[route.ID] = true
	}
	result := make([]Harness, 0, len(disk.Profiles))
	newRoutes := make([]Route, 0, len(disk.Profiles))
	for _, profile := range disk.Profiles {
		harnessID, ok := legacyHarnessID(profile.ID)
		if !ok {
			continue
		}
		name := strings.TrimSpace(profile.Name)
		if name == "" {
			name = harnessID
		}
		h := Harness{ID: harnessID, Name: name, SystemPrompt: profile.Harness.SystemPrompt, OutputSchema: profile.Harness.OutputSchema, Tools: profile.Harness.Tools, ContextScope: profile.Harness.ContextScope, MaxTurns: profile.Harness.MaxTurns, MaxTokens: profile.Harness.MaxTokens, Temperature: profile.Harness.Temperature, RequireConfirmation: profile.Harness.RequireConfirmation}
		routeID := "agent-default"
		if profile.Model.ChannelID != "" && profile.Model.ModelID != "" && knownChannels[profile.Model.ChannelID] {
			routeID = "agent-" + strings.TrimPrefix(profile.ID, "telegram-")
			if !knownRoutes[routeID] {
				fallback := make([]ModelRef, 0, len(profile.Fallback))
				for _, ref := range profile.Fallback {
					if ref.ModelID != "" && knownChannels[ref.ChannelID] {
						fallback = append(fallback, ref)
					}
				}
				newRoutes = append(newRoutes, Route{ID: routeID, Name: name, Enabled: true, Primary: profile.Model, Fallback: fallback})
				knownRoutes[routeID] = true
			}
		}
		h.RouteID = routeID
		result = append(result, normalizeHarness(h))
	}
	return result, newRoutes
}

func legacyHarnessID(id string) (string, bool) {
	switch strings.TrimSpace(id) {
	case "console":
		return "console-config", true
	case "telegram-private":
		return "private-chat", true
	case "telegram-group":
		return "group-chat", true
	default:
		return "", false
	}
}

func appendUniqueRoutes(current, additions []Route) []Route {
	seen := make(map[string]bool, len(current)+len(additions))
	result := append([]Route(nil), current...)
	for _, route := range current {
		seen[route.ID] = true
	}
	for _, route := range additions {
		if route.ID == "" || seen[route.ID] {
			continue
		}
		seen[route.ID] = true
		result = append(result, route)
	}
	return result
}
