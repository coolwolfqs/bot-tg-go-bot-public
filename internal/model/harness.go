package model

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxHarnesses         = 32
	maxHarnessTools      = 64
	maxHarnessTextRunes  = 12000
	defaultAgentRouteID  = "agent-default"
	legacyConsoleRouteID = "agent-console"
	consoleHarnessID     = "console-config"
	customHarnessPrefix  = "agent-harness-"
)

// Harness is the provider-neutral execution contract for an Agent or another
// model caller. It deliberately lives in the model center: prompts, output
// constraints, runtime defaults and model route selection are shared data,
// not per-business-module configuration.
type Harness struct {
	ID                  string   `json:"id"`
	Name                string   `json:"name"`
	RouteID             string   `json:"routeId"`
	SystemPrompt        string   `json:"systemPrompt,omitempty"`
	OutputSchema        string   `json:"outputSchema,omitempty"`
	Tools               []string `json:"tools,omitempty"`
	ContextScope        string   `json:"contextScope,omitempty"`
	MaxTurns            int      `json:"maxTurns"`
	MaxTokens           int      `json:"maxTokens"`
	Temperature         float64  `json:"temperature"`
	RequireConfirmation bool     `json:"requireConfirmation"`
	UpdatedAt           string   `json:"updatedAt,omitempty"`
}

type HarnessInput struct {
	ID                  string   `json:"id"`
	Name                string   `json:"name"`
	RouteID             string   `json:"routeId"`
	SystemPrompt        string   `json:"systemPrompt"`
	OutputSchema        string   `json:"outputSchema"`
	Tools               []string `json:"tools"`
	ContextScope        string   `json:"contextScope"`
	MaxTurns            int      `json:"maxTurns"`
	MaxTokens           int      `json:"maxTokens"`
	Temperature         float64  `json:"temperature"`
	RequireConfirmation bool     `json:"requireConfirmation"`
}

// HarnessModelSelection is the narrow Agent-facing model switch. The model
// center still owns channels, catalogs, credentials and runtime routes; an
// Agent can only choose a model reference that already exists in that center.
type HarnessModelSelection struct {
	FollowDefault bool       `json:"followDefault"`
	ChannelID     string     `json:"channelId"`
	ModelID       string     `json:"modelId"`
	HasFallback   bool       `json:"hasFallback,omitempty"`
	Fallback      []ModelRef `json:"fallback,omitempty"`
}

type PublicHarness struct {
	ID                  string   `json:"id"`
	Name                string   `json:"name"`
	RouteID             string   `json:"routeId"`
	SystemPrompt        string   `json:"systemPrompt,omitempty"`
	OutputSchema        string   `json:"outputSchema,omitempty"`
	Tools               []string `json:"tools,omitempty"`
	ContextScope        string   `json:"contextScope,omitempty"`
	MaxTurns            int      `json:"maxTurns"`
	MaxTokens           int      `json:"maxTokens"`
	Temperature         float64  `json:"temperature"`
	RequireConfirmation bool     `json:"requireConfirmation"`
	UpdatedAt           string   `json:"updatedAt,omitempty"`
}

func defaultHarnesses() []Harness {
	return []Harness{
		{ID: consoleHarnessID, Name: "8099 配置助手", RouteID: defaultAgentRouteID, ContextScope: "runtime-context", MaxTurns: 8, MaxTokens: 700, Temperature: .1, RequireConfirmation: true},
		{ID: "ban-judgement", Name: "封禁研判", RouteID: "moderation", SystemPrompt: "你是 Telegram 群组内容审核助手，只依据提供的内容与审核信号判断 normal、ad 或 porn，不得编造用户信息。", OutputSchema: `{"category":"normal|ad|porn","confidence":0.0,"reason":"简短原因"}`, ContextScope: "message-and-moderation-signals", MaxTurns: 1, MaxTokens: 800, Temperature: .1},
		{ID: "private-chat", Name: "Telegram 私聊", RouteID: defaultAgentRouteID, ContextScope: "private-chat", MaxTurns: 8, MaxTokens: 600, Temperature: .2},
		{ID: "group-chat", Name: "Telegram 群聊", RouteID: defaultAgentRouteID, ContextScope: "current-group", MaxTurns: 6, MaxTokens: 500, Temperature: .2},
	}
}

