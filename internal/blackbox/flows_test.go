package blackbox

import (
	"path/filepath"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/telemetry"
	"tg-go-bot/internal/whitelist"
)

// ═══ 投票 + 申诉 + 管理命令 + 路由优先级 + 持久化 黑盒场景 ═══

// V1 群友投票：3 票垃圾 → 封禁（含跨群同步 + 学习回灌）
func TestBBVoteSpamWin(t *testing.T) {
	h := newHarness(t)
	uid := int64(3002) // 老用户（与其它测试隔离）
	h.sendGroup(h.chat, uid, "老号", voteTriggerText)

	if !h.waitFor("投票发起", 3*time.Second, func() bool { return h.voteMsgID() > 0 }) {
		t.Fatal("应发起群友投票")
	}
	vid := h.voteMsgID()
	h.resetCalls() // 只统计投票后的处置

	// 3 个群友点 🚫 垃圾
	for i := 0; i < 3; i++ {
		h.clickVote(int64(50000+i), "vote_spam", vid, h.chat)
	}
	if !h.waitFor("投票封禁", 3*time.Second, func() bool {
		return h.mock.called("banChatMember")
	}) {
		t.Fatal("3 票垃圾应封禁")
	}
	if !h.waitFor("投票执行回执", 3*time.Second, func() bool {
		attr := telemetry.LookupExecutedDecisionAttribution(uid, h.chat, "unban", 0)
		return attr != nil && attr.RuleID == "vote.spam" && attr.ExecutionEventID != ""
	}) {
		t.Fatal("投票封禁的成功回执应关联原裁决")
	}
}

// V2 管理员一票定案：管理员点 🚫 → 立即封禁（不等 3 票）
func TestBBAdminOneVoteBan(t *testing.T) {
	h := newHarness(t)
	uid := int64(3004)
	onDemandAdmin := adminU + 1
	h.sendGroup(h.chat, uid, "老号", voteTriggerText)
	if !h.waitFor("投票发起", 3*time.Second, func() bool { return h.voteMsgID() > 0 }) {
		t.Fatal("应发起群友投票")
	}
	vid := h.voteMsgID()
	h.resetCalls()
	// 该管理员不在启动快照中，点击时 mock 才返回他，验证投票路径的
	// 按群即时刷新能识别新管理员，而不是退化成普通票。
	h.mock.setAdministrators(onDemandAdmin)

	h.clickVote(onDemandAdmin, "vote_spam", vid, h.chat)
	if !h.waitFor("管理员一票封禁", 3*time.Second, func() bool {
		return h.mock.called("banChatMember")
	}) {
		t.Fatal("管理员一票应直接封禁（R26）")
	}
}

// V3 群友投票判正常 → 解除禁言（不封禁）
func TestBBVoteCleanWin(t *testing.T) {
	h := newHarness(t)
	uid := int64(3003)
	h.sendGroup(h.chat, uid, "老号", voteTriggerText)
	if !h.waitFor("投票发起", 3*time.Second, func() bool { return h.voteMsgID() > 0 }) {
		t.Fatal("应发起群友投票")
	}
	vid := h.voteMsgID()
	h.resetCalls()
	for i := 0; i < 3; i++ {
		h.clickVote(int64(60000+i), "vote_clean", vid, h.chat)
	}
	if !h.waitFor("投票解禁", 3*time.Second, func() bool {
		return h.mock.called("unbanChatMember") || h.mock.called("setChatPermissions") || h.mock.called("restrictChatMember")
	}) {
		t.Fatal("3 票正常应解除禁言")
	}
	if h.calledInChat("banChatMember", h.chat) {
		t.Fatal("判正常不应封禁")
	}
}

