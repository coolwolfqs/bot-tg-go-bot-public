package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/model"
)

const (
	ScenarioBanJudgement = "ban-judgement"
	ScenarioPrivateChat  = "private-chat"
	ScenarioGroupChat    = "group-chat"
)

// AgentScenario is intentionally small. It is a global application entry,
// not a group profile: the target group, user and message are runtime
// variables supplied by the caller. Model route, prompt, tools and runtime
// defaults are owned by model.Harness and referenced by HarnessRef.
type AgentScenario struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Scenario   string `json:"scenario"`
	Mode       string `json:"mode"`
	Enabled    bool   `json:"enabled"`
	HarnessRef string `json:"harnessRef"`
	UpdatedAt  string `json:"updatedAt,omitempty"`
}

type AgentScenarioInput struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Scenario   string `json:"scenario"`
	Mode       string `json:"mode"`
	Enabled    bool   `json:"enabled"`
	HarnessRef string `json:"harnessRef"`
}

type AgentScenarios struct {
	Version   int64           `json:"version"`
	UpdatedAt string          `json:"updatedAt,omitempty"`
	Scenarios []AgentScenario `json:"scenarios"`
}

// Harness and AgentProfile remain as read/write compatibility DTOs for the
// pre-R81 /agent/profiles contract. They are not persisted by the new Agent
// registry and are never used by the new runtime path.
type Harness struct {
	SystemPrompt        string   `json:"systemPrompt,omitempty"`
	OutputSchema        string   `json:"outputSchema,omitempty"`
	Tools               []string `json:"tools,omitempty"`
	ContextScope        string   `json:"contextScope,omitempty"`
	MaxTurns            int      `json:"maxTurns"`
	MaxTokens           int      `json:"maxTokens"`
	Temperature         float64  `json:"temperature"`
	RequireConfirmation bool     `json:"requireConfirmation"`
}

type AgentProfile struct {
	ID         string           `json:"id"`
	Name       string           `json:"name"`
	Scenario   string           `json:"scenario"`
	Mode       string           `json:"mode"`
	Enabled    bool             `json:"enabled"`
	HarnessRef string           `json:"harnessRef,omitempty"`
	Model      model.ModelRef   `json:"model,omitempty"`
	Fallback   []model.ModelRef `json:"fallback,omitempty"`
	Harness    Harness          `json:"harness,omitempty"`
	UpdatedAt  string           `json:"updatedAt,omitempty"`
}

type AgentProfileInput struct {
	ID         string           `json:"id"`
	Name       string           `json:"name"`
	Scenario   string           `json:"scenario"`
	Mode       string           `json:"mode"`
	Enabled    bool             `json:"enabled"`
	HarnessRef string           `json:"harnessRef"`
	Model      model.ModelRef   `json:"model"`
	Fallback   []model.ModelRef `json:"fallback"`
	Harness    Harness          `json:"harness"`
}

type AgentProfiles struct {
	Version   int64          `json:"version"`
	UpdatedAt string         `json:"updatedAt,omitempty"`
	Profiles  []AgentProfile `json:"profiles"`
}

type profileDisk struct {
	Version   int64           `json:"version"`
	UpdatedAt string          `json:"updated_at,omitempty"`
	Scenarios []AgentScenario `json:"scenarios,omitempty"`
	Profiles  []AgentProfile  `json:"profiles,omitempty"`
}

var profileState struct {
	sync.RWMutex
	path string
	data AgentScenarios
}

func DefaultProfilesPath() string {
	return filepath.Join(filepath.Dir(DefaultPath()), "agent-profiles.json")
}

func ConfigureProfiles(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("Agent 场景配置路径为空")
	}
	profileState.Lock()
	profileState.path = path
	profileState.data = AgentScenarios{Version: 1}
	profileState.Unlock()
	return nil
}

