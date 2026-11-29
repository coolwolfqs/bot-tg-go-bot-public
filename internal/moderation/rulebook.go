package moderation

import (
	"math"
	"sort"
	"strings"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/risk"
)

// ScoringRule is the reviewable catalogue of automatic rule bands.  Detection
// code may have richer inputs, but it must emit one of these stable rule IDs
// and let risk.Policy select the disposition.  Human/admin verdicts and entry
// review are intentionally absent: they are authority/safety gates, not
// probabilistic content rules.
type ScoringRule struct {
	ID           string `json:"id"`
	DefaultScore int    `json:"defaultScore"`
	Description  string `json:"description"`
}

// ScoringRuleCatalog exposes the stable automatic rule vocabulary for tests,
// documentation, and future control-plane adapters.  Return a copy so callers
// cannot mutate the source of truth.
func ScoringRuleCatalog() []ScoringRule {
	rules := []ScoringRule{
		{ID: "ai.classification", DefaultScore: risk.DefaultPolicy().ReviewAt, Description: "模型结构化分类"},
		{ID: "ai.fallback", DefaultScore: risk.DefaultPolicy().ReviewAt, Description: "模型不可用时的保守降级"},
		{ID: "behavior.forward", DefaultScore: risk.DefaultPolicy().ReviewAt, Description: "转发、同源与转发洪泛"},
		{ID: "behavior.repeat", DefaultScore: risk.DefaultPolicy().ReviewAt, Description: "重复、相似、跨用户与跨群协同"},
		{ID: "behavior.warning-escalation", DefaultScore: risk.DefaultPolicy().RestrictAt, Description: "自动警告重复升级"},
		{ID: "content.bayes", DefaultScore: risk.DefaultPolicy().WarnAt, Description: "Bayes 统计证据"},
		{ID: "content.contact-card", DefaultScore: risk.DefaultPolicy().RestrictAt, Description: "联系人名片"},
		{ID: "content.bot-invite", DefaultScore: risk.DefaultPolicy().RestrictAt, Description: "多机器人提及（邀请刷屏）"},
		{ID: "content.evasion", DefaultScore: risk.DefaultPolicy().WarnAt, Description: "规避字符与罕见变体"},
		{ID: "content.probe", DefaultScore: risk.DefaultPolicy().WarnAt, Description: "短词和试探行为"},
		{ID: "content.review", DefaultScore: risk.DefaultPolicy().ReviewAt, Description: "兼容自动复核入口"},
		{ID: "content.warning", DefaultScore: risk.DefaultPolicy().WarnAt, Description: "兼容自动警告入口"},
		{ID: "context.new-account", DefaultScore: 35, Description: "只与其他独立证据合并的新账号上下文"},
		{ID: "keyword.ac", DefaultScore: risk.DefaultPolicy().ReviewAt, Description: "外置/内置关键词置信度映射"},
		{ID: "joint.account-content", DefaultScore: risk.DefaultPolicy().ReviewAt, Description: "账号与内容的联合信号"},
		{ID: "profile.bio", DefaultScore: risk.DefaultPolicy().ReviewAt, Description: "账号公开简介风险"},
		{ID: "profile.account-signature", DefaultScore: risk.DefaultPolicy().RestrictAt, Description: "账号昵称与公开简介组合"},
		{ID: "legacy.automatic", DefaultScore: risk.DefaultPolicy().RestrictAt, Description: "已迁移检测器的高置信兼容入口"},
	}
	sort.Slice(rules, func(i, j int) bool { return rules[i].ID < rules[j].ID })
	return rules
}

func ruleID(evidence moderationEvidence) string {
	if id := strings.TrimSpace(evidence.RuleID); id != "" {
		return id
	}
	return "legacy.automatic"
}

func signalWithPoints(evidence moderationEvidence, category string, points int) risk.Signal {
	return risk.Signal{
		RuleID:   ruleID(evidence),
		Points:   points,
		Category: category,
		Source:   evidence.Source,
		Reason:   evidence.Reason,
	}
}

func warningSignal(evidence moderationEvidence, category string) risk.Signal {
	return signalWithPoints(evidence, category, risk.DefaultPolicy().WarnAt)
}

