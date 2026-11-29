package common

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// BotSettings 是 8099 控制面与机器人执行面的稳定契约。
// 只包含允许运行时调整的策略；凭据和进程容量仍由 systemd 管理并重启生效。
type BotSettings struct {
	Version    int64                     `json:"version"`
	UpdatedAt  string                    `json:"updated_at"`
	ChangeNote string                    `json:"change_note,omitempty"`
	Moderation ModerationSettings        `json:"moderation"`
	Behavior   BehaviorSettings          `json:"behavior"`
	AI         AISettings                `json:"ai"`
	Punishment PunishmentSettings        `json:"punishment"`
	Appeal     AppealSettings            `json:"appeal"`
	Templates  map[string]PolicySettings `json:"templates,omitempty"`
	Groups     map[string]GroupPolicy    `json:"groups,omitempty"`
}

type PolicySettings struct {
	Moderation ModerationSettings `json:"moderation"`
	Behavior   BehaviorSettings   `json:"behavior"`
	AI         AISettings         `json:"ai"`
	Punishment PunishmentSettings `json:"punishment"`
	Appeal     AppealSettings     `json:"appeal"`
}

type AppealSettings struct {
	AutoUnban       bool `json:"auto_unban"`
	AutoUnmute      bool `json:"auto_unmute"`
	MaxSuccessCount int  `json:"max_success_count"`
}

type GroupPolicy struct {
	Template  string         `json:"template"`
	Overrides map[string]any `json:"overrides,omitempty"`
}

type ModerationSettings struct {
	Keywords         bool    `json:"keywords"`
	Bayes            bool    `json:"bayes"`
	Bio              bool    `json:"bio"`
	Garbage          bool    `json:"garbage"`
	AI               bool    `json:"ai"`
	BayesBanScore    float64 `json:"bayes_ban_score"`
	BayesWarnScore   float64 `json:"bayes_warn_score"`
	BayesMinEvidence int     `json:"bayes_min_evidence"`
}

type BehaviorSettings struct {
	NewcomerDays      int `json:"newcomer_days"`
	ProbeBanCount     int `json:"probe_ban_count"`
	CrossUserBanCount int `json:"cross_user_ban_count"`
}

type AISettings struct {
	AutoBanConfidence float64 `json:"auto_ban_confidence"`
	VoteConfidence    float64 `json:"vote_confidence"`
	FailureThreshold  int     `json:"failure_threshold"`
}

type PunishmentSettings struct {
	CrossGroupBan      bool `json:"cross_group_ban"`
	VoteLimit          int  `json:"vote_limit"`
	VoteTimeoutMinutes int  `json:"vote_timeout_minutes"`
	WarnBanThreshold   int  `json:"warn_ban_threshold"`
	// R114 §1 投票护栏（REVIEW-BOT A3/B1）。全部有默认值，群级 policy 可覆盖；
	// 0 值表示"未配置"（旧配置文件缺键），由 normalizePunishmentSettings 回填默认值。
	VoteMinMemberDays           int `json:"vote_min_member_days"`            // 普通成员入群满多少天才能投票
	VoteUserCooldownSeconds     int `json:"vote_user_cooldown_seconds"`      // 同一用户同群两次投票的最小间隔（秒）
	VoteGroupBurstLimit         int `json:"vote_group_burst_limit"`          // 窗口内单群最多接受多少票
	VoteGroupBurstWindowSeconds int `json:"vote_group_burst_window_seconds"` // 突发窗口与触发后的群级冷却时长（秒）
	VoteEvidenceFloor           int `json:"vote_evidence_floor"`             // 发起社区投票的最低证据分（总分或单信号，默认 80，范围 50-100）
	// 注（R114 产品决策 2026-10-18）：投票 spam 裁决的跨群扇出只走"实锤证据"，
	// 不设"管理员确认数"门槛——管理员一票即定案并关闭投票，确认数分支不可达，
	// 故不引入 vote_admin_confirmations_required 配置。未来若要做"确认窗口"
	// （点击后投票保持开放等待更多管理员确认），需同时重新引入该配置键。
}

const (
	// DefaultVoteMinMemberDays 普通成员入群时长门槛（天）。
	DefaultVoteMinMemberDays = 3
	// DefaultVoteUserCooldownSeconds 同一用户同群投票冷却（秒）。
	DefaultVoteUserCooldownSeconds = 60
	// DefaultVoteGroupBurstLimit / DefaultVoteGroupBurstWindowSeconds 单群突发投票上限与窗口。
	DefaultVoteGroupBurstLimit         = 5
	DefaultVoteGroupBurstWindowSeconds = 300
	// DefaultVoteEvidenceFloor 发起复核投票的默认最低证据分（R123/R126/R149）。
	DefaultVoteEvidenceFloor = 80
)

