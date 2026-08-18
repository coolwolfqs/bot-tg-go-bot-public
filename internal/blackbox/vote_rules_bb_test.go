package blackbox

import (
	"testing"
	"time"
)

// ═══ R50 减少投票 + 投票裁决回灌规则（08-09 用户指令） ═══
//
// 背景（日志实锤）：08-08 以来投票结果 100% 封禁（管理员 13 连击垃圾、
// 0 正常、0 超时）——「投票那些基本上都是要封禁的」。
// 改动：①R48 四级简介引流档（bScore≥20）从投票升级为直封；
//       ②投票判垃圾后，文案/账号沉淀为持久化规则，同文案/同账号后续直接封禁不再投票；
//       ③投票判正常后，文案入正常规则，同文案后续直接放行。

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

// T2 裁决回灌·账号：老号试探 → 投票 → 管理员判垃圾封禁
// → 同账号后续任意消息直接封禁，不再发起第二次投票
func TestBBVoteSpamFeedbackAccount(t *testing.T) {
	h := newHarness(t)
	uid := int64(3006) // 老用户（预置 30 天前首次见到，独立于既有测试用号）
	h.sendGroup(h.chat, uid, "老号", "洗咪")
	if !h.waitFor("投票发起", 3*time.Second, func() bool { return h.voteMsgID() > 0 }) {
		t.Fatal("老号首次试探应发起投票")
	}
	vid := h.voteMsgID()
	h.resetCalls()
	h.mock.setMember(h.chat, adminU, "administrator")
	h.clickCallback(adminU, "vote_spam", vid, h.chat)
	if !h.waitFor("管理员封禁", 3*time.Second, func() bool { return h.mock.called("banChatMember") }) {
		t.Fatal("管理员一票应封禁")
	}

	// 同账号发任何新文案（内容无害）→ 直接封禁，不再投票
	h.resetCalls()
	h.sendGroup(h.chat, uid, "老号", "你好呀")
	if !h.waitFor("裁决账号直封", 3*time.Second, func() bool {
		return h.mock.called("restrictChatMember") && h.mock.called("banChatMember")
	}) {
		t.Fatal("投票确认垃圾的账号，后续消息应直接封禁（裁决回灌）")
	}
	for _, c := range h.mock.callsOf("sendMessage") {
		if contains(c.Params["text"], "内容审核投票") {
			t.Fatal("确认垃圾账号不应再次发起投票")
		}
	}
}

// T3 裁决回灌·文案：老号试探 → 投票 → 管理员判垃圾封禁
// → 换一个账号发同文案 → 直接封禁，不再投票（轮换账号复用同文案被直封）
func TestBBVoteSpamFeedbackText(t *testing.T) {
	h := newHarness(t)
	uidA := int64(3007)
	h.sendGroup(h.chat, uidA, "老号A", "好做")
	if !h.waitFor("投票发起", 3*time.Second, func() bool { return h.voteMsgID() > 0 }) {
		t.Fatal("老号首次试探应发起投票")
	}
	vid := h.voteMsgID()
	h.resetCalls()
	// 群友 3 票判垃圾（不走管理员一票——验证的是社区裁决的文案回灌规则 isVoteSpamWord）
	for i := 0; i < 3; i++ {
		h.clickCallback(int64(62000+i), "vote_spam", vid, h.chat)
	}
	if !h.waitFor("群友封禁", 3*time.Second, func() bool { return h.mock.called("banChatMember") }) {
		t.Fatal("3 票垃圾应封禁")
	}

	// 换一个老账号发同文案 → 直接封禁，不再投票
	h.resetCalls()
	h.sendGroup(h.chat, 3008, "老号B", "好做")
	if !h.waitFor("裁决文案直封", 3*time.Second, func() bool {
		return h.mock.called("restrictChatMember") && h.mock.called("banChatMember")
	}) {
		t.Fatal("投票确认垃圾的文案，换账号复用应直接封禁（裁决回灌）")
	}
	for _, c := range h.mock.callsOf("sendMessage") {
		if contains(c.Params["text"], "内容审核投票") {
			t.Fatal("确认垃圾文案不应再次发起投票")
		}
	}
}

// T4 裁决回灌·正常：老号试探 → 群友 3 票判正常 → 解除禁言
// → 同账号同文案再次发送 → 直接放行，不再投票不再打扰
func TestBBVoteCleanFeedback(t *testing.T) {
	h := newHarness(t)
	uid := int64(3009)
	h.sendGroup(h.chat, uid, "老号", "洗饯")
	if !h.waitFor("投票发起", 3*time.Second, func() bool { return h.voteMsgID() > 0 }) {
		t.Fatal("老号首次试探应发起投票")
	}
	vid := h.voteMsgID()
	h.resetCalls()
	for i := 0; i < 3; i++ {
		h.clickCallback(int64(61000+i), "vote_clean", vid, h.chat)
	}
	if !h.waitFor("投票解禁", 3*time.Second, func() bool {
		return h.mock.called("unbanChatMember") || h.mock.called("setChatPermissions") || h.mock.called("restrictChatMember")
	}) {
		t.Fatal("3 票正常应解除禁言")
	}

	// 同账号再发同文案 → 裁决正常规则放行（零处置，不重复投票）
	h.resetCalls()
	h.sendGroup(h.chat, uid, "老号", "洗饯")
	time.Sleep(500 * time.Millisecond)
	if h.mock.called("restrictChatMember") || h.mock.called("banChatMember") || h.mock.called("deleteMessage") {
		t.Fatal("投票判正常的文案，后续发送应直接放行（裁决回灌）")
	}
	for _, c := range h.mock.callsOf("sendMessage") {
		if contains(c.Params["text"], "内容审核投票") {
			t.Fatal("确认正常文案不应再次发起投票")
		}
	}
}