func reviewSignal(evidence moderationEvidence, category string) risk.Signal {
	return signalWithPoints(evidence, category, risk.DefaultPolicy().ReviewAt)
}

// reviewBandPoints preserves evidence strength inside the review band without
// allowing a detector that explicitly selected community review to cross into
// automatic restriction merely because its source-specific score is high.
// For example, the historical profile rule treats raw bio scores 75-89 as
// review and reserves 90+ for direct restriction.
func reviewBandPoints(points int) int {
	policy := risk.DefaultPolicy()
	if points < policy.ReviewAt {
		return policy.ReviewAt
	}
	if points >= policy.RestrictAt {
		return policy.RestrictAt - 1
	}
	return points
}

func reviewBandSignal(evidence moderationEvidence, category string, points int) risk.Signal {
	return signalWithPoints(evidence, category, reviewBandPoints(points))
}

func restrictSignal(evidence moderationEvidence, category string) risk.Signal {
	return signalWithPoints(evidence, category, risk.DefaultPolicy().RestrictAt)
}

// keywordSignal maps the wordlist confidence directly to the shared 0-100
// scale.  Consequently a maintainer changing a word from .78 to .85 changes
// only rule scoring: .78 remains review while .85 reaches restrict under the
// stable policy.  Lower-confidence matches continue through other evidence
// paths and emit no standalone automatic signal.
func keywordSignal(result *common.AnalysisResult) (risk.Signal, bool) {
	if result == nil || result.Confidence < 0.5 {
		return risk.Signal{}, false
	}
	evidence := keywordEvidence(result)
	// Do not round a .849 confidence up into the historical .85 restrict
	// threshold. A tiny epsilon only neutralizes binary representation noise
	// at exact decimal boundaries such as .50 and .85.
	points := int(math.Floor(result.Confidence*100 + 1e-9))
	return signalWithPoints(evidence, result.Category, points), true
}

// aiSignal converts a model result only after the caller has evaluated the
// per-group model confidence thresholds.  Model confidence is not assumed to
// be calibrated identically to keyword confidence, so the rulebook emits the
// stable review/restrict bands rather than leaking model-specific thresholds
// into the executor.
func aiSignal(result *common.AnalysisResult, disposition risk.Disposition) risk.Signal {
	evidence := aiEvidence(result)
	switch disposition {
	case risk.Restrict:
		return restrictSignal(evidence, result.Category)
	case risk.Review:
		return reviewSignal(evidence, result.Category)
	default:
		return warningSignal(evidence, result.Category)
	}
}

// jointSignal is the score-native form of the historical joint decision
// matrix.  Its public compatibility wrapper remains in jointscore.go for
// existing tests, but the live handler now consumes this signal directly.
func jointSignal(uScore, cScore int, persona bool) (string, float64, risk.Signal, bool) {
	evidence := ruleEvidence("联合评分规则", "")
	switch {
	case uScore >= 70 && cScore >= 50:
		evidence.Reason = "用户名与消息内容双重信号达到限制阈值"
		return "ad", .90, restrictSignal(evidence, "ad"), true
	case uScore >= 50 && cScore >= 70:
		evidence.Reason = "用户名与消息内容双重信号达到限制阈值"
		return "ad", .85, restrictSignal(evidence, "ad"), true
	case uScore >= 80 && cScore >= 30:
		evidence.Reason = "账号风险高但内容证据不足，进入警告档"
		return "ad", .75, warningSignal(evidence, "ad"), true
	case uScore >= 60 && cScore >= 40:
		evidence.Reason = "账号与内容存在独立风险信号，进入人工复核档"
		return "ad", .60, reviewSignal(evidence, "ad"), true
	case persona && uScore >= 35 && cScore >= 10:
		evidence.Reason = "人设文案与账号风险组合，进入警告档"
		return "ad", .75, warningSignal(evidence, "ad"), true
	case persona && uScore >= 20 && cScore >= 25:
		evidence.Reason = "人设文案与账号风险组合，进入人工复核档"
		return "ad", .60, reviewSignal(evidence, "ad"), true
	default:
		return "", 0, risk.Signal{}, false
	}
}