// normalizePunishmentSettings 把未配置（0/负）的投票护栏字段回填默认值。
// 旧 settings.json 没有这些键 → 反序列化后为 0；若不回填，0 天门槛/0 秒冷却
// 会退化成"无护栏"，与 fail-closed 原则相反。
func normalizePunishmentSettings(p *PunishmentSettings) {
	if p.VoteMinMemberDays <= 0 {
		p.VoteMinMemberDays = DefaultVoteMinMemberDays
	}
	if p.VoteUserCooldownSeconds <= 0 {
		p.VoteUserCooldownSeconds = DefaultVoteUserCooldownSeconds
	}
	if p.VoteGroupBurstLimit <= 0 {
		p.VoteGroupBurstLimit = DefaultVoteGroupBurstLimit
	}
	if p.VoteGroupBurstWindowSeconds <= 0 {
		p.VoteGroupBurstWindowSeconds = DefaultVoteGroupBurstWindowSeconds
	}
	if p.VoteEvidenceFloor <= 0 {
		p.VoteEvidenceFloor = DefaultVoteEvidenceFloor
	}
}

func DefaultBotSettings() BotSettings {
	s := BotSettings{Version: 1, Moderation: ModerationSettings{
		Keywords: true, Bayes: true, Bio: true, Garbage: true, AI: true,
		BayesBanScore: 1.0, BayesWarnScore: .3, BayesMinEvidence: 3,
	}, Behavior: BehaviorSettings{NewcomerDays: 7, ProbeBanCount: 2, CrossUserBanCount: 3},
		AI: AISettings{AutoBanConfidence: .7, VoteConfidence: .55, FailureThreshold: 10},
		// 保持现有跨群联动语义；若业务要关闭，应通过群/模板策略显式配置，不能借由默认值静默改变处罚范围。
		Punishment: PunishmentSettings{CrossGroupBan: true, VoteLimit: 3, VoteTimeoutMinutes: 10, WarnBanThreshold: 3,
			VoteMinMemberDays: DefaultVoteMinMemberDays, VoteUserCooldownSeconds: DefaultVoteUserCooldownSeconds,
			VoteGroupBurstLimit: DefaultVoteGroupBurstLimit, VoteGroupBurstWindowSeconds: DefaultVoteGroupBurstWindowSeconds},
		Appeal: AppealSettings{AutoUnban: true, AutoUnmute: true, MaxSuccessCount: 3}}
	standard := policyFromSettings(s)
	strict, relaxed, deleteOnly := standard, standard, standard
	strict.Behavior = BehaviorSettings{NewcomerDays: 10, ProbeBanCount: 2, CrossUserBanCount: 3}
	strict.AI = AISettings{AutoBanConfidence: .68, VoteConfidence: .5, FailureThreshold: 8}
	relaxed.Behavior = BehaviorSettings{NewcomerDays: 3, ProbeBanCount: 3, CrossUserBanCount: 4}
	relaxed.AI = AISettings{AutoBanConfidence: .8, VoteConfidence: .65, FailureThreshold: 10}
	deleteOnly.Punishment.CrossGroupBan = false
	s.Templates = map[string]PolicySettings{"standard": standard, "strict": strict, "relaxed": relaxed, "delete_only": deleteOnly}
	s.Groups = map[string]GroupPolicy{}
	return s
}

func policyFromSettings(s BotSettings) PolicySettings {
	return PolicySettings{s.Moderation, s.Behavior, s.AI, s.Punishment, s.Appeal}
}

// cloneJSONValue copies the JSON-shaped values accepted in group overrides.
// GroupPolicy uses map[string]any so a struct copy alone would still leak
// nested maps/slices from the published settings snapshot to its callers.
func cloneJSONValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneJSONMap(typed)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = cloneJSONValue(item)
		}
		return out
	default:
		return value
	}
}

func cloneJSONMap(values map[string]any) map[string]any {
	if values == nil {
		return nil
	}
	out := make(map[string]any, len(values))
	for key, item := range values {
		out[key] = cloneJSONValue(item)
	}
	return out
}