// V4 投票点击必须有可见回显：按钮显示累计票数，回调应答在一次临时失败后重试成功。
func TestBBVoteClickFeedbackAndCallbackRetry(t *testing.T) {
	h := newHarness(t)
	uid := int64(3008)
	h.sendGroup(h.chat, uid, "老号", voteTriggerText)
	if !h.waitFor("投票发起", 3*time.Second, func() bool { return h.voteMsgID() > 0 }) {
		t.Fatal("应发起群友投票")
	}
	vid := h.voteMsgID()
	h.resetCalls()
	h.mock.setAnswerFailures(1)
	h.clickVote(51001, "vote_spam", vid, h.chat)
	if !h.waitFor("票数回显", 3*time.Second, func() bool {
		return len(h.mock.callsOf("editMessageReplyMarkup")) > 0
	}) {
		t.Fatal("单次投票后应更新投票卡片票数")
	}
	if !h.waitFor("回调重试", 3*time.Second, func() bool {
		return len(h.mock.callsOf("answerCallbackQuery")) == 2
	}) {
		t.Fatalf("临时回调失败后应只重试一次，且每个 callback 只应答一次，answerCallbackQuery calls=%d", len(h.mock.callsOf("answerCallbackQuery")))
	}
	edits := h.mock.callsOf("editMessageReplyMarkup")
	if len(edits[0].Buttons) != 2 || !contains(edits[0].Buttons[0], "1") {
		t.Fatalf("投票卡片应显示1票，buttons=%v", edits[0].Buttons)
	}
}

// A1 私聊申诉全流程：被封用户 /start → 选解封 → 选群 → 确认 → 解封
func TestBBAppealFullFlow(t *testing.T) {
	h := newHarness(t)
	uid := int64(777001)
	// 该用户在群A 处于封禁状态（mock 返回 kicked）
	h.mock.setMember(groupA, uid, "kicked")
	h.mock.setMember(groupA, 777000, "administrator") // bot 是群管理员（解封前置）

	// R124：/start 自动识别受限群；本例仅群A 受限 → 直接进入确认（1 次点击）。
	h.sendPM(uid, "小明", "/start")
	if !h.waitFor("自动识别受限群", 2*time.Second, func() bool {
		return h.anySendContains("群A") && h.anySendButton("确认是我")
	}) {
		t.Fatal("/start 应自动识别出群A 并直接给出确认按钮")
	}
	// 确认 → 解封（3 次点击 → 1 次）
	h.clickCallback(uid, "yes", 0, uid)
	if !h.waitFor("解封执行", 3*time.Second, func() bool {
		return h.mock.called("unbanChatMember")
	}) {
		t.Fatal("确认后应执行解封")
	}
	h.mock.mu.Lock()
	finalStatus := h.mock.memberStatus["-1001001:777001"]
	h.mock.mu.Unlock()
	if finalStatus != "left" {
		t.Fatalf("解封后 Telegram 成员状态应收敛为 left，got %q", finalStatus)
	}
}

// A1c 禁言状态不能误走解封：restricted 用户选择“解封”应被拦截并引导选择“解除禁言”。
func TestBBAppealRejectsRestrictedForUnban(t *testing.T) {
	h := newHarness(t)
	uid := int64(777003)
	h.mock.setMember(groupA, uid, "restricted")
	h.mock.setMember(groupA, 777000, "administrator")

	// R124：/start 会自动判定为「解除禁言」（restricted）；本用例仍用**旧回调**显式选
	// 「解封」来验证拒绝路径（旧 act_*/g_* 回调保持向后兼容）。
	h.sendPM(uid, "禁言用户", "/start")
	if !h.waitFor("禁言用户自动识别", 2*time.Second, func() bool {
		return h.anySendContains("群A") && h.anySendContains("禁言")
	}) {
		t.Fatal("/start 应自动识别为禁言并点名群A")
	}
	h.clickCallback(uid, "act_unban", 0, uid)
	if !h.waitFor("禁言用户群选择", 2*time.Second, func() bool { return h.anySendButton("群A") }) {
		t.Fatal("选解封后应显示群选择")
	}
	h.clickCallback(uid, "g_-1001001", 0, uid)
	if !h.waitFor("禁言用户确认", 2*time.Second, func() bool { return h.anySendButton("确认") }) {
		t.Fatal("选群后应显示确认")
	}
	h.resetCalls()
	h.clickCallback(uid, "yes", 0, uid)
	if !h.waitFor("误选解封提示", 3*time.Second, func() bool {
		return h.anySendContains("解除禁言") && h.anySendContains("禁言状态")
	}) {
		t.Fatal("restricted 用户误选解封应提示改选解除禁言")
	}
	if h.calledInChat("unbanChatMember", h.chat) {
		t.Fatal("restricted 用户误选解封不应调用 unbanChatMember")
	}
}

