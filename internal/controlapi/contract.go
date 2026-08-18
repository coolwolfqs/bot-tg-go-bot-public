// Package controlapi exposes the bot's versioned local control contract.
// The 8099 console is an adapter of this API; it does not own bot policy rules.
package controlapi

import (
	"encoding/json"

	"tg-go-bot/internal/admin"
	"tg-go-bot/internal/agent"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/model"
	"tg-go-bot/internal/whitelist"
)

type Field struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Label    string   `json:"label"`
	Required bool     `json:"required,omitempty"`
	Minimum  *float64 `json:"minimum,omitempty"`
	Maximum  *float64 `json:"maximum,omitempty"`
}
type Module struct {
	ID      string  `json:"id"`
	Version int     `json:"version"`
	Name    string  `json:"name"`
	Scope   string  `json:"scope"`
	Risk    string  `json:"risk"`
	Reload  string  `json:"reload"`
	Owner   string  `json:"owner"`
	Fields  []Field `json:"fields"`
	Health  string  `json:"health"`
}
type RuleStage struct {
	ID       string   `json:"id"`
	Module   string   `json:"module"`
	Order    int      `json:"order"`
	Evidence string   `json:"evidence"`
	Actions  []string `json:"actions"`
}

func number(v float64) *float64 { return &v }

func Modules() []Module {
	return []Module{
		{ID: "moderation", Version: 1, Name: "内容审核", Scope: "group", Risk: "medium", Reload: "hot", Owner: "bot", Health: "ready", Fields: []Field{{ID: "keywords", Type: "boolean", Label: "关键词审核"}, {ID: "bayes", Type: "boolean", Label: "贝叶斯审核"}, {ID: "bio", Type: "boolean", Label: "资料审核"}, {ID: "garbage", Type: "boolean", Label: "垃圾内容"}, {ID: "ai", Type: "boolean", Label: "AI 审核"}, {ID: "bayes_ban_score", Type: "number", Label: "封禁阈值", Minimum: number(.3), Maximum: number(10)}}},
		{ID: "behavior", Version: 1, Name: "行为识别", Scope: "group", Risk: "medium", Reload: "hot", Owner: "bot", Health: "ready", Fields: []Field{{ID: "newcomer_days", Type: "integer", Label: "新人窗口", Minimum: number(1), Maximum: number(30)}, {ID: "probe_ban_count", Type: "integer", Label: "试探封禁次数", Minimum: number(2), Maximum: number(10)}}},
		{ID: "ai", Version: 1, Name: "AI 审核", Scope: "group", Risk: "high", Reload: "hot", Owner: "bot", Health: "ready", Fields: []Field{{ID: "auto_ban_confidence", Type: "number", Label: "自动封禁置信度", Minimum: number(.5), Maximum: number(1)}, {ID: "vote_confidence", Type: "number", Label: "投票置信度", Minimum: number(.3), Maximum: number(.95)}}},
		{ID: "punishment", Version: 1, Name: "处罚策略", Scope: "group", Risk: "high", Reload: "hot", Owner: "bot", Health: "ready", Fields: []Field{{ID: "cross_group_ban", Type: "boolean", Label: "跨群封禁"}, {ID: "vote_limit", Type: "integer", Label: "投票票数", Minimum: number(2), Maximum: number(10)}}},
		{ID: "appeal", Version: 1, Name: "解封申诉", Scope: "group", Risk: "medium", Reload: "hot", Owner: "bot", Health: "ready", Fields: []Field{{ID: "auto_unban", Type: "boolean", Label: "自动解封"}, {ID: "auto_unmute", Type: "boolean", Label: "自动解除禁言"}}},
		{ID: "protection", Version: 1, Name: "入群防护", Scope: "group", Risk: "medium", Reload: "immediate", Owner: "bot", Health: "ready", Fields: []Field{{ID: "captcha", Type: "object", Label: "验证码"}, {ID: "antiflood", Type: "object", Label: "防刷"}, {ID: "welcome", Type: "object", Label: "欢迎语"}, {ID: "goodbye", Type: "object", Label: "欢送语"}}},
		{ID: "management", Version: 1, Name: "群内容管理", Scope: "group", Risk: "low", Reload: "immediate", Owner: "bot", Health: "ready", Fields: []Field{{ID: "rules", Type: "object", Label: "群规则"}, {ID: "filters", Type: "array", Label: "过滤器"}, {ID: "locks", Type: "object", Label: "消息锁"}}},
		{ID: "wordlists", Version: 1, Name: "识别词表", Scope: "system", Risk: "high", Reload: "hot", Owner: "bot", Health: "ready"},
		{ID: "whitelist", Version: 1, Name: "全局白名单", Scope: "system", Risk: "high", Reload: "immediate", Owner: "bot", Health: "ready", Fields: []Field{{ID: "entries", Type: "array", Label: "豁免用户"}}},
		{ID: "model-center", Version: 2, Name: "统一模型中心", Scope: "system", Risk: "high", Reload: "hot", Owner: "bot", Health: "ready", Fields: []Field{{ID: "channels", Type: "array", Label: "模型渠道"}, {ID: "catalog", Type: "array", Label: "自动模型目录"}, {ID: "routes", Type: "array", Label: "模型路由"}, {ID: "harnesses", Type: "array", Label: "Harness"}}},
		{ID: "agent-conversation", Version: 3, Name: "对话 Agent", Scope: "system", Risk: "medium", Reload: "hot", Owner: "bot", Health: "ready", Fields: []Field{{ID: "scenarios", Type: "array", Label: "全局三类场景"}, {ID: "privateEnabled", Type: "boolean", Label: "私聊对话"}, {ID: "groupEnabled", Type: "boolean", Label: "群聊对话"}}},
		{ID: "runtime", Version: 1, Name: "运行观测", Scope: "read", Risk: "low", Reload: "none", Owner: "bot", Health: "ready"},
	}
}