// cloneBotSettings returns a detached settings snapshot. Settings are read by
// the moderation hot path and written by the control plane concurrently, so
// callers must never receive the maps owned by settingsState directly.
func cloneBotSettings(s BotSettings) BotSettings {
	out := s
	if s.Templates != nil {
		out.Templates = make(map[string]PolicySettings, len(s.Templates))
		for name, policy := range s.Templates {
			out.Templates[name] = policy
		}
	}
	if s.Groups != nil {
		out.Groups = make(map[string]GroupPolicy, len(s.Groups))
		for groupID, binding := range s.Groups {
			out.Groups[groupID] = GroupPolicy{
				Template:  binding.Template,
				Overrides: cloneJSONMap(binding.Overrides),
			}
		}
	}
	return out
}

func mergeMap(dst, src map[string]any) {
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			dm, _ := dst[k].(map[string]any)
			if dm == nil {
				dm = map[string]any{}
			}
			mergeMap(dm, sm)
			dst[k] = dm
		} else {
			dst[k] = v
		}
	}
}

func resolveGroupSettings(s BotSettings, groupID string) BotSettings {
	group, ok := s.Groups[groupID]
	if !ok {
		return s
	}
	base, _ := json.Marshal(policyFromSettings(s))
	var merged map[string]any
	_ = json.Unmarshal(base, &merged)
	if tpl, exists := s.Templates[group.Template]; exists {
		b, _ := json.Marshal(tpl)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		mergeMap(merged, m)
	}
	mergeMap(merged, group.Overrides)
	b, _ := json.Marshal(merged)
	var p PolicySettings
	if json.Unmarshal(b, &p) != nil {
		return s
	}
	s.Moderation, s.Behavior, s.AI, s.Punishment, s.Appeal = p.Moderation, p.Behavior, p.AI, p.Punishment, p.Appeal
	return s
}

var settingsState = struct {
	sync.RWMutex
	v                 BotSettings
	effectivePolicies map[string]PolicySettings
}{v: DefaultBotSettings()}

func init() {
	settingsState.effectivePolicies = buildEffectivePolicies(settingsState.v)
}

// buildEffectivePolicies moves map merging and JSON normalization out of the
// moderation hot path. It is called only when a complete settings snapshot is
// loaded or published.
func buildEffectivePolicies(s BotSettings) map[string]PolicySettings {
	policies := make(map[string]PolicySettings, len(s.Groups))
	for groupID := range s.Groups {
		policies[groupID] = policyFromSettings(resolveGroupSettings(s, groupID))
	}
	return policies
}

// replaceBotSettingsLocked swaps the published snapshot and its derived,
// immutable policy index together. The caller must hold settingsState.Lock.
func replaceBotSettingsLocked(next BotSettings) {
	snapshot := cloneBotSettings(next)
	settingsState.v = snapshot
	settingsState.effectivePolicies = buildEffectivePolicies(snapshot)
}

func SettingsPath() string {
	if p := os.Getenv("BOT_SETTINGS_PATH"); p != "" {
		return p
	}
	return "/opt/tg-unban-bot/settings.json"
}

func GetBotSettings() BotSettings {
	settingsState.RLock()
	defer settingsState.RUnlock()
	return cloneBotSettings(settingsState.v)
}

// GetEffectivePolicy returns only the scalar policy needed by the execution
// path. Unlike GetEffectiveSettings it neither copies all group/template maps
// nor re-runs JSON merging for every incoming Telegram update.
func GetEffectivePolicy(chatID int64) PolicySettings {
	settingsState.RLock()
	defer settingsState.RUnlock()
	if policy, ok := settingsState.effectivePolicies[strconv.FormatInt(chatID, 10)]; ok {
		return policy
	}
	return policyFromSettings(settingsState.v)
}

// GetEffectiveSettings returns the full immutable view used by control-plane
// responses. Moderation code should use GetEffectivePolicy instead.
func GetEffectiveSettings(chatID int64) BotSettings {
	settingsState.RLock()
	defer settingsState.RUnlock()
	s := cloneBotSettings(settingsState.v)
	policy, ok := settingsState.effectivePolicies[strconv.FormatInt(chatID, 10)]
	if !ok {
		policy = policyFromSettings(settingsState.v)
	}
	s.Moderation, s.Behavior, s.AI, s.Punishment, s.Appeal = policy.Moderation, policy.Behavior, policy.AI, policy.Punishment, policy.Appeal
	return s
}