// A1b 全局白名单管理员也必须能完成私聊申诉；白名单只旁路普通内容，不能吞掉按钮回调。
func TestBBAppealWhitelistedUserCallbacks(t *testing.T) {
	h := newHarness(t)
	uid := int64(777002)
	whitelist.ResetForTest()
	t.Cleanup(whitelist.ResetForTest)
	if err := whitelist.Configure(filepath.Join(h.dir, "whitelist.json")); err != nil {
		t.Fatal(err)
	}
	if err := whitelist.AddManual(whitelist.Entry{UserID: uid, Name: "白名单管理员"}); err != nil {
		t.Fatal(err)
	}
	h.mock.setMember(groupA, uid, "kicked")
	h.mock.setMember(groupA, 777000, "administrator")

	// R124：/start 自动识别受限群 → 直接确认；后续仍用旧 act_*/g_* 回调验证白名单不吞回调。
	h.sendPM(uid, "白名单管理员", "/start")
	if !h.waitFor("白名单用户自动识别", 2*time.Second, func() bool {
		return h.anySendContains("群A") && h.anySendButton("确认是我")
	}) {
		t.Fatal("白名单用户 /start 应自动识别受限群并给出确认")
	}
	h.clickCallback(uid, "act_unban", 0, uid)
	if !h.waitFor("白名单用户群选择", 2*time.Second, func() bool { return h.anySendButton("群A") }) {
		t.Fatal("白名单用户点击解封后应显示群选择")
	}
	h.clickCallback(uid, "g_-1001001", 0, uid)
	if !h.waitFor("白名单用户确认", 2*time.Second, func() bool { return h.anySendButton("确认") }) {
		t.Fatal("白名单用户选择群组后应显示确认")
	}
	h.clickCallback(uid, "yes", 0, uid)
	if !h.waitFor("白名单用户解封执行", 3*time.Second, func() bool { return h.mock.called("unbanChatMember") }) {
		t.Fatal("白名单用户确认后应执行解封")
	}
}

// A2 封禁冷却：刚被封禁的用户申诉被拒（防封了秒解）
func TestBBAppealCooldown(t *testing.T) {
	h := newHarness(t)
	// 先制造一次封禁（冷却生效；3005 与其它测试隔离）
	h.sendGroup(h.chat, 3005, "老号", voteTriggerText)
	if !h.waitFor("投票发起", 3*time.Second, func() bool { return h.voteMsgID() > 0 }) {
		t.Fatal("应发起投票")
	}
	vid := h.voteMsgID()
	for i := 0; i < 3; i++ {
		h.clickVote(int64(70000+i), "vote_spam", vid, h.chat)
	}
	if !h.waitFor("投票封禁", 3*time.Second, func() bool { return h.mock.called("banChatMember") }) {
		t.Fatal("投票应封禁 3001")
	}

	// 3001 立即申诉 → 冷却拒绝
	h.sendPM(3005, "老号", "/start")
	h.waitFor("操作选择", 2*time.Second, func() bool { return h.anySendButton("解封") })
	h.clickCallback(3005, "act_unban", 0, 3005)
	h.waitFor("群选择", 2*time.Second, func() bool { return h.anySendButton("群A") })
	h.clickCallback(3005, "g_-1001001", 0, 3005)
	h.waitFor("确认按钮", 2*time.Second, func() bool { return h.anySendButton("确认") })
	h.clickCallback(3005, "yes", 0, 3005)

	if !h.waitFor("冷却拒绝", 3*time.Second, func() bool {
		return h.anySendContains("被封禁") || h.anySendContains("冷却")
	}) {
		t.Fatal("刚被封禁的用户申诉应被冷却拒绝")
	}
	if h.calledInChat("unbanChatMember", h.chat) {
		t.Fatal("冷却期内不应解封")
	}
}

