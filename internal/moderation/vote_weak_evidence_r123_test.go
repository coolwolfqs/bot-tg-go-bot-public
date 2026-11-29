package moderation

// R123 方案 A：弱证据不再发起投票 —— 确定性单测（无 sleep）。
// 断言只看同步可见状态：投票状态（VoteCountsForTest / findVoteKeyByMsg）、
// 警告计数（punish.WarnCount）、遥测事件（telemetry 环形缓冲）。

import (
	"testing"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
	"tg-go-bot/internal/risk"
	"tg-go-bot/internal/telemetry"
)

func TestShouldStartVoteEvidenceComposition(t *testing.T) {
	cases := []struct {
		name    string
		signals []risk.Signal
		score   int
		want    bool
	}{
		{"单条弱证据(50)", []risk.Signal{{RuleID: "content.review", Points: 50}}, 50, false},
		{"弱证据+微弱叠加(50<60)", []risk.Signal{{RuleID: "content.review", Points: 40}, {RuleID: "ai.fallback", Points: 10}}, 50, false},
		{"无信号", nil, 50, false},
		{"R126：keyword.ac 70 不再开票", []risk.Signal{{RuleID: "keyword.ac", Points: 70}}, 70, false},
		{"非弱证据 content.probe 85", []risk.Signal{{RuleID: "content.probe", Points: 85}}, 85, true},
		{"弱证据叠加跨档(50+50=100)", []risk.Signal{{RuleID: "content.review", Points: 50}, {RuleID: "ai.classification", Points: 50}}, 100, true},
		{"R126：叠加到 70 仍不开票", []risk.Signal{{RuleID: "content.review", Points: 50}, {RuleID: "keyword.ac", Points: 20}}, 70, false},
		{"keyword.ac 80（R126 门槛）", []risk.Signal{{RuleID: "keyword.ac", Points: 80}}, 80, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldStartVote(tc.signals, tc.score); got != tc.want {
				t.Fatalf("shouldStartVote(%v, %d)=%v want %v", tc.signals, tc.score, got, tc.want)
			}
		})
	}
}

// r123ReviewRequest 构造复核档请求（skipProfileContext 避免网络画像解析）。
func r123ReviewRequest(chatID, userID int64, assessment risk.Assessment) scoredDecisionRequest {
	return scoredDecisionRequest{
		bot: nil, msg: tgbotapiMessageForTest(chatID, 6101), chatID: chatID, userID: userID,
		userName: "弱证据用户", text: "疑似内容", category: "review",
		evidence:           moderationEvidence{Reason: "测试证据", Score: assessment.Score},
		skipProfileContext: true, correlationID: "corr-r123", voteText: "疑似内容",
	}
}

func r123Setup(t *testing.T) (int64, int64) {
	t.Helper()
	beginR121Test(t)
	previous := common.GetConfig()
	common.SetConfig(&common.Config{ManagedGroups: []common.GroupEntry{{ID: -100660101, Name: "R123测试群"}}})
	t.Cleanup(func() { common.SetConfig(previous); telemetry.ResetForTest() })
	telemetry.ResetForTest()
	return int64(-100660101), int64(660101)
}

func r123VoteDecisionEvents(userID int64) int {
	n := 0
	for _, e := range telemetry.Snapshot().Recent {
		if e.Type == "decision" && e.Action == "vote" && e.UserID == userID {
			n++
		}
	}
	return n
}

// 弱证据（score=50 单信号）→ 不创建投票状态、不发投票卡片、走警告路径（计数 +1）。
func TestScoredReviewWeakEvidenceGoesToWarning(t *testing.T) {
	chatID, userID := r123Setup(t)
	_, bot := sharedR121Bot(t)
	assessment := risk.Assessment{
		Score: 50, Disposition: risk.Review,
		Signals: []risk.Signal{{RuleID: "content.review", Points: 50}},
	}
	request := r123ReviewRequest(chatID, userID, assessment)
	request.bot = bot

	executeScoredReview(request, assessment)

	if _, _, open := VoteCountsForTest(chatID, userID); open {
		t.Fatal("弱证据不得创建投票状态")
	}
	if key := findVoteKeyByMsg(chatID, 6101); key != "" {
		t.Fatalf("弱证据不得建立投票消息索引, key=%q", key)
	}
	if got := punish.WarnCount(userID); got != 1 {
		t.Fatalf("弱证据应走删除+警告+计入升级, WarnCount=%d", got)
	}
	if n := r123VoteDecisionEvents(userID); n != 0 {
		t.Fatalf("弱证据不得写 vote 决策事件, got %d", n)
	}
}

// 非弱证据（score=70 keyword.ac）→ 仍创建投票状态并写 vote 决策事件。
func TestScoredReviewStrongEvidenceStillVotes(t *testing.T) {
	chatID, userID := r123Setup(t)
	_, bot := sharedR121Bot(t)
	assessment := risk.Assessment{
		Score: 80, Disposition: risk.Review,
		Signals: []risk.Signal{{RuleID: "keyword.ac", Points: 80}},
	}
	request := r123ReviewRequest(chatID, userID, assessment)
	request.bot = bot

	executeScoredReview(request, assessment)

	if _, _, open := VoteCountsForTest(chatID, userID); !open {
		t.Fatal("非弱证据（score=80）应创建投票状态")
	}
	if n := r123VoteDecisionEvents(userID); n != 1 {
		t.Fatalf("非弱证据应写 1 条 vote 决策事件, got %d", n)
	}
}

// 弱证据 + 高信号叠加跨档 → 按叠加后的处置（投票）。
func TestScoredReviewStackedEvidenceStillVotes(t *testing.T) {
	chatID, userID := r123Setup(t)
	_, bot := sharedR121Bot(t)
	assessment := risk.Assessment{
		Score: 100, Disposition: risk.Restrict,
		Signals: []risk.Signal{
			{RuleID: "content.review", Points: 50},
			{RuleID: "keyword.ac", Points: 50},
		},
	}
	request := r123ReviewRequest(chatID, userID, assessment)
	request.bot = bot

	executeScoredReview(request, assessment)

	if _, _, open := VoteCountsForTest(chatID, userID); !open {
		t.Fatal("叠加跨档（50+50=100）应创建投票状态")
	}
	if got := punish.WarnCount(userID); got != 0 {
		t.Fatalf("叠加跨档不应走警告计数, WarnCount=%d", got)
	}
}
