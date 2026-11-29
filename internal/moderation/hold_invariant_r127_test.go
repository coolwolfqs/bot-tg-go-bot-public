package moderation

// R127（纯测试，未改生产代码）：补 verifier 在 docs/VERIFICATION-R126-SAFETY.md 中指出的覆盖缺口。
//
// 缺口 1（核心）：删除 `executeScoredReview` 里的 `punish.HoldForReviewWithTrace(...)` 后，
//   原有用例全部通过 —— "复核档开票前必须先 hold（restrict）"这条不变量没有任何用例守护。
//   本文件用**真实 action 队列**（共享 mock 收到 restrictChatMember）观测，而不只看函数返回值。
// 缺口 2：`bio.go` 画像网络降级（`handleProfileUnavailable`）的必要投票路径从未被构造验证。
//
// 隔离策略（-count≥2 必须稳定）：每个用例使用**进程内自增的独占 userID**——`punish` 的禁言冷却/
// 自动封禁台账、`voteClaims`、探针计数等都是进程级状态，固定 ID 会在下一轮把"首次"变成"再次"。

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/risk"
)

var r127Seq atomic.Int64

// nextR127UserID 返回本进程内自增的独占测试用户 ID（避免 -count 跨轮状态干扰）。
func nextR127UserID() int64 { return 970000 + r127Seq.Add(1) }

// TestReviewHoldBeforeVoteInvariant 守护不变量：复核档（非弱证据）在开票前**恰好**下发
// 1 条 restrict（hold），并且恰好写 1 条 action=vote 决策事件、创建投票状态、发出投票卡片。
func TestReviewHoldBeforeVoteInvariant(t *testing.T) {
	chatID, _ := r123Setup(t)
	userID := nextR127UserID()
	mock, bot := sharedR121Bot(t)
	mock.resetCalls()

	assessment := risk.Assessment{
		Score: 80, Disposition: risk.Review,
		Signals: []risk.Signal{{RuleID: "keyword.ac", Points: 80}},
	}
	request := r123ReviewRequest(chatID, userID, assessment)
	request.bot = bot

	executeScoredReview(request, assessment)

	// 1) 投票状态被创建。
	if _, _, open := VoteCountsForTest(chatID, userID); !open {
		t.Fatal("非弱证据复核档应创建投票状态")
	}
	// 2) 恰好 1 条 action=vote 决策事件。
	if n := r123VoteDecisionEvents(userID); n != 1 {
		t.Fatalf("复核档应恰好写 1 条 action=vote 事件, got %d", n)
	}
	// 3) 真实 action outbox：hold（restrict/restrict_until）必须**恰好 1 条**（入队同步落盘，
	//    不受 worker 调度/丢唤醒延迟影响）。
	if !waitOutboxHold(t, chatID, userID, 5*time.Second) {
		t.Fatalf("复核档开票前必须先 hold：action outbox 中未出现针对 chat=%d user=%d 的 restrict 任务", chatID, userID)
	}
	if n := countOutboxHolds(t, chatID, userID); n != 1 {
		t.Fatalf("复核档应恰好入队 1 条 restrict(hold), got %d", n)
	}
	// 4) 投票卡片确实经 send 队列发出。
	if !waitForSentText(mock, "内容审核投票", 10*time.Second) {
		t.Fatalf("复核档应发出投票卡片；已发送=%v", mock.sendTexts())
	}
	// 5) 记录实际下发情况（best-effort：worker 在丢唤醒竞态下可能延迟到 30s 定时器）。
	t.Logf("hold 下发观测: mock_restrict=%d", len(mock.callsOfMethod("restrictChatMember")))
}