// normalizeBotSettings fills optional collections before validation and
// persistence. Validation receives a value, so doing this only inside
// ValidateBotSettings would not repair the snapshot that Publish writes.
func normalizeBotSettings(s *BotSettings) {
	if s == nil {
		return
	}
	defaults := DefaultBotSettings()
	if s.Appeal.MaxSuccessCount == 0 {
		s.Appeal.MaxSuccessCount = defaults.Appeal.MaxSuccessCount
	}
	// R114 §1：旧配置文件缺投票护栏键 → 回填默认值（0 值不能当作"无护栏"）。
	normalizePunishmentSettings(&s.Punishment)
	if s.Templates == nil {
		s.Templates = defaults.Templates
	}
	for name, policy := range s.Templates {
		normalizePunishmentSettings(&policy.Punishment)
		if policy.Appeal.MaxSuccessCount == 0 {
			policy.Appeal.MaxSuccessCount = s.Appeal.MaxSuccessCount
		}
		s.Templates[name] = policy
	}
	if s.Groups == nil {
		s.Groups = map[string]GroupPolicy{}
	}
}

// PublishBotSettings 是控制面的唯一设置发布入口。它执行乐观锁、完整校验、
// 原子落盘和内存切换，控制台及其他适配器不得绕过此函数直接改 settings.json。
func PublishBotSettings(expectedVersion int64, next BotSettings, note string) (BotSettings, error) {
	// The input may have come from a caller-owned JSON object. Detach it before
	// validating or serializing so the published transaction has one stable
	// snapshot throughout its optimistic-lock and persistence sequence.
	next = cloneBotSettings(next)
	settingsState.Lock()
	defer settingsState.Unlock()
	if settingsState.v.Version != expectedVersion {
		return cloneBotSettings(settingsState.v), fmt.Errorf("resource version conflict: current=%d expected=%d", settingsState.v.Version, expectedVersion)
	}
	next.Version = expectedVersion + 1
	next.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	next.ChangeNote = note
	normalizeBotSettings(&next)
	if err := ValidateBotSettings(next); err != nil {
		return cloneBotSettings(settingsState.v), err
	}
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return cloneBotSettings(settingsState.v), err
	}
	target := SettingsPath()
	if previous, err := os.ReadFile(target); err == nil {
		versions := filepath.Join(filepath.Dir(target), "settings-versions")
		if err := os.MkdirAll(versions, 0700); err != nil {
			return cloneBotSettings(settingsState.v), err
		}
		if err := GuardedWriteFile(filepath.Join(versions, fmt.Sprintf("v%d.json", expectedVersion)), previous, 0600); err != nil {
			return cloneBotSettings(settingsState.v), err
		}
	}
	if err := AtomicWriteFile(target, raw, 0600); err != nil {
		return cloneBotSettings(settingsState.v), err
	}
	// Keep the published state detached from the caller as well. Otherwise a
	// caller retaining next could mutate the active policy after this function
	// has completed, bypassing the optimistic lock and atomic persistence.
	replaceBotSettingsLocked(next)
	audit := filepath.Join(filepath.Dir(target), "settings-audit.jsonl")
	_ = AppendAudit(audit, map[string]any{"at": next.UpdatedAt, "action": "control_publish", "version": next.Version, "note": note})
	return cloneBotSettings(next), nil
}

func ValidateBotSettings(s BotSettings) error {
	normalizeBotSettings(&s)
	if err := validatePolicy(policyFromSettings(s)); err != nil {
		return err
	}
	for name, p := range s.Templates {
		if err := validatePolicy(p); err != nil {
			return fmt.Errorf("模板 %s: %w", name, err)
		}
	}
	for id, g := range s.Groups {
		if _, ok := s.Templates[g.Template]; !ok {
			return fmt.Errorf("群 %s 引用了不存在的模板 %s", id, g.Template)
		}
		if err := validatePolicy(policyFromSettings(effectiveFrom(s, id))); err != nil {
			return fmt.Errorf("群 %s: %w", id, err)
		}
	}
	return nil
}

