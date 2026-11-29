package admission

// R142：验证超时标记 → 私聊自助解封的查询能力。

import (
	"testing"
	"time"
)

func TestMarkChallengeTimedOutAndRelease(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	const user, chat = int64(990001), int64(-100990001)
	expires := time.Now().Add(20 * time.Minute)
	if BeginPendingWithQuestion(user, chat, expires, 3, 4, 7, "超时用户") {
		t.Fatal("首次 BeginPending 不应返回已认证")
	}
	if IsTimedOutForGroup(user, chat) {
		t.Fatal("未超时前不应标记为超时")
	}
	if !EndChallenge(user, chat) {
		t.Fatal("EndChallenge 应成功")
	}
	if !MarkChallengeTimedOut(user, chat) {
		t.Fatal("MarkChallengeTimedOut 应成功")
	}
	if !IsTimedOutForGroup(user, chat) {
		t.Fatal("超时后应可查询到标记")
	}
	// 私聊解封成功后清除待审核状态 → 标记随之消失（不再豁免下次）
	if !ReleaseByAppeal(user, chat) {
		t.Fatal("ReleaseByAppeal 应成功")
	}
	if IsTimedOutForGroup(user, chat) {
		t.Fatal("解封后不应再被视为验证超时")
	}
}