func publicHarness(h Harness) PublicHarness {
	return PublicHarness{ID: h.ID, Name: h.Name, RouteID: h.RouteID, SystemPrompt: h.SystemPrompt, OutputSchema: h.OutputSchema, Tools: append([]string(nil), h.Tools...), ContextScope: h.ContextScope, MaxTurns: h.MaxTurns, MaxTokens: h.MaxTokens, Temperature: h.Temperature, RequireConfirmation: h.RequireConfirmation, UpdatedAt: h.UpdatedAt}
}

func normalizeHarness(h Harness) Harness {
	h.ID = strings.TrimSpace(h.ID)
	h.Name = strings.TrimSpace(h.Name)
	h.RouteID = strings.TrimSpace(h.RouteID)
	h.SystemPrompt = strings.TrimSpace(h.SystemPrompt)
	h.OutputSchema = strings.TrimSpace(h.OutputSchema)
	h.ContextScope = strings.TrimSpace(h.ContextScope)
	h.Tools = uniqueHarnessStrings(h.Tools)
	if h.MaxTurns == 0 {
		h.MaxTurns = 8
	}
	if h.MaxTokens == 0 {
		h.MaxTokens = 700
	}
	return h
}

func uniqueHarnessStrings(values []string) []string {
	seen := map[string]bool{}
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || utf8.RuneCountInString(value) > 120 || seen[value] || len(result) >= maxHarnessTools {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func validateHarness(h Harness, routes map[string]Route) error {
	if h.ID == "" || utf8.RuneCountInString(h.ID) > maxIDRunes || h.Name == "" || utf8.RuneCountInString(h.Name) > maxNameRunes {
		return errors.New("Harness 标识或名称无效")
	}
	if h.RouteID == "" {
		return fmt.Errorf("Harness %s 未关联模型路由", h.ID)
	}
	if len(routes) > 0 {
		_, ok := routes[h.RouteID]
		if !ok {
			return fmt.Errorf("Harness %s 关联的模型路由不存在: %s", h.ID, h.RouteID)
		}
	}
	if h.MaxTurns < 1 || h.MaxTurns > maxSessionTurnsForHarness || h.MaxTokens < minTokensLimit || h.MaxTokens > maxTokensLimit || h.Temperature < 0 || h.Temperature > maxTemperature {
		return errors.New("Harness 运行参数超出范围")
	}
	if utf8.RuneCountInString(h.SystemPrompt) > maxHarnessTextRunes || utf8.RuneCountInString(h.OutputSchema) > maxHarnessTextRunes || utf8.RuneCountInString(h.ContextScope) > 120 {
		return errors.New("Harness 文本过长")
	}
	return nil
}

const maxSessionTurnsForHarness = 20

func ensureDefaultHarnesses(cfg *Config) bool {
	changed := false
	byID := make(map[string]int, len(cfg.Harnesses))
	for i := range cfg.Harnesses {
		before := cfg.Harnesses[i]
		cfg.Harnesses[i] = normalizeHarness(cfg.Harnesses[i])
		if before.ID != cfg.Harnesses[i].ID || before.Name != cfg.Harnesses[i].Name || before.RouteID != cfg.Harnesses[i].RouteID || before.MaxTurns != cfg.Harnesses[i].MaxTurns || before.MaxTokens != cfg.Harnesses[i].MaxTokens || len(before.Tools) != len(cfg.Harnesses[i].Tools) {
			changed = true
		}
		byID[cfg.Harnesses[i].ID] = i
	}
	for _, item := range defaultHarnesses() {
		if index, ok := byID[item.ID]; ok {
			// Keep administrator customizations, but repair an empty route after a
			// route migration so a restart cannot leave a non-runnable Harness.
			if cfg.Harnesses[index].RouteID == "" {
				cfg.Harnesses[index].RouteID = item.RouteID
				changed = true
			}
			continue
		}
		cfg.Harnesses = append(cfg.Harnesses, item)
		changed = true
	}
	return changed
}

func defaultRouteIDForHarness(id string) string {
	if strings.TrimSpace(id) == "ban-judgement" {
		return "moderation"
	}
	return defaultAgentRouteID
}

func customHarnessRouteID(id string) string {
	return customHarnessPrefix + strings.TrimSpace(id)
}

func cloneHarnesses(values []Harness) []Harness {
	result := make([]Harness, 0, len(values))
	for _, item := range values {
		item.Tools = append([]string(nil), item.Tools...)
		result = append(result, item)
	}
	return result
}

func sortPublicHarnesses(values []PublicHarness) {
	sort.Slice(values, func(i, j int) bool { return values[i].ID < values[j].ID })
}

func harnessNow() string { return time.Now().UTC().Format(time.RFC3339Nano) }
