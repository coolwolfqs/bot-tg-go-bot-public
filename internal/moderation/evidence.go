package moderation

import (
	"fmt"
	"html"
	"strings"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/risk"
)

// moderationEvidence is the human-readable projection of a rule signal and
// its resulting assessment.  RuleID is stable for audits; Source and Reason
// remain presentation text and never act as an implicit control flow key.
type moderationEvidence struct {
	RuleID       string
	Score        int
	Disposition  string
	Source       string
	Reason       string
	MatchedTerms []string
}

const (
	evidenceSourceKeyword  = "本地关键词规则"
	evidenceSourceAI       = "AI 判定"
	evidenceSourceFallback = "AI 降级规则"
	evidenceSourceVote     = "群内投票"
)

func moderationCategoryLabel(category string) string {
	switch category {
	case "ad":
		return "广告推广"
	case "porn":
		return "色情内容"
	default:
		return "违规内容"
	}
}

// trimNoticeText bounds model- or user-controlled text before it reaches a
// group notice. Escaping is intentionally done at the final rendering point.
func trimNoticeText(text string, maxRunes int) string {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\x00", ""))
	if text == "" {
		return ""
	}
	if maxRunes <= 0 {
		return ""
	}
	return truncate(text, maxRunes)
}

func cloneModerationEvidence(e moderationEvidence) moderationEvidence {
	e.MatchedTerms = append([]string(nil), e.MatchedTerms...)
	return e
}

func ruleEvidence(source, reason string) moderationEvidence {
	return moderationEvidence{RuleID: evidenceRuleID(source), Source: source, Reason: reason}
}

func keywordEvidence(result *common.AnalysisResult) moderationEvidence {
	ev := moderationEvidence{
		RuleID: evidenceRuleKeyword,
		Source: evidenceSourceKeyword,
		Reason: "命中本地关键词规则",
	}
	if result == nil {
		return ev
	}
	if len(result.MatchedTerms) > 0 {
		ev.Reason = "命中违禁词"
		ev.MatchedTerms = append([]string(nil), result.MatchedTerms...)
	}
	if result.Category == "ad" || result.Category == "porn" {
		ev.Reason += "（" + moderationCategoryLabel(result.Category) + "）"
	}
	return ev
}

func aiEvidence(result *common.AnalysisResult) moderationEvidence {
	ev := moderationEvidence{RuleID: evidenceRuleAI, Source: evidenceSourceAI}
	if result == nil {
		ev.Reason = "AI 未返回有效判定结果"
		return ev
	}
	if result.Origin == "ai_fallback" || result.Origin == "ai_unavailable" {
		ev.RuleID = evidenceRuleAIFallback
		ev.Source = evidenceSourceFallback
	}
	ev.Reason = trimNoticeText(result.Reason, 180)
	if result.Origin == "ai" && result.SecondaryReview != nil {
		secondary := result.SecondaryReview
		if isValidAICategory(secondary.Category) && secondary.Confidence >= 0 && secondary.Confidence <= 1 {
			reason := trimNoticeText(secondary.Reason, 96)
			projection := fmt.Sprintf("深度复核辅助证据：%s %.2f", secondary.Category, secondary.Confidence)
			if reason != "" {
				projection += "（" + reason + "）"
			}
			if ev.Reason != "" {
				ev.Reason += "；"
			}
			ev.Reason = trimNoticeText(ev.Reason+projection, 180)
		}
	}
	if ev.Reason == "" {
		if ev.Source == evidenceSourceFallback {
			ev.Reason = "AI 服务不可用，未形成有效 AI 判定，已按降级策略处置"
		} else {
			ev.Reason = "模型未返回可解释原因"
		}
	}
	return ev
}

func voteEvidence(msgText string) moderationEvidence {
	ev := moderationEvidence{
		RuleID: evidenceRuleHumanVote,
		Source: evidenceSourceVote,
		Reason: "群友投票判定为垃圾信息",
	}
	if kw := localKeywordMatch(normalizeForDetection(msgText)); kw != nil {
		ev.MatchedTerms = append([]string(nil), kw.MatchedTerms...)
	}
	return ev
}

// deriveSpamEvidence is the compatibility path for older callers. It keeps
// the existing handleSpam signature while ensuring that a non-AI rule is not
// mislabeled as an AI decision.
func deriveSpamEvidence(text, category string, repeatCount int) moderationEvidence {
	if repeatCount >= 3 {
		return ruleEvidence("重复内容规则", fmt.Sprintf("发送重复广告消息（第%d次）", repeatCount+1))
	}
	if kw := localKeywordMatch(normalizeForDetection(text)); kw != nil && kw.Confidence >= 0.85 {
		return keywordEvidence(kw)
	}
	return ruleEvidence("自动审核规则", fmt.Sprintf("自动规则判定为%s", moderationCategoryLabel(category)))
}

const (
	evidenceRuleKeyword    = "keyword.ac"
	evidenceRuleAI         = "ai.classification"
	evidenceRuleAIFallback = "ai.fallback"
	evidenceRuleHumanVote  = "human.vote"
)

