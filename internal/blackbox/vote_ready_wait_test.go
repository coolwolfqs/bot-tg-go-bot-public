package blackbox

// R119：确定性证明 blackbox 夹具 `clickVote` **先等** `VoteReadyForTest`。
//
// 手法（全程无 sleep、无负载依赖）：
//  1. 开启 mock 的"投票卡片闸门"——卡片 sendMessage 的响应被 channel 阻塞，
//     此时调用已被记录（voteMsgID 可读）但业务侧尚未回填 MessageID/voteMsgIndex；
//  2. 在后台 goroutine 里执行 clickVote，并用注入式观察点断言它进入了"等就绪"；
//  3. 断言此刻**没有**任何回调应答（说明点击确实没有提前发出）；
//  4. 放行闸门 → 观察点报告"ready" → 管理员一票定案真正生效（ban）。
//
// 负向对照：把 clickVote 里的"等 VoteReadyForTest"去掉后，本用例会在步骤 2
// 确定性失败（观察点永不触发），并且点击会被判"该投票已过期"→ 不会封禁。

import (
	"testing"
	"time"
)

func TestBBVoteClickWaitsForRegistration(t *testing.T) {
	h := newHarness(t)
	h.mock.setMember(h.chat, adminU, "administrator")

	started, release := h.mock.gateVoteSend()
	defer release()

	entered := make(chan struct{}, 1)
	ready := make(chan struct{}, 1)
	SetVoteReadyWaitObserverForTest(func(phase string) {
		switch phase {
		case "enter":
			select {
			case entered <- struct{}{}:
			default:
			}
		case "ready":
			select {
			case ready <- struct{}{}:
			default:
			}
		}
	})
	t.Cleanup(func() { SetVoteReadyWaitObserverForTest(nil) })

	// 触发投票：目标必须是"老号"（否则新号试探会直封而不发起投票）。
	h.makeEligibleVoter(39001)
	// 卡片发送在 mock 侧被闸门阻塞（未回填）。
	h.sendGroup(h.chat, 39001, "老号", voteTriggerText)
	select {
	case <-started:
	case <-time.After(5 * time.Second): // 安全网（同步靠 channel，不靠这个时长）
		t.Fatal("投票卡片发送未开始（夹具失效）")
	}
	if !h.waitFor("投票卡片已记录", 3*time.Second, func() bool { return h.voteMsgID() > 0 }) {
		t.Fatal("mock 未记录投票卡片调用")
	}
	vid := h.voteMsgID()

	clickDone := make(chan struct{})
	go func() {
		defer close(clickDone)
		h.clickVote(adminU, "vote_spam", vid, h.chat)
	}()

	// 步骤 2：clickVote 必须进入"等就绪"（负向对照下这里会超时失败）。
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("clickVote 未在回填前等待就绪（夹具缺少 VoteReadyForTest 等待）")
	}
	// 步骤 3：回填前不应有任何回调应答（点击尚未真正发出）。
	if n := len(h.mock.callsOf("answerCallbackQuery")); n != 0 {
		t.Fatalf("回填前不应发出回调应答, got %d", n)
	}

	// 步骤 4：放行卡片响应 → 回填 → clickVote 放行点击 → 管理员一票定案。
	release()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("未观察到 clickVote 的就绪放行")
	}
	select {
	case <-clickDone:
	case <-time.After(5 * time.Second):
		t.Fatal("clickVote 未在放行后完成")
	}
	if !h.waitFor("管理员一票封禁", 5*time.Second, func() bool { return h.mock.called("banChatMember") }) {
		t.Fatal("回填后的管理员点击应生效（若点击被误判过期则不会封禁）")
	}
}
