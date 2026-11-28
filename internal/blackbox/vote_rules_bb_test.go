package blackbox

import (
	"testing"
	"time"
)

// Black-box coverage for human vote scope. A vote decides the current event;
// later messages must be assessed again using their own text/profile/history.

// T1 R48 四级升级：新号 + 仅简介信号（B20-34）→ 直封，不再发起投票
func TestBBR48Tier4DirectBan(t *testing.T) {
	h := newHarness(t)
	uid := int64(9101) // 新号（首条消息时首次见到）
	// 简介「私聊 @xx」= 私聊15 + @10 = 25 → B20-34 仅简介引流档（uScore=0）
	h.mock.setBio(uid, "私聊 @xx")
	h.sendGroup(h.chat, uid, "新人", "无定不催")

	if !h.waitFor("四级直封", 3*time.Second, func() bool {
		return h.mock.called("restrictChatMember") && h.mock.called("banChatMember")
	}) {
		t.Fatal("新号+仅简介信号(B20-34) 应直封（R50 升级，原投票）")
	}
	for _, c := range h.mock.callsOf("sendMessage") {
		if contains(c.Params["text"], "内容审核投票") {
			t.Fatal("R50 后四级简介引流不应再发起投票")
		}
	}
}

// T2 同一账号后续消息不得仅因此前的人工作出垃圾裁决而直接封禁
func TestBBVoteSpamDoesNotBecomeAccountRule(t *testing.T) {
	h := newHarness(t)
	uid := int64(3006) // 老用户（预置 30 天前首次见到，独立于既有测试用号）
	h.sendGroup(h.chat, uid, "老号", voteTriggerText)
	if !h.waitFor("投票发起", 3*time.Second, func() bool { return h.voteMsgID() > 0 }) {
		t.Fatal("老号首次试探应发起投票")
	}
	vid := h.voteMsgID()
	h.resetCalls()
	h.mock.setMember(h.chat, adminU, "administrator")
	h.clickVote(adminU, "vote_spam", vid, h.chat)
	if !h.waitFor("管理员封禁", 3*time.Second, func() bool { return h.mock.called("banChatMember") }) {
		t.Fatal("管理员一票应封禁")
	}

	// 同账号发送正常问候；此前针对另一条消息的投票不得直接封禁账号。
	h.resetCalls()
	h.sendGroup(h.chat, uid, "老号", "你好呀")
	h.settle(t)
	if h.calledInChat("restrictChatMember", h.chat) || h.calledInChat("banChatMember", h.chat) || h.calledInChat("deleteMessage", h.chat) {
		t.Fatal("针对先前消息的人工投票不得直接处罚该账号的正常问候")
	}
}

// T3 同样文本由另一账号发送时，重新进入多信号审核，不命中投票硬规则
func TestBBVoteSpamDoesNotBecomeTextRule(t *testing.T) {
	h := newHarness(t)
	uidA := int64(3007)
	h.mock.setBio(uidA, "TG号 加V")
	// R123：弱证据（bio/repeat 50 档）不再开票；本用例改用非弱证据（keyword.ac 80）触发，
	// 仍保留"账号资料 + 情景"的投票语义。
	h.sendGroup(h.chat, uidA, "老号A", voteTriggerText)
	if !h.waitFor("投票发起", 3*time.Second, func() bool { return h.voteMsgID() > 0 }) {
		t.Fatal("老号首次试探应发起投票")
	}
	vid := h.voteMsgID()
	h.resetCalls()
	// 群友 3 票判垃圾；该消息的投票由当前账号资料与情景共同触发。
	for i := 0; i < 3; i++ {
		h.clickVote(int64(62000+i), "vote_spam", vid, h.chat)
	}
	if !h.waitFor("群友封禁", 3*time.Second, func() bool { return h.mock.called("banChatMember") }) {
		t.Fatal("3 票垃圾应封禁")
	}

	// 新账号发送相同文字，仍需依据当前消息与账号情景判断。
	h.resetCalls()
	h.sendGroup(h.chat, 3008, "老号B", voteTriggerText)
	h.settle(t)
	if h.calledInChat("banChatMember", h.chat) {
		t.Fatal("另一账号发送相同的正常问候，不得因先前情景投票而被封禁")
	}
	if h.voteMsgID() == 0 {
		t.Fatal("相同文案应重新经过多信号审核；预期群内重复信号触发新的投票，而非直接套用旧投票")
	}
	if h.calledInChat("banChatMember", h.chat) {
		t.Fatal("新账号不得仅因其他账号的投票结论而被封禁")
	}
}

// T4 正常投票只解除当前事件的限制，不形成后续文本级放行规则
func TestBBVoteCleanDoesNotBecomeTextAllowRule(t *testing.T) {
	h := newHarness(t)
	uid := int64(3009)
	h.sendGroup(h.chat, uid, "老号", voteTriggerText)
	if !h.waitFor("投票发起", 3*time.Second, func() bool { return h.voteMsgID() > 0 }) {
		t.Fatal("老号首次试探应发起投票")
	}
	vid := h.voteMsgID()
	h.resetCalls()
	for i := 0; i < 3; i++ {
		h.clickVote(int64(61000+i), "vote_clean", vid, h.chat)
	}
	if !h.waitFor("投票解禁", 3*time.Second, func() bool {
		return h.mock.called("unbanChatMember") || h.mock.called("setChatPermissions") || h.mock.called("restrictChatMember")
	}) {
		t.Fatal("3 票正常应解除禁言")
	}

	// 新账号复用同一文字，应重新审核，不得因旧投票正常而跳过规则。
	h.resetCalls()
	h.sendGroup(h.chat, 3010, "新账号", "洗饯")
	if !h.waitFor("同文案独立审核", 3*time.Second, func() bool {
		return h.voteMsgID() > 0 || h.mock.called("restrictChatMember") || h.mock.called("banChatMember")
	}) {
		t.Fatal("正常投票不得建立文本级放行规则，新账号消息应进入独立情景审核")
	}
}
