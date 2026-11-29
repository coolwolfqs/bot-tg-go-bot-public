package moderation

import "testing"

func TestModerationHelpQueryAvoidsAppealFalsePositive(t *testing.T) {
	positives := []string{"怎么解封", "北京申请解封", "如何解除禁言", "在哪里申诉", "解禁"}
	for _, text := range positives {
		if !isModerationHelpQuery(text) {
			t.Errorf("帮助问句应放行: %q", text)
		}
	}
	negatives := []string{"解封技术代办加我", "今天北京天气不错", "上门服务私聊", "封"}
	for _, text := range negatives {
		if isModerationHelpQuery(text) {
			t.Errorf("非帮助问句不应命中: %q", text)
		}
	}
}

func TestAIFailureNeverBecomesNormal(t *testing.T) {
	result := aiFallback(nil, "普通但需要AI判断的消息", false)
	if result == nil || result.Category == "normal" || !IsUncertain(result) {
		t.Fatalf("AI失败必须进入人工复核，got=%+v", result)
	}
}

func TestLearningProposalRequiresRepeatedSpamAndNoNormalConflict(t *testing.T) {
	events := []LearningEvent{
		{Text: "兼职返利加我", Verdict: "spam"},
		{Text: "高薪返利加我", Verdict: "spam"},
		{Text: "返利活动是骗局吗", Verdict: "normal"},
	}
	proposals := []LearningProposal{
		{Pattern: "加我", Category: "ad", Confidence: .8},
		{Pattern: "返利", Category: "ad", Confidence: .9},
		{Pattern: "兼职返利", Category: "ad", Confidence: .9},
	}
	got := validateLearningProposals(events, proposals)
	if len(got) != 1 || got[0].Pattern != "加我" || got[0].Evidence != 2 || got[0].Status != "pending_changeset" {
		t.Fatalf("仅重复垃圾且零正常冲突的模式可形成候选, got=%+v", got)
	}
}

func TestBayesLearningGeneralizesSharedSpamPattern(t *testing.T) {
	classifier := &BayesClassifier{}
	for _, sample := range []string{"兼职返利加我", "高薪返利加我", "日结返利加我", "返利渠道私聊"} {
		classifier.TrainSpam(sample)
	}
	for _, sample := range []string{"返利活动是骗局吗", "大家讨论返利风险", "今天一起吃饭", "周末天气不错"} {
		classifier.TrainHam(sample)
	}
	for _, sample := range []string{"学生返利加我", "稳定返利加我", "返利渠道联系我"} {
		score, evidence := classifier.Evaluate(sample)
		t.Logf("generalization sample=%q score=%.3f evidence=%d", sample, score, evidence)
		if score <= 0 || evidence < bayesMinEvidence {
			t.Fatalf("人工垃圾样本应能识别共享结构变体: %q score=%.3f evidence=%d", sample, score, evidence)
		}
	}
	for _, sample := range []string{"返利活动是骗局吗", "大家讨论返利风险", "返利是否安全"} {
		score, evidence := classifier.Evaluate(sample)
		if evidence >= bayesMinEvidence {
			t.Fatalf("正常语境不得因未观察过的新特征累积垃圾证据: %q score=%.3f evidence=%d", sample, score, evidence)
		}
	}
}