func validatePolicy(p PolicySettings) error {
	if p.Moderation.BayesBanScore < .3 || p.Moderation.BayesBanScore > 10 {
		return fmt.Errorf("贝叶斯封禁阈值应在 0.3-10")
	}
	if p.Moderation.BayesWarnScore < 0 || p.Moderation.BayesWarnScore >= p.Moderation.BayesBanScore {
		return fmt.Errorf("贝叶斯警告阈值必须小于封禁阈值")
	}
	if p.Moderation.BayesMinEvidence < 1 || p.Moderation.BayesMinEvidence > 20 {
		return fmt.Errorf("贝叶斯最小证据数应在 1-20")
	}
	if p.Behavior.NewcomerDays < 1 || p.Behavior.NewcomerDays > 30 {
		return fmt.Errorf("新人窗口应在 1-30 天")
	}
	if p.Behavior.ProbeBanCount < 2 || p.Behavior.ProbeBanCount > 10 {
		return fmt.Errorf("试探封禁次数应在 2-10")
	}
	if p.Behavior.CrossUserBanCount < 1 || p.Behavior.CrossUserBanCount > 20 {
		return fmt.Errorf("跨用户封禁次数应在 1-20")
	}
	if p.AI.VoteConfidence < .3 || p.AI.AutoBanConfidence > 1 || p.AI.VoteConfidence >= p.AI.AutoBanConfidence {
		return fmt.Errorf("AI 置信度区间无效")
	}
	if p.AI.FailureThreshold < 1 || p.AI.FailureThreshold > 100 {
		return fmt.Errorf("AI 失败降级阈值应在 1-100")
	}
	if p.Punishment.VoteLimit < 2 || p.Punishment.VoteLimit > 10 {
		return fmt.Errorf("投票票数应在 2-10")
	}
	if p.Punishment.VoteTimeoutMinutes < 1 || p.Punishment.VoteTimeoutMinutes > 60 {
		return fmt.Errorf("投票超时应在 1-60 分钟")
	}
	if p.Punishment.VoteEvidenceFloor != 0 && (p.Punishment.VoteEvidenceFloor < 50 || p.Punishment.VoteEvidenceFloor > 100) {
		return fmt.Errorf("投票证据门槛应在 50-100")
	}
	if p.Punishment.WarnBanThreshold < 1 || p.Punishment.WarnBanThreshold > 20 {
		return fmt.Errorf("警告升级次数应在 1-20")
	}
	// R114 §1 投票护栏：范围校验，避免 0/负值退化成"无护栏"。
	if p.Punishment.VoteMinMemberDays < 1 || p.Punishment.VoteMinMemberDays > 90 {
		return fmt.Errorf("投票入群时长门槛应在 1-90 天")
	}
	if p.Punishment.VoteUserCooldownSeconds < 1 || p.Punishment.VoteUserCooldownSeconds > 3600 {
		return fmt.Errorf("投票用户冷却应在 1-3600 秒")
	}
	if p.Punishment.VoteGroupBurstLimit < 1 || p.Punishment.VoteGroupBurstLimit > 100 {
		return fmt.Errorf("投票群级突发上限应在 1-100")
	}
	if p.Punishment.VoteGroupBurstWindowSeconds < 10 || p.Punishment.VoteGroupBurstWindowSeconds > 86400 {
		return fmt.Errorf("投票群级突发窗口应在 10-86400 秒")
	}
	if p.Appeal.MaxSuccessCount < 1 || p.Appeal.MaxSuccessCount > 20 {
		return fmt.Errorf("自动解封次数应在 1-20")
	}
	return nil
}

func effectiveFrom(s BotSettings, id string) BotSettings {
	return resolveGroupSettings(s, id)
}

func loadBotSettings() error {
	b, err := os.ReadFile(SettingsPath())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var s BotSettings
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	normalizeBotSettings(&s)
	if err := ValidateBotSettings(s); err != nil {
		return err
	}
	settingsState.Lock()
	replaceBotSettingsLocked(s)
	settingsState.Unlock()
	return nil
}

// StartSettingsWatchContext runs the settings hot-reload loop under the
// process lifecycle. The no-argument wrapper is kept for tests and legacy
// embedders, while the bot passes its cancellable runtime context.
func StartSettingsWatchContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := loadBotSettings(); err != nil {
		log.Printf("[配置中心] 初始加载失败，使用安全默认值: %v", err)
	}
	go func() {
		defer RecoverGoroutine("settingsWatch")
		var lastMod time.Time
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				st, err := os.Stat(SettingsPath())
				if err != nil || st.ModTime().Equal(lastMod) {
					continue
				}
				if err := loadBotSettings(); err != nil {
					log.Printf("[配置中心] 拒绝无效配置: %v", err)
					continue
				}
				lastMod = st.ModTime()
				log.Printf("[配置中心] 已加载 settings v%d", GetBotSettings().Version)
			}
		}
	}()
}