// evidenceRuleID provides stable IDs for legacy detector evidence while the
// detectors are progressively moved to direct signal creation.  Unknown
// sources deliberately land in one compatibility ID rather than creating
// user-facing strings as dynamic rule identifiers.
func evidenceRuleID(source string) string {
	switch strings.TrimSpace(source) {
	case "账号签名规则", "特殊词 + 账号签名规则":
		return "profile.account-signature"
	case "账号简介规则":
		return "profile.bio"
	case "联系人名片规则":
		return "content.contact-card"
	case "多机器人提及规则":
		return "content.bot-invite"
	case "转发回复账号规则", "转发试探规则", "转发刷屏规则":
		return "behavior.forward"
	case "跨用户重复规则", "跨群协同规则", "相似内容规则", "重复内容规则":
		return "behavior.repeat"
	case "本地关键词规则":
		return evidenceRuleKeyword
	case "联合评分规则":
		return "joint.account-content"
	case "贝叶斯统计规则":
		return "content.bayes"
	case "敏感短词规则", "短词试探规则", "特殊词试探规则", "无意义短消息规则":
		return "content.probe"
	case "生僻字试探规则", "变体字试探规则":
		return "content.evasion"
	case "累计警告升级规则":
		return "behavior.warning-escalation"
	case "跨群风险记忆规则":
		return "behavior.cross-group-risk"
	case "NoBan高频冷却规则":
		return "behavior.noban-cooldown"
	case "试探观察期规则":
		return "behavior.probe-watch"
	case "昵称家族集群规则":
		return "behavior.family-cluster"
	case "自动警告规则":
		return "content.warning"
	case "自动复核规则":
		return "content.review"
	case "投票裁决回灌规则", "管理员历史判定":
		return "human.memory"
	case "Telegram网络状态":
		return "operational.profile-network"
	default:
		return "legacy.automatic"
	}
}

func evidenceWithAssessment(e moderationEvidence, assessment risk.Assessment) moderationEvidence {
	if e.RuleID == "" && len(assessment.Signals) > 0 {
		e.RuleID = assessment.Signals[0].RuleID
	}
	e.Score = assessment.Score
	e.Disposition = string(assessment.Disposition)
	return e
}

func renderedSensitiveTerms(ev moderationEvidence) string {
	if len(ev.MatchedTerms) == 0 {
		return ""
	}
	terms := make([]string, 0, len(ev.MatchedTerms))
	for _, term := range ev.MatchedTerms {
		term = trimNoticeText(term, 60)
		if term != "" {
			terms = append(terms, term)
		}
	}
	if len(terms) == 0 {
		return ""
	}
	return "命中词：" + strings.Join(terms, "、")
}

// buildModerationNotice renders the public explanation. Sensitive keyword
// matches are inside Telegram's native spoiler entity; the safe source and
// reason remain visible so the group knows why an action occurred.
func buildModerationNotice(title, action, userName, category string, ev moderationEvidence, noBan bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s：%s\n\n", title, action)
	fmt.Fprintf(&b, "用户：%s\n", html.EscapeString(trimNoticeText(userName, 120)))
	if ev.Source != "" {
		fmt.Fprintf(&b, "判定来源：<b>%s</b>\n", html.EscapeString(trimNoticeText(ev.Source, 80)))
	}
	if category == "ad" || category == "porn" {
		fmt.Fprintf(&b, "类别：%s\n", html.EscapeString(moderationCategoryLabel(category)))
	}
	if ev.Score > 0 {
		label := ev.Disposition
		switch ev.Disposition {
		case string(risk.Warn):
			label = "警告"
		case string(risk.Review):
			label = "人工复核"
		case string(risk.Restrict):
			label = "高置信处置"
		}
		fmt.Fprintf(&b, "规则评分：%d / 100（%s）\n", ev.Score, html.EscapeString(label))
	}
	if reason := trimNoticeText(ev.Reason, 180); reason != "" {
		label := "依据"
		if ev.Source == evidenceSourceAI {
			label = "AI 原因"
		}
		fmt.Fprintf(&b, "%s：%s\n", label, html.EscapeString(reason))
	}
	if detail := renderedSensitiveTerms(ev); detail != "" {
		fmt.Fprintf(&b, "\n敏感详情（点击查看）：\n<tg-spoiler>%s</tg-spoiler>\n", html.EscapeString(detail))
	}
	if noBan {
		b.WriteString("\n（本群不执行禁言，仅删除违规内容）")
	} else {
		b.WriteString("\n如有误判，请私聊机器人发送 /start 申请解禁。")
	}
	return b.String()
}

// renderVoteMessageText hides a vote sample when the sample itself contains
// a local prohibited-word hit. The vote card still exposes the sample after
// a deliberate click, preserving the community-review workflow.
func renderVoteMessageText(text string) string {
	escaped := html.EscapeString(trimNoticeText(text, 240))
	if localKeywordMatch(normalizeForDetection(text)) != nil {
		return "<tg-spoiler><code>" + escaped + "</code></tg-spoiler>"
	}
	return "<code>" + escaped + "</code>"
}
