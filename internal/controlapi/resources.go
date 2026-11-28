package controlapi

import (
	"sort"
	"time"

	"tg-go-bot/internal/admin"
	"tg-go-bot/internal/agent"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/model"
	"tg-go-bot/internal/whitelist"
)

// ResourceDescriptor is the control-plane catalog entry for one bot-owned
// resource. A descriptor exposes ownership and version semantics without
// exposing host paths, credentials, or implementation details.
type ResourceDescriptor struct {
	ID          string `json:"id"`
	Scope       string `json:"scope"`
	Owner       string `json:"owner"`
	Storage     string `json:"storage"`
	Version     int64  `json:"version"`
	Writable    bool   `json:"writable"`
	Transaction string `json:"transaction"`
	Consistency string `json:"consistency"`
	Health      string `json:"health"`
}

type ResourceCatalogProfile struct {
	SchemaVersion   int                  `json:"schemaVersion"`
	GeneratedAt     string               `json:"generatedAt"`
	ResourceVersion int64                `json:"resourceVersion"`
	Resources       []ResourceDescriptor `json:"resources"`
}

func buildResourceCatalog() ResourceCatalogProfile {
	settings := common.GetBotSettings()
	agentProfile := agent.PublicProfile()
	agentScenarios := agent.PublicAgentScenarios()
	models := model.PublicProfile()
	resources := []ResourceDescriptor{
		{ID: "managed-groups", Scope: "system", Owner: "common.config", Storage: "config.json", Version: common.ConfigVersion(), Writable: true, Transaction: "changeset-or-adapter", Consistency: "strong", Health: "ready"},
		{ID: "bot-settings", Scope: "system/group", Owner: "common.settings", Storage: "settings.json", Version: settings.Version, Writable: true, Transaction: "changeset", Consistency: "strong", Health: "ready"},
		{ID: "group-state", Scope: "group", Owner: "common.groupstate", Storage: "group_state.json", Version: common.GroupStateVersion(), Writable: true, Transaction: "changeset-or-command", Consistency: "strong", Health: "ready"},
		{ID: "wordlists", Scope: "system", Owner: "common.wordlists", Storage: "wordlists.json", Version: common.WordlistsVersion(), Writable: true, Transaction: "changeset", Consistency: "eventual-hot-reload", Health: "ready"},
		{ID: "whitelist", Scope: "system", Owner: "whitelist.store", Storage: "whitelist.json", Version: whitelist.ResourceVersion(), Writable: true, Transaction: "changeset-or-sync", Consistency: "strong", Health: "ready"},
		{ID: "group-data", Scope: "group", Owner: "admin.data", Storage: "data.json", Version: admin.DataVersion(), Writable: true, Transaction: "group-profile", Consistency: "strong", Health: "ready"},
		{ID: "agent-policy", Scope: "system", Owner: "agent.config", Storage: "agent-services.json", Version: agentProfile.Version, Writable: true, Transaction: "agent-api", Consistency: "strong", Health: "ready"},
		{ID: "agent-scenarios", Scope: "system", Owner: "agent.profiles", Storage: "agent-profiles.json", Version: agentScenarios.Version, Writable: true, Transaction: "agent-api", Consistency: "strong", Health: "ready"},
		{ID: "model-center", Scope: "system", Owner: "model.config", Storage: "model-registry.json+secrets", Version: models.Version, Writable: true, Transaction: "model-api", Consistency: "strong", Health: "ready"},
		{ID: "appeal-reconciliation", Scope: "user/group", Owner: "appeal.reconcile", Storage: "telegram+telemetry+action-outbox", Version: 0, Writable: true, Transaction: "targeted-confirmation", Consistency: "read-after-write", Health: "ready"},
		{ID: "runtime", Scope: "read", Owner: "controlapi.runtime", Storage: "memory/telemetry", Version: 0, Writable: false, Transaction: "none", Consistency: "point-in-time", Health: "ready"},
	}
	sort.Slice(resources, func(i, j int) bool { return resources[i].ID < resources[j].ID })
	var resourceVersion int64
	for _, resource := range resources {
		if resource.Version > resourceVersion {
			resourceVersion = resource.Version
		}
	}
	return ResourceCatalogProfile{SchemaVersion: 1, GeneratedAt: time.Now().UTC().Format(time.RFC3339Nano), ResourceVersion: resourceVersion, Resources: resources}
}

func resourceVersions() map[string]int64 {
	catalog := buildResourceCatalog()
	versions := make(map[string]int64, len(catalog.Resources))
	for _, resource := range catalog.Resources {
		versions[resource.ID] = resource.Version
	}
	return versions
}
