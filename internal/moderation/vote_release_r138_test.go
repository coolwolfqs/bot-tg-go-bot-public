package moderation

// R138：零票/偏正常的投票超时 = 没有任何违规证据，必须释放开票时的临时禁言。
// 生产事故：网络降级（profile_unavailable）或复核档 hold + 投票超时零票后，
// 用户被永久禁言（实测 status=restricted, can_send=false, until=0）。

import (
	"os"
	"testing"
)

// countOutboxUnrestricts 统计 action outbox 中针对 (chatID,userID) 的解除禁言任务。
func countOutboxUnrestricts(t *testing.T, chatID, userID int64) int {
	t.Helper()
	n := 0
	seen := map[string]bool{}
	for _, task := range outboxTasks(t, os.Getenv("ACTION_OUTBOX_PATH")) {
		typ, _ := task["type"].(string)
		if typ != "unrestrict" {
			continue
		}
		if int64(numField(task["chat_id"])) != chatID || int64(numField(task["user_id"])) != userID {
			continue
		}
		key, _ := task["key"].(string)
		if key == "" || !seen[key] {
			seen[key] = true
			n++
		}
	}
	return n
}

func TestVoteTimeoutReleasesHoldWithoutEvidence(t *testing.T) {
	beginR121Test(t)
	_, bot := sharedR121Bot(t)
	chatID, userID := int64(-100881001), int64(881001)
	resolveExpiredVote(bot, chatID, userID, "零票用户", 7201, 0, 0, testActionTrace(), "vote_timeout")
	if got := countOutboxUnrestricts(t, chatID, userID); got == 0 {
		t.Fatal("零票超时应释放临时禁言（action outbox 未出现 unrestrict）")
	}
}

func TestVoteTimeoutMostlyCleanReleasesHold(t *testing.T) {
	beginR121Test(t)
	_, bot := sharedR121Bot(t)
	chatID, userID := int64(-100881002), int64(881002)
	resolveExpiredVote(bot, chatID, userID, "偏正常用户", 7202, 0, 2, testActionTrace(), "vote_timeout")
	if got := countOutboxUnrestricts(t, chatID, userID); got == 0 {
		t.Fatal("偏正常超时应释放临时禁言（action outbox 未出现 unrestrict）")
	}
}

func TestVoteTimeoutMostlySpamDoesNotRelease(t *testing.T) {
	beginR121Test(t)
	_, bot := sharedR121Bot(t)
	chatID, userID := int64(-100881003), int64(881003)
	resolveExpiredVote(bot, chatID, userID, "偏垃圾用户", 7203, 2, 0, testActionTrace(), "vote_timeout")
	if got := countOutboxUnrestricts(t, chatID, userID); got != 0 {
		t.Fatalf("偏 spam 有证据，不应释放禁言（unrestrict=%d）", got)
	}
}