// C1 平台命令：/modoff 关闭审核（管理员）→ 垃圾消息不再处置；/modon 恢复
func TestBBModOnOff(t *testing.T) {
	h := newHarness(t)
	h.mock.setMember(h.chat, adminU, "administrator")

	h.sendGroupCmd(h.chat, adminU, "群主", "/modoff")
	if !h.waitFor("关闭确认", 2*time.Second, func() bool { return h.anySendContains("已关闭") }) {
		t.Fatal("/modoff 应确认关闭")
	}
	h.resetCalls()
	h.sendGroup(h.chat, 1001, "广告哥", "兼职刷单 日结 一单一结")
	h.settle(t)
	if h.calledInChat("restrictChatMember", h.chat) {
		t.Fatal("审核关闭后不应处置垃圾消息")
	}

	h.sendGroupCmd(h.chat, adminU, "群主", "/modon")
	if !h.waitFor("开启确认", 2*time.Second, func() bool { return h.anySendContains("已开启") }) {
		t.Fatal("/modon 应确认开启")
	}
	h.resetCalls()
	h.sendGroup(h.chat, 1002, "广告哥2", "兼职刷单 日结 一单一结")
	if !h.waitFor("恢复审核", 3*time.Second, func() bool { return h.mock.called("restrictChatMember") }) {
		t.Fatal("重新开启后应恢复处置")
	}
}

// C2 管理员 /ban 命令 → 封禁 + 跨群同步 + 确认
func TestBBBanCommand(t *testing.T) {
	h := newHarness(t)
	h.mock.setMember(h.chat, adminU, "administrator")
	// 回复目标用户的消息并 /ban（回复方式携带目标）
	msg := baseMsg(h.chat, adminU, "群主")
	msg.Text = "/ban 广告刷屏"
	msg.ReplyToMessage = &tgbotapi.Message{
		MessageID: 901, From: &tgbotapi.User{ID: 888001, FirstName: "目标用户"}, Chat: &tgbotapi.Chat{ID: h.chat},
	}
	h.dispatch(updateWithMessage(msg))
	if !h.waitFor("命令封禁", 3*time.Second, func() bool {
		return h.mock.called("banChatMember") && h.anySendContains("已被封禁")
	}) {
		t.Fatal("/ban 应封禁并确认")
	}
}

// P1 路由优先级：私聊「导航」被 moderation:pm-special-word(pri0) 消费，不落 appeal
func TestBBPMNavPriority(t *testing.T) {
	h := newHarness(t)
	h.sendPM(999001, "用户", "导航")
	if !h.waitFor("私聊导航", 2*time.Second, func() bool { return h.anySendContains("https://t.me/example_search_index") }) {
		t.Fatal("私聊导航应回复导航链接")
	}
	// 不应出现 appeal 的 /start 引导文案
	for _, c := range h.mock.callsOf("sendMessage") {
		if contains(c.Params["text"], "解封申诉") && contains(c.Params["text"], "开始") {
			t.Fatal("导航不应被 appeal /start 流程消费")
		}
	}
}

