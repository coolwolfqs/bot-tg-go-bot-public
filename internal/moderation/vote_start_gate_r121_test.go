package moderation

// R121 P2：投票发起点限流（同一目标用户冷却 + 单群突发窗口）——确定性单测。
// 用**注入的时间戳**模拟窗口滑出/冷却过期，不用 sleep。

import (
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
	"tg-go-bot/internal/risk"
)

func TestVoteStartGateBoundaries(t *testing.T) {
	ResetVoteStartStateForTest()
	t.Cleanup(ResetVoteStartStateForTest)
	chat, user := int64(-100990001), int64(990001)
	policy := common.PunishmentSettings{VoteUserCooldownSeconds: 60, VoteGroupBurstLimit: 2, VoteGroupBurstWindowSeconds: 300}

	// 1) 首次允许。
	if ok, reason := voteStartGate(chat, user, policy, "u"); !ok {
		t.Fatalf("首次应允许, got %q", reason)
	}
	// 2) 同 (群,目标用户) 冷却内 → 抑制。
	if ok, reason := voteStartGate(chat, user, policy, "u"); ok {
		t.Fatal("冷却内应抑制")
	} else if !strings.Contains(reason, "冷却") {
		t.Fatalf("抑制原因应含冷却, got %q", reason)
	}
	// 3) 同群不同用户：第 2 张允许（突发上限 2）。
	if ok, reason := voteStartGate(chat, 990002, policy, "u2"); !ok {
		t.Fatalf("同群第 2 张应允许, got %q", reason)
	}
	// 4) 同群第 3 个用户 → 超突发上限。
	if ok, reason := voteStartGate(chat, 990003, policy, "u3"); ok {
		t.Fatal("超突发上限应抑制")
	} else if !strings.Contains(reason, "突发") {
		t.Fatalf("抑制原因应含突发, got %q", reason)
	}
	// 5) 窗口滑出：把该群窗口内时间戳改到窗口外 → 允许（注入时间，不 sleep）。
	voteStartMu.Lock()
	voteStartAtChat[chat] = []int64{time.Now().Unix() - 400, time.Now().Unix() - 350}
	voteStartMu.Unlock()
	if ok, reason := voteStartGate(chat, 990004, policy, "u4"); !ok {
		t.Fatalf("窗口滑出后应允许, got %q", reason)
	}
	// 6) 冷却过期：注入 61 秒前的开票时间 → 允许。
	key := "990005:-100990001"
	voteStartMu.Lock()
	voteStartAtUser[key] = time.Now().Unix() - 61
	voteStartMu.Unlock()
	if ok, reason := voteStartGate(chat, 990005, policy, "u5"); !ok {
		t.Fatalf("冷却过期后应允许, got %q", reason)
	}

	// 7) 0/负值 = 关闭限流（配置未启用时不得误抑制）。
	ResetVoteStartStateForTest()
	disabled := common.PunishmentSettings{VoteUserCooldownSeconds: 0, VoteGroupBurstLimit: 0, VoteGroupBurstWindowSeconds: 0}
	for i := 0; i < 3; i++ {
		if ok, reason := voteStartGate(chat, user, disabled, "u"); !ok {
			t.Fatalf("0 值应关闭限流（第 %d 次）, got %q", i+1, reason)
		}
	}
	negative := common.PunishmentSettings{VoteUserCooldownSeconds: -5, VoteGroupBurstLimit: -1, VoteGroupBurstWindowSeconds: -10}
	if ok, reason := voteStartGate(chat, user, negative, "u"); !ok {
		t.Fatalf("负值应关闭限流, got %q", reason)
	}
}

// 被抑制时不得静默丢弃：executeScoredReview 走复核档的非投票路径（删除+警告+计入升级）。
// 断言只用**同步可见**的状态（不依赖队列投递/mock，避免被其它用例的迟到任务干扰）：
//  1. 没有创建投票状态（未发起投票卡片）；
//  2. 警告计数 +1（走的是 executeScoredWarning 的"删除+警告+计入升级"路径）。
func TestScoredReviewSuppressedStartsNoVoteButStillHandles(t *testing.T) {
	beginR121Test(t)
	_, bot := sharedR121Bot(t)
	previous := common.GetConfig()
	common.SetConfig(&common.Config{ManagedGroups: []common.GroupEntry{{ID: -100990002, Name: "限流测试群"}}})
	t.Cleanup(func() { common.SetConfig(previous) })

	chatID, userID := int64(-100990002), int64(990010)
	// 把该群的突发窗口塞满 → 本次开票必被抑制。
	policy := common.GetEffectivePolicy(chatID).Punishment
	voteStartMu.Lock()
	now := time.Now().Unix()
	for i := 0; i < maxInt(policy.VoteGroupBurstLimit, 1); i++ {
		voteStartAtChat[chatID] = append(voteStartAtChat[chatID], now)
	}
	voteStartMu.Unlock()

	request := scoredDecisionRequest{
		bot: bot, msg: tgbotapiMessageForTest(chatID, 7001), chatID: chatID, userID: userID, userName: "限流用户",
		text: "兼职刷单 日结 一单一结", category: "ad",
		evidence:           moderationEvidence{Reason: "测试证据", Score: 50},
		skipProfileContext: true, correlationID: "corr-r121-p2", voteText: "兼职刷单 日结",
	}
	// R123（门槛 60）/R126（门槛 80）起低分证据不再进入投票流程；本用例必须用**非弱证据**
	// （score=80 keyword.ac），否则会被弱证据分支短路、测不到 R121 P2 的突发上限。
	executeScoredReview(request, risk.Assessment{
		Score: 80, Disposition: risk.Review,
		Signals: []risk.Signal{{RuleID: "keyword.ac", Points: 80}},
	})

	// 1) 未发起投票：既没有投票状态，也没有消息索引。
	if _, _, open := VoteCountsForTest(chatID, userID); open {
		t.Fatal("被限流时不应创建投票状态（不得发起投票卡片）")
	}
	if findVoteKeyByMsg(chatID, 7001) != "" {
		t.Fatal("被限流时不应建立投票消息索引")
	}
	// 2) 仍走复核档非投票路径：警告计数 +1（删除+警告+计入升级）。
	if got := punish.WarnCount(userID); got != 1 {
		t.Fatalf("被抑制时应走复核档警告路径并计入升级计数, WarnCount=%d", got)
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func tgbotapiMessageForTest(chatID int64, msgID int) *tgbotapi.Message {
	return &tgbotapi.Message{MessageID: msgID, Chat: &tgbotapi.Chat{ID: chatID, Type: "supergroup"}, From: &tgbotapi.User{ID: 1}}
}
