package moderation

// R126：投票门槛 60 → 80（用户批准）。70–79 档不再开票、降级为删除+警告。
// 判定仍只看「最终评分 + 信号构成」，不硬编码规则名。

import (
	"testing"

	"tg-go-bot/internal/punish"
	"tg-go-bot/internal/risk"
)

// warnCountForTest 返回警告计数（R126 用例断言"走警告路径"）。
func warnCountForTest(userID int64) int { return punish.WarnCount(userID) }

// 70/75/78 不开票；79 vs 80 边界；80/85 仍开票；叠加跨档。
func TestShouldStartVoteThresholdR126(t *testing.T) {
	cases := []struct {
		name    string
		signals []risk.Signal
		score   int
		want    bool
	}{
		{"70 不开票", []risk.Signal{{RuleID: "keyword.ac", Points: 70}}, 70, false},
		{"75 不开票", []risk.Signal{{RuleID: "keyword.ac", Points: 75}}, 75, false},
		{"78 不开票", []risk.Signal{{RuleID: "keyword.ac", Points: 78}}, 78, false},
		{"79 不开票（边界下侧）", []risk.Signal{{RuleID: "keyword.ac", Points: 79}}, 79, false},
		{"80 仍开票（边界上侧）", []risk.Signal{{RuleID: "keyword.ac", Points: 80}}, 80, true},
		{"85 仍开票", []risk.Signal{{RuleID: "content.probe", Points: 85}}, 85, true},
		{"叠加到 80 开票", []risk.Signal{{RuleID: "content.review", Points: 50}, {RuleID: "keyword.ac", Points: 30}}, 80, true},
		{"叠加到 79 不开票", []risk.Signal{{RuleID: "content.review", Points: 50}, {RuleID: "keyword.ac", Points: 29}}, 79, false},
		{"弱证据 50 不开票", []risk.Signal{{RuleID: "content.review", Points: 50}}, 50, false},
		{"无信号不开票", nil, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldStartVote(tc.signals, tc.score); got != tc.want {
				t.Fatalf("shouldStartVote(%v, %d)=%v want %v", tc.signals, tc.score, got, tc.want)
			}
		})
	}
	if voteMinEvidenceScore != 80 {
		t.Fatalf("voteMinEvidenceScore=%d want 80", voteMinEvidenceScore)
	}
}

// 复核档 70/75/78 → 不开票、走警告（删除+警告+计入升级）；80 → 仍开票。
func TestScoredReviewMidConfidenceBandR126(t *testing.T) {
	for _, score := range []int{70, 75, 78} {
		chatID, userID := r123Setup(t)
		_, bot := sharedR121Bot(t)
		assessment := risk.Assessment{
			Score: score, Disposition: risk.Review,
			Signals: []risk.Signal{{RuleID: "keyword.ac", Points: score}},
		}
		request := r123ReviewRequest(chatID, userID, assessment)
		request.bot = bot

		executeScoredReview(request, assessment)

		if _, _, open := VoteCountsForTest(chatID, userID); open {
			t.Fatalf("R126：score=%d 不应开票", score)
		}
		if n := r123VoteDecisionEvents(userID); n != 0 {
			t.Fatalf("R126：score=%d 不应写 vote 决策事件, got %d", score, n)
		}
		if got := warnCountForTest(userID); got != 1 {
			t.Fatalf("R126：score=%d 应走删除+警告+计入升级, WarnCount=%d", score, got)
		}
	}
}

// score=80 → 仍开票（门槛上侧边界）。
func TestScoredReviewAt80StillVotes(t *testing.T) {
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
		t.Fatal("R126：score=80 应仍开票")
	}
	if n := r123VoteDecisionEvents(userID); n != 1 {
		t.Fatalf("R126：score=80 应写 1 条 vote 决策事件, got %d", n)
	}
}

// 直接处置路径不变：85 仍映射 Restrict（不经过 review 分支），且若进入 review 仍应开票。
func TestDirectDispositionUnchangedAt85(t *testing.T) {
	if got := risk.DefaultPolicy().DispositionFor(85); got != risk.Restrict {
		t.Fatalf("85 分应映射 Restrict（直接处置），got %v", got)
	}
	if got := risk.DefaultPolicy().DispositionFor(79); got != risk.Review {
		t.Fatalf("79 分应映射 Review，got %v", got)
	}
	if !shouldStartVote([]risk.Signal{{RuleID: "content.probe", Points: 85}}, 85) {
		t.Fatal("85 分信号若进入复核档仍应开票")
	}
}