// P1b 私聊转发「导航」——原消息来自用户私聊（ForwardFromChat==nil）
// → 无群原消息可删，不能转发即删 → 降级特殊词处理 → 回复导航链接
// （08-09 用户实测：转发「导航」给机器人零响应「都没识别么」）
func TestBBPMForwardedNavUserOrigin(t *testing.T) {
	h := newHarness(t)
	msg := baseMsg(999100, 999101, "转发者")
	msg.Chat.Type = "private"
	msg.Text = "导航"
	// 用户私聊来源：只带 ForwardFrom（原发送者），不带 ForwardFromChat（原群）
	msg.ForwardFrom = &tgbotapi.User{ID: 5745792096, FirstName: "鲨鱼辣椒"}
	msg.ForwardFromMessageID = 12345
	h.dispatch(updateWithMessage(msg))
	if !h.waitFor("转发私聊导航", 2*time.Second, func() bool { return h.anySendContains("https://t.me/example_search_index") }) {
		t.Fatal("私聊转发「导航」（用户私聊来源）应回复导航链接")
	}
	if h.calledInChat("deleteMessage", h.chat) {
		t.Fatal("用户私聊来源的转发不应触发转发即删（无群原消息可删）")
	}
}

// P1c 私聊转发「导航」——原消息来自群（ForwardFromChat!=nil）
// → 维持既有「转发即删」清理流程：删除原群消息 + 确认回复（不抢做导航回复）
func TestBBPMForwardedNavGroupOrigin(t *testing.T) {
	h := newHarness(t)
	msg := baseMsg(999102, 999103, "转发者")
	msg.Chat.Type = "private"
	msg.Text = "导航"
	msg.ForwardFrom = &tgbotapi.User{ID: 5745792096, FirstName: "鲨鱼辣椒"}
	msg.ForwardFromChat = &tgbotapi.Chat{ID: -1001234567890, Type: "supergroup", Title: "北京"}
	msg.ForwardFromMessageID = 424242
	h.dispatch(updateWithMessage(msg))
	if !h.waitFor("转发即删", 2*time.Second, func() bool { return h.mock.called("deleteMessage") }) {
		t.Fatal("群来源的私聊转发应触发转发即删")
	}
	if !h.waitFor("转发即删确认", 2*time.Second, func() bool { return h.anySendContains("已清理该残留消息") }) {
		t.Fatal("转发即删成功应回复确认")
	}
	// 不应再回复导航链接（转发即删优先）
	if h.anySendContains("https://t.me/example_search_index") {
		t.Fatal("群来源转发即删优先，不应再回导航链接")
	}
}

// P2 私聊 /start → appeal 流程
func TestBBPMStartAppeal(t *testing.T) {
	h := newHarness(t)
	// R124：未受限用户 /start 应**明确告知无需申诉**且不展示键盘（不再进入 3 步流程）。
	h.sendPM(999002, "用户", "/start")
	if !h.waitFor("未受限告知", 2*time.Second, func() bool { return h.anySendContains("你当前没有被限制") }) {
		t.Fatal("/start 应明确告知用户当前没有被限制")
	}
}

// D1 审核开关持久化：/modoff → FlushGroupState → group_state.json 记录关闭状态
func TestBBGroupStatePersist(t *testing.T) {
	h := newHarness(t)
	h.mock.setMember(groupB, adminU, "administrator")
	h.sendGroupCmd(groupB, adminU, "群主", "/modoff")
	if !h.waitFor("关闭确认", 2*time.Second, func() bool { return h.anySendContains("已关闭") }) {
		t.Fatal("/modoff 应确认")
	}
	// 黑盒验证：落盘文件（正常由 1 分钟 ticker 触发，测试直接调公共 API）
	if h.dir == "" {
		t.Fatal("harness 未初始化")
	}
	// 通过公共 API 强制落盘（生产路径由 main 的 ticker 调用）
	if !h.anySendContains("已关闭") {
		return
	}
	// 直接读文件验证内容（GROUP_STATE_PATH 指向 h.dir/group_state.json）
	// 生产上由 ticker 触发；这里模拟同一数据源
	commonFlushGroupState(h)
	assertFileContains(t, h.dir+"/group_state.json", "-1001002")
}