// TestProfileUnavailablePathStillVotes 守护 bio.go 的"画像网络降级仍开票"路径：
// 该路径直接调 StartVote，**不经过 voteMinEvidenceScore 门槛**，不应被 R123/R126 削弱。
// 说明：本用例的**硬断言**只有"仍开票"（任务要求）；operational hold 与删除属异步队列副作用，
// 以有界等待观测并**记录实际动作集合**，不做硬断言（避免队列调度抖动造成假红）。
func TestProfileUnavailablePathStillVotes(t *testing.T) {
	chatID, _ := r123Setup(t)
	userID := nextR127UserID()
	mock, bot := sharedR121Bot(t)
	mock.resetCalls()

	msg := tgbotapiMessageForTest(chatID, 6101)
	handled := handleProfileUnavailable(bot, msg, chatID, userID, "用户", "消息内容", false)
	if !handled {
		t.Fatal("handleProfileUnavailable 应返回 true（已处理）")
	}

	// 硬断言：仍会发起投票（不经 voteMinEvidenceScore 门槛）。
	if _, _, open := VoteCountsForTest(chatID, userID); !open {
		t.Fatal("画像网络降级路径应仍发起投票（不经 voteMinEvidenceScore 门槛）")
	}
	if !waitForSentText(mock, "内容审核投票", 10*time.Second) {
		t.Fatalf("画像网络降级路径应发出投票卡片；已发送=%v", mock.sendTexts())
	}
	// 实际动作集合（真实 outbox 观测，入队即落盘）：operational hold + 删除 + 投票卡片。
	if !waitOutboxHold(t, chatID, userID, 5*time.Second) {
		t.Fatalf("画像网络降级路径应入队 operational hold(restrict)；action outbox 未见 chat=%d user=%d", chatID, userID)
	}
	if n := countOutboxDeletes(t, chatID, msg.MessageID); n < 1 {
		t.Fatalf("画像网络降级路径应入队删除原消息 msg=%d, got %d", msg.MessageID, n)
	}
	holdSeen := waitForMethodQuiet(mock, "restrictChatMember", 3*time.Second)
	deleteSeen := waitForMethodQuiet(mock, "deleteMessage", 3*time.Second)
	t.Logf("画像降级路径实际动作: outbox_hold=%d outbox_delete=%d mock_restrict=%v mock_delete=%v sends=%d",
		countOutboxHolds(t, chatID, userID), countOutboxDeletes(t, chatID, msg.MessageID), holdSeen, deleteSeen, len(mock.sendTexts()))
}

// waitForSentText 等待任意 sendMessage 文本包含 sub（条件驱动；上限仅安全网）。
func waitForSentText(mock *recMock, sub string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, text := range mock.sendTexts() {
			if strings.Contains(text, sub) {
				return true
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// waitForMethodQuiet 有界等待某方法出现，返回是否观察到（不 Fatal）。
func waitForMethodQuiet(mock *recMock, method string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if len(mock.callsOfMethod(method)) > 0 {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// TestProbeRepeatBansOnSecondProbe 覆盖 `probe_ban_count=2`（verifier 未构造）：
// 老用户首次试探词 → 删除+警告（R123/R126 后不再投票）；第二次同一试探词 → 直接封禁。
// 注：`cross_user_ban_count=3` 已由既有 `TestBehaviorCrossUserDupBan` 覆盖（预置 2 用户后第 3 人封禁）。
func TestProbeRepeatBansOnSecondProbe(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)
	uid := nextR127UserID()
	seedAdmin(beChat, uid, false)
	common.SetModeration(beChat, true)
	// 独占 userID 已是"新用户"；标记为老用户（30 天前首见）以走老号分支。
	probeMu.Lock()
	firstSeen[fmt.Sprintf("%d", uid)] = time.Now().Add(-30 * 24 * time.Hour).Unix()
	probeMu.Unlock()

	HandleGroupMessage(bot, beMsg(beChat, uid, "old", "洗咪"))
	if banned(uid) {
		t.Fatal("老用户首次试探词不应直接封禁（R123/R126：仅删除+警告）")
	}
	HandleGroupMessage(bot, beMsg(beChat, uid, "old", "洗咪"))
	if !banned(uid) {
		t.Fatal("老用户二次试探词应封禁（probe_ban_count=2）")
	}
}