func LoadProfiles() error {
	profileState.Lock()
	defer profileState.Unlock()
	if profileState.path == "" {
		return errors.New("Agent 场景配置尚未初始化")
	}
	next := AgentScenarios{Version: 1, Scenarios: defaultAgentScenarios()}
	var raw []byte
	if contents, err := os.ReadFile(profileState.path); err == nil {
		raw = contents
		var disk profileDisk
		if err := json.Unmarshal(raw, &disk); err != nil {
			return fmt.Errorf("解析 Agent 场景配置失败: %w", err)
		}
		next.Version = disk.Version
		next.UpdatedAt = disk.UpdatedAt
		if len(disk.Scenarios) > 0 {
			next.Scenarios = disk.Scenarios
		} else if len(disk.Profiles) > 0 {
			// The model center has already imported old Harnesses. Only the
			// scenario/mode/enabled part is carried into the new owner.
			next.Scenarios = migrateLegacyProfiles(disk.Profiles)
		}
		if next.Version < 1 {
			next.Version = 1
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("读取 Agent 场景配置失败: %w", err)
	}
	normalizeScenarios(&next)
	if err := validateScenarios(next); err != nil {
		return err
	}
	profileState.data = next
	// New storage is written with `scenarios`; an old `profiles` file is
	// upgraded atomically after its model fields have been migrated.
	if len(raw) == 0 || hasLegacyProfileShape(raw) {
		return persistScenariosLocked(next)
	}
	return nil
}

func hasLegacyProfileShape(raw []byte) bool {
	return len(raw) > 0 && strings.Contains(string(raw), `"profiles"`)
}

func PublicAgentScenarios() AgentScenarios {
	profileState.RLock()
	defer profileState.RUnlock()
	return cloneScenarios(profileState.data)
}

func GetAgentScenario(id string) (AgentScenario, bool) {
	profileState.RLock()
	defer profileState.RUnlock()
	return getScenarioLocked(strings.TrimSpace(id))
}

func UpsertAgentScenario(expectedVersion int64, input AgentScenarioInput) (AgentScenarios, error) {
	profileState.Lock()
	defer profileState.Unlock()
	if profileState.data.Version != expectedVersion {
		return cloneScenarios(profileState.data), fmt.Errorf("resource version conflict: current=%d expected=%d", profileState.data.Version, expectedVersion)
	}
	scenario := normalizeScenario(AgentScenario{ID: strings.TrimSpace(input.ID), Name: strings.TrimSpace(input.Name), Scenario: strings.TrimSpace(input.Scenario), Mode: strings.TrimSpace(input.Mode), Enabled: input.Enabled, HarnessRef: strings.TrimSpace(input.HarnessRef)})
	if err := validateScenario(scenario); err != nil {
		return cloneScenarios(profileState.data), err
	}
	if scenario.HarnessRef != "" && model.Ready() {
		if _, ok := model.GetHarness(scenario.HarnessRef); !ok {
			return cloneScenarios(profileState.data), fmt.Errorf("Agent 场景引用的 Harness 不存在: %s", scenario.HarnessRef)
		}
	}
	index := scenarioIndex(profileState.data.Scenarios, scenario.ID)
	if index < 0 {
		return cloneScenarios(profileState.data), fmt.Errorf("Agent 仅支持固定三类场景，未知场景: %s", scenario.ID)
	}
	scenario.UpdatedAt = profileState.data.Scenarios[index].UpdatedAt
	profileState.data.Scenarios[index] = scenario
	return publishScenariosLocked()
}

func DeleteAgentScenario(expectedVersion int64, id string) (AgentScenarios, error) {
	profileState.Lock()
	defer profileState.Unlock()
	if profileState.data.Version != expectedVersion {
		return cloneScenarios(profileState.data), fmt.Errorf("resource version conflict: current=%d expected=%d", profileState.data.Version, expectedVersion)
	}
	return cloneScenarios(profileState.data), errors.New("内置 Agent 场景不允许删除")
}

// syncScenariosFromPolicy keeps the Telegram private/group scenario enabled
// flags aligned with the single-source Telegram entry policy so administrators
// never hit the legacy double-switch dead-end.
func syncScenariosFromPolicy(policy Policy) {
	profileState.Lock()
	defer profileState.Unlock()
	if len(profileState.data.Scenarios) == 0 {
		return
	}
	changed := false
	for i := range profileState.data.Scenarios {
		switch profileState.data.Scenarios[i].ID {
		case ScenarioPrivateChat:
			want := policy.Enabled && policy.PrivateEnabled
			if profileState.data.Scenarios[i].Enabled != want {
				profileState.data.Scenarios[i].Enabled = want
				changed = true
			}
		case ScenarioGroupChat:
			want := policy.Enabled && policy.GroupEnabled
			if profileState.data.Scenarios[i].Enabled != want {
				profileState.data.Scenarios[i].Enabled = want
				changed = true
			}
		}
	}
	if !changed {
		return
	}
	if profileState.path != "" {
		_, _ = publishScenariosLocked()
	}
}

func defaultAgentScenarios() []AgentScenario {
	return []AgentScenario{
		{ID: ScenarioBanJudgement, Name: "封禁研判", Scenario: ScenarioBanJudgement, Mode: "observe", Enabled: true, HarnessRef: "ban-judgement"},
		{ID: ScenarioPrivateChat, Name: "Telegram 私聊", Scenario: ScenarioPrivateChat, Mode: "observe", Enabled: true, HarnessRef: "private-chat"},
		{ID: ScenarioGroupChat, Name: "Telegram 群聊", Scenario: ScenarioGroupChat, Mode: "observe", Enabled: true, HarnessRef: "group-chat"},
	}
}

func migrateLegacyProfiles(profiles []AgentProfile) []AgentScenario {
	result := defaultAgentScenarios()
	for _, profile := range profiles {
		id, ok := legacyScenarioID(profile.ID)
		if !ok {
			continue
		}
		index := scenarioIndex(result, id)
		if index < 0 {
			continue
		}
		result[index].Name = profile.Name
		result[index].Mode = profile.Mode
		result[index].Enabled = profile.Enabled
		result[index].UpdatedAt = profile.UpdatedAt
		result[index].HarnessRef = legacyHarnessRef(profile.ID)
	}
	return result
}

func normalizeScenarios(data *AgentScenarios) bool {
	changed := false
	known := map[string]AgentScenario{}
	for _, scenario := range data.Scenarios {
		if legacy, ok := legacyScenarioID(scenario.ID); ok {
			scenario.ID = legacy
		}
		if !isScenarioID(scenario.ID) {
			changed = true
			continue
		}
		known[scenario.ID] = normalizeScenario(scenario)
	}
	defaults := defaultAgentScenarios()
	data.Scenarios = make([]AgentScenario, 0, len(defaults))
	for _, fallback := range defaults {
		if current, ok := known[fallback.ID]; ok {
			if current.HarnessRef == "" {
				current.HarnessRef = fallback.HarnessRef
				changed = true
			}
			data.Scenarios = append(data.Scenarios, current)
		} else {
			data.Scenarios = append(data.Scenarios, fallback)
			changed = true
		}
	}
	return changed
}

func normalizeScenario(scenario AgentScenario) AgentScenario {
	scenario.ID = strings.TrimSpace(scenario.ID)
	scenario.Name = strings.TrimSpace(scenario.Name)
	scenario.Scenario = strings.TrimSpace(scenario.Scenario)
	scenario.Mode = strings.TrimSpace(scenario.Mode)
	scenario.HarnessRef = strings.TrimSpace(scenario.HarnessRef)
	if scenario.Scenario == "" {
		scenario.Scenario = scenario.ID
	}
	if scenario.Mode == "" {
		scenario.Mode = "observe"
	}
	return scenario
}

func validateScenarios(data AgentScenarios) error {
	if len(data.Scenarios) != 3 {
		return errors.New("Agent 场景必须保持封禁研判、私聊、群聊三类")
	}
	seen := map[string]bool{}
	for _, scenario := range data.Scenarios {
		if seen[scenario.ID] {
			return fmt.Errorf("Agent 场景 ID 重复: %s", scenario.ID)
		}
		seen[scenario.ID] = true
		if err := validateScenario(scenario); err != nil {
			return err
		}
	}
	return nil
}

func validateScenario(scenario AgentScenario) error {
	if !isScenarioID(scenario.ID) || scenario.Name == "" || utf8.RuneCountInString(scenario.Name) > 160 {
		return errors.New("Agent 场景标识或名称无效")
	}
	switch scenario.Mode {
	case "observe", "plan", "confirm", "execute":
	default:
		return errors.New("Agent 受控模式无效")
	}
	if scenario.HarnessRef == "" || utf8.RuneCountInString(scenario.HarnessRef) > 96 {
		return errors.New("Agent 场景必须关联 Harness")
	}
	return nil
}

func isScenarioID(id string) bool {
	switch strings.TrimSpace(id) {
	case ScenarioBanJudgement, ScenarioPrivateChat, ScenarioGroupChat:
		return true
	default:
		return false
	}
}

func legacyScenarioID(id string) (string, bool) {
	switch strings.TrimSpace(id) {
	case "telegram-private", ScenarioPrivateChat:
		return ScenarioPrivateChat, true
	case "telegram-group", ScenarioGroupChat:
		return ScenarioGroupChat, true
	case ScenarioBanJudgement:
		return ScenarioBanJudgement, true
	default:
		return "", false
	}
}

func legacyHarnessRef(id string) string {
	switch strings.TrimSpace(id) {
	case "console":
		return "console-config"
	case "telegram-private":
		return "private-chat"
	case "telegram-group":
		return "group-chat"
	case ScenarioBanJudgement:
		return "ban-judgement"
	default:
		return strings.TrimSpace(id)
	}
}

func getScenarioLocked(id string) (AgentScenario, bool) {
	if id == "console" {
		return AgentScenario{ID: "console", Name: "8099 配置助手", Scenario: "console", Mode: "confirm", Enabled: true, HarnessRef: "console-config"}, true
	}
	if legacy, ok := legacyScenarioID(id); ok {
		id = legacy
	}
	for _, scenario := range profileState.data.Scenarios {
		if scenario.ID == id {
			return scenario, true
		}
	}
	return AgentScenario{}, false
}

func scenarioIndex(values []AgentScenario, id string) int {
	for index, value := range values {
		if value.ID == id {
			return index
		}
	}
	return -1
}

func publishScenariosLocked() (AgentScenarios, error) {
	next := cloneScenarios(profileState.data)
	next.Version++
	next.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if err := persistScenariosLocked(next); err != nil {
		return cloneScenarios(profileState.data), err
	}
	profileState.data = next
	return cloneScenarios(next), nil
}

func persistScenariosLocked(scenarios AgentScenarios) error {
	raw, err := json.MarshalIndent(profileDisk{Version: scenarios.Version, UpdatedAt: scenarios.UpdatedAt, Scenarios: scenarios.Scenarios}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(profileState.path), 0700); err != nil {
		return err
	}
	if err := common.GuardTestWrite(profileState.path); err != nil { // R125
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(profileState.path), ".agent-scenarios-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0600); err != nil {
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
	return os.Rename(tmpName, profileState.path)
}

func cloneScenarios(in AgentScenarios) AgentScenarios {
	out := in
	out.Scenarios = append([]AgentScenario(nil), in.Scenarios...)
	return out
}

// PublicAgentProfiles is the legacy projection used by older Control API
// clients. The new /agent/scenarios endpoint never exposes model references or
// Harness bodies; this projection exists only during the migration window.
func PublicAgentProfiles() AgentProfiles {
	data := PublicAgentScenarios()
	profiles := make([]AgentProfile, 0, 4)
	profiles = append(profiles, legacyProfileFor(AgentScenario{ID: "console", Name: "8099 配置助手", Scenario: "console", Mode: "confirm", Enabled: true, HarnessRef: "console-config"}))
	for _, scenario := range data.Scenarios {
		legacyID := scenario.ID
		legacyScenario := scenario.Scenario
		switch scenario.ID {
		case ScenarioPrivateChat:
			legacyID, legacyScenario = "telegram-private", "private"
		case ScenarioGroupChat:
			legacyID, legacyScenario = "telegram-group", "group"
		case ScenarioBanJudgement:
			legacyID, legacyScenario = "ban-judgement", "ban-judgement"
		}
		profile := scenario
		profile.ID, profile.Scenario = legacyID, legacyScenario
		profiles = append(profiles, legacyProfileFor(profile))
	}
	return AgentProfiles{Version: data.Version, UpdatedAt: data.UpdatedAt, Profiles: profiles}
}

func legacyProfileFor(scenario AgentScenario) AgentProfile {
	profile := AgentProfile{ID: scenario.ID, Name: scenario.Name, Scenario: scenario.Scenario, Mode: scenario.Mode, Enabled: scenario.Enabled, HarnessRef: scenario.HarnessRef, UpdatedAt: scenario.UpdatedAt}
	if harness, ok := model.GetHarness(scenario.HarnessRef); ok {
		profile.Harness = Harness{SystemPrompt: harness.SystemPrompt, OutputSchema: harness.OutputSchema, Tools: append([]string(nil), harness.Tools...), ContextScope: harness.ContextScope, MaxTurns: harness.MaxTurns, MaxTokens: harness.MaxTokens, Temperature: harness.Temperature, RequireConfirmation: harness.RequireConfirmation}
	}
	return profile
}

func GetAgentProfile(id string) (AgentProfile, bool) {
	scenario, ok := GetAgentScenario(id)
	if !ok {
		return AgentProfile{}, false
	}
	if id == "console" {
		return legacyProfileFor(scenario), true
	}
	legacyID := scenario.ID
	legacyScenario := scenario.Scenario
	if scenario.ID == ScenarioPrivateChat {
		legacyID, legacyScenario = "telegram-private", "private"
	} else if scenario.ID == ScenarioGroupChat {
		legacyID, legacyScenario = "telegram-group", "group"
	}
	scenario.ID, scenario.Scenario = legacyID, legacyScenario
	return legacyProfileFor(scenario), true
}

func UpsertAgentProfile(expectedVersion int64, input AgentProfileInput) (AgentProfiles, error) {
	legacyID := strings.TrimSpace(input.ID)
	id, ok := legacyScenarioID(legacyID)
	if legacyID == "console" {
		id = ""
		ok = true
	}
	if !ok {
		return PublicAgentProfiles(), fmt.Errorf("旧 Agent 场景不存在: %s", legacyID)
	}
	if id == "" {
		// The console Harness is model-owned. Keep this compatibility method
		// read-only for the retired console profile to avoid a second write path.
		return PublicAgentProfiles(), errors.New("8099 控制台 Agent 已迁移到模型配置中的 Harness")
	}
	if strings.TrimSpace(input.HarnessRef) == "" {
		input.HarnessRef = legacyHarnessRef(legacyID)
	}
	result, err := UpsertAgentScenario(expectedVersion, AgentScenarioInput{ID: id, Name: input.Name, Scenario: id, Mode: input.Mode, Enabled: input.Enabled, HarnessRef: input.HarnessRef})
	if err != nil {
		return PublicAgentProfiles(), err
	}
	return AgentProfiles{Version: result.Version, UpdatedAt: result.UpdatedAt, Profiles: PublicAgentProfiles().Profiles}, nil
}

func DeleteAgentProfile(expectedVersion int64, id string) (AgentProfiles, error) {
	_, err := DeleteAgentScenario(expectedVersion, id)
	return PublicAgentProfiles(), err
}

func ResetProfilesForTest() {
	profileState.Lock()
	profileState.path = ""
	profileState.data = AgentScenarios{}
	profileState.Unlock()
}