func Rules() []RuleStage {
	return []RuleStage{
		{ID: "whitelist-exemption", Module: "whitelist", Order: 0, Evidence: "global user whitelist", Actions: []string{"allow"}},
		{ID: "admin-exemption", Module: "moderation", Order: 10, Evidence: "administrator", Actions: []string{"allow"}},
		{ID: "forward-and-contact", Module: "moderation", Order: 20, Evidence: "forward/contact", Actions: []string{"ban"}},
		{ID: "reputation-memory", Module: "behavior", Order: 30, Evidence: "history/repeat/simhash", Actions: []string{"ban", "vote", "warn"}},
		{ID: "keyword-ac", Module: "moderation", Order: 40, Evidence: "keyword confidence", Actions: []string{"ban", "vote"}},
		{ID: "joint-score", Module: "moderation", Order: 50, Evidence: "content/persona/behavior", Actions: []string{"ban", "vote", "warn"}},
		{ID: "local-fallback", Module: "moderation", Order: 60, Evidence: "rare/short/garbage/bayes/bio", Actions: []string{"ban", "vote", "warn", "allow"}},
		{ID: "ai-final", Module: "ai", Order: 70, Evidence: "model confidence", Actions: []string{"ban", "vote", "allow"}},
	}
}

type GroupProfile struct {
	Identity          common.GroupEntry  `json:"identity"`
	ModerationEnabled bool               `json:"moderationEnabled"`
	NoBan             bool               `json:"noBan"`
	PolicyBinding     common.GroupPolicy `json:"policyBinding"`
	Policy            common.BotSettings `json:"policy"`
	Protection        struct {
		Captcha   admin.CaptchaConfig   `json:"captcha"`
		Antiflood admin.AntifloodConfig `json:"antiflood"`
		Welcome   admin.WelcomeConfig   `json:"welcome"`
		Goodbye   admin.GoodbyeConfig   `json:"goodbye"`
	} `json:"protection"`
	SystemMessageCleanup admin.SystemMessageCleanupStatus `json:"systemMessageCleanup"`
	ContentManagement    struct {
		Rules   admin.GroupRules   `json:"rules"`
		Filters []admin.FilterRule `json:"filters"`
		Locks   admin.LockConfig   `json:"locks"`
	} `json:"contentManagement"`
	Metadata struct {
		SchemaVersion   int   `json:"schemaVersion"`
		ResourceVersion int64 `json:"resourceVersion"`
	} `json:"metadata"`
}

type ConfigProfile struct {
	Version       int64               `json:"version"`
	ManagedGroups []common.GroupEntry `json:"managed_groups"`
	OwnerID       int64               `json:"owner_id,omitempty"`
}

type SystemProfile struct {
	Settings         common.BotSettings   `json:"settings"`
	Wordlists        common.WordlistsFile `json:"wordlists"`
	Whitelist        []whitelist.Entry    `json:"whitelist"`
	GroupStates      map[string]bool      `json:"groupStates"`
	NoBanGroups      []int64              `json:"noBanGroups"`
	Modules          []Module             `json:"modules"`
	Rules            []RuleStage          `json:"rules"`
	Agent            agent.Profile        `json:"agent"`
	AgentProfiles    agent.AgentProfiles  `json:"agentProfiles"`
	AgentScenarios   agent.AgentScenarios `json:"agentScenarios"`
	Models           model.Profile        `json:"models"`
	ResourceVersions map[string]int64     `json:"resourceVersions"`
	Metadata         struct {
		SchemaVersion   int   `json:"schemaVersion"`
		ResourceVersion int64 `json:"resourceVersion"`
	} `json:"metadata"`
}

type ChangeSetRequest struct {
	Scope           string          `json:"scope"`
	TargetID        int64           `json:"targetId"`
	Resource        string          `json:"resource,omitempty"`
	ExpectedVersion int64           `json:"expectedVersion"`
	Patch           json.RawMessage `json:"patch"`
	Note            string          `json:"note"`
	Actor           string          `json:"actor,omitempty"`
}
type ChangeSet struct {
	ID        string           `json:"id"`
	Status    string           `json:"status"`
	Request   ChangeSetRequest `json:"request"`
	Risk      string           `json:"risk"`
	CreatedAt string           `json:"createdAt"`
	UpdatedAt string           `json:"updatedAt,omitempty"`
	ExpiresAt string           `json:"expiresAt"`
	Error     string           `json:"error,omitempty"`
}
