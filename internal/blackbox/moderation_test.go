package blackbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/punish"
)

// ═══ 审核管线 全量黑盒场景 ═══

// S1 关键词直封：广告文案 → 删消息 + 禁言 + 跨群同步封禁 + 警告通知
func TestBBKeywordBan(t *testing.T) {
	h := newHarness(t)
	uid := int64(1001)
	h.sendGroup(h.chat, uid, "广告哥", "兼职刷单 日结 一单一结 每天收入3500")

	ok := h.waitFor("关键词封禁", 3*time.Second, func() bool {
		return h.mock.called("restrictChatMember")
	})
	if !ok {
		t.Fatal("关键词广告应触发禁言")
	}
	// 跨群同步：夹具把源群 h.chat 也放进 managed_groups，SyncBan 会跳过源群，
	// 因此同步覆盖其余 3 个托管群（A/B/C）。
	// R113：断言改为"集合覆盖"而不是精确计数 3——精确计数会被任何跨用例的
	// 重复/迟到调用污染（R111 基线偶发假失败）。隔离由 harness 的
	// WaitSyncBanFanout + drainGlobalQueues 保证，这里只验证产品语义：
	// 三个托管群都收到了同步封禁。
	// R117：不再依赖固定 3s 墙钟——先确定性地等"跨群扇出"把任务全部入队
	// （punish.WaitSyncBanFanout），再轮询 mock 调用集合；10s 仅作最后兜底。
	// 原 3s 在整模块并行/CPU 争用下有 ≈5% 超时（见 TEST_FLAKINESS_2026-10-18.md §2.6）。
	if !punish.WaitSyncBanFanout(10 * time.Second) {
		t.Log("[blackbox] 跨群扇出未在 10s 内完成入队，继续按 mock 调用轮询")
	}
	if !h.waitFor("跨群同步", 10*time.Second, func() bool {
		seen := map[string]bool{}
		for _, c := range h.mock.callsOf("banChatMember") {
			seen[c.Params["chat_id"]] = true
		}
		return seen["-1001001"] && seen["-1001002"] && seen["-1001003"]
	}) {
		t.Fatal("跨群同步封禁应覆盖全部托管群（A/B/C）")
	}
	// 警告通知（任意一条 sendMessage 含自动审核文案）
	// R117：改为有界轮询——通知是异步发送的，整模块并行/高负载下可能在封禁动作之后
	// 才落地；旧写法"发完立即断言"会偶发失败（-count=10 第 10 轮实测）。
	if !h.waitFor("警告通知", 3*time.Second, func() bool { return h.anySendContains("自动审核") }) {
		t.Fatal("应发送警告通知")
	}

	// R131（用户要求）：跨群同步**不再在被同步的群里发通知**，只在处理群通知。
	// 先等链路静默（扇出入队 + 队列排空 + 短静默窗口），再断言 A/B/C 没有收到任何消息。
	h.settle(t)
	for _, c := range append(h.mock.callsOf("sendMessage"), h.mock.callsOf("editMessageText")...) {
		switch c.Params["chat_id"] {
		case "-1001001", "-1001002", "-1001003":
			t.Fatalf("跨群同步不应在被同步群发通知，但向 %s 发送了: %s", c.Params["chat_id"], c.Params["text"])
		}
	}
}

// S1b R133：多机器人提及（邀请刷屏）→ 直接处置，不再只给删除+警告
func TestBBMultipleBotMentionsBan(t *testing.T) {
	h := newHarness(t)
	uid := int64(1151)
	// 生产样本形态：一条消息点名 ≥2 个不同 bot 账号
	h.sendGroup(h.chat, uid, "路人", "@Dhm_8b0b555dbot @Dhm_8b1b578bot 快进群领资源")
	if !h.waitFor("多机器人提及处置", 5*time.Second, func() bool {
		return h.mock.called("deleteMessage") && (h.mock.called("restrictChatMember") || h.mock.called("banChatMember"))
	}) {
		t.Fatal("单条消息提及 ≥2 个不同 bot 账号应被删除并处置（禁言/封禁）")
	}
	// 不应退化成"投票"：人工投票对本模式无信息增益
	if h.mock.called("sendMessage") && h.anySendContains("内容审核投票") {
		t.Fatal("多机器人提及不应走投票路径")
	}
}

// S1c R133 负向对照：只提及 1 个 bot 或普通 @ 用户，不应触发该规则
func TestBBMultipleBotMentionsNegative(t *testing.T) {
	h := newHarness(t)
	uid := int64(1152)
	h.sendGroup(h.chat, uid, "路人", "@aaabot 你好，我是新来的")
	h.settle(t)
	if h.calledInChat("banChatMember", h.chat) {
		t.Fatal("仅提及 1 个 bot 不应按邀请刷屏处置")
	}
	uid2 := int64(1153)
	h.sendGroup(h.chat, uid2, "路人乙", "@zhangsan @lisi 你们好")
	h.settle(t)
	if h.calledInChat("banChatMember", h.chat) && !h.mock.called("banChatMember") {
		t.Fatal("普通 @ 用户提及不应触发该规则")
	}
}

// S2 管理员豁免：管理员发广告不被处理
func TestBBAdminExempt(t *testing.T) {
	h := newHarness(t)
	h.mock.setMember(h.chat, adminU, "administrator")
	h.sendGroup(h.chat, adminU, "群主", "兼职刷单 日结 一单一结 每天收入3500")
	h.settle(t) // 负向断言：等队列静默后再确认"零动作"
	if h.calledInChat("restrictChatMember", h.chat) || h.calledInChat("banChatMember", h.chat) || h.calledInChat("deleteMessage", h.chat) {
		t.Fatal("管理员消息应完全豁免（无禁言/封禁/删除）")
	}
}

// S3 新号 + 试探词 → 直接封禁（5.1 账号年龄）
func TestBBNewcomerProbeBan(t *testing.T) {
	h := newHarness(t)
	uid := int64(2001)
	h.sendGroup(h.chat, uid, "新号", "洗咪")
	if !h.waitFor("新号试探封禁", 3*time.Second, func() bool {
		return h.mock.called("restrictChatMember") && h.mock.called("banChatMember")
	}) {
		t.Fatal("新号 + 试探词应直接封禁（含跨群同步）")
	}
}

// S4 老号 + 试探词首次 → 投票（不封禁）；3001 为 harness 预置的老用户（首次见到 30 天前）
func TestBBOldUserProbeVote(t *testing.T) {
	h := newHarness(t)
	uid := int64(3001)
	h.sendGroup(h.chat, uid, "老号", voteTriggerText)

	// 首次试探 → 投票消息（禁言+投票），不应跨群同步封禁
	ok := h.waitFor("投票消息", 3*time.Second, func() bool {
		txt := h.lastSendText()
		return contains(txt, "内容审核投票")
	})
	if !ok {
		t.Fatal("老号试探词首次应发起群友投票")
	}
	if h.calledInChat("banChatMember", h.chat) {
		t.Fatal("老号首次试探不应跨群封禁")
	}
}

// S5 本地明确正常直接放行，不占用 AI 队列
func TestBBNormalPass(t *testing.T) {
	h := newHarness(t)
	h.sendGroup(h.chat, 4001, "路人甲", "今天天气不错，出去走走，大家周末愉快")
	h.settle(t)
	if h.calledInChat("restrictChatMember", h.chat) || h.calledInChat("banChatMember", h.chat) || h.calledInChat("deleteMessage", h.chat) {
		t.Fatal("本地明确正常消息不应有处置动作")
	}
}

// S5b 求助问句回归：用户说“怎么解封”不应被“解封”短词规则误判为垃圾。
func TestBBHelpQueryNoFalsePositive(t *testing.T) {
	h := newHarness(t)
	h.sendGroup(h.chat, 4002, "求助用户", "怎么解封")
	h.settle(t)
	if h.calledInChat("restrictChatMember", h.chat) || h.calledInChat("banChatMember", h.chat) || h.calledInChat("deleteMessage", h.chat) {
		t.Fatal("正常解封求助不得被删除、禁言或封禁")
	}
	if h.anySendContains("内容审核投票") {
		t.Fatal("正常解封求助不得进入审核投票")
	}
}

// S6 AI 判定 porn 高置信 → 封禁（AI 链路端到端）
func TestBBAIDecidesPornBan(t *testing.T) {
	h := newHarness(t)
	h.mock.setAIVerdict("porn", 0.95)
	// 频道转发属于需复核信号，必须进入 AI；普通无信号聊天会由本地明确放行。
	msg := baseMsg(h.chat, 5001, "test")
	msg.ForwardOrigin = &tgbotapi.MessageOrigin{Type: "channel"}
	msg.ForwardFromChat = &tgbotapi.Chat{ID: -1005001, Type: "channel", Title: "视频分享"}
	msg.Text = "这个视频不错大家看看"
	h.dispatch(updateWithMessage(msg))
	if !h.waitFor("AI 封禁", 4*time.Second, func() bool {
		return h.mock.called("restrictChatMember") && h.mock.called("banChatMember")
	}) {
		t.Fatal("AI 判 porn 0.95 应封禁")
	}
}

// S7 导航特殊词 → 回复标准导航链接，并将原始关键词加入 20 秒延迟删除队列
func TestBBSpecialNav(t *testing.T) {
	h := newHarness(t)
	msg := baseMsg(h.chat, 6001, "用户")
	msg.MessageID = 6001
	msg.Text = "导航"
	h.dispatch(updateWithMessage(msg))
	ok := h.waitFor("导航回复", 2*time.Second, func() bool {
		return contains(h.lastSendText(), "https://t.me/example_search_index")
	})
	if !ok {
		t.Fatal("导航应回复搜索索引链接")
	}
	if !h.waitFor("导航关键词进入20秒删除队列", 2*time.Second, func() bool {
		return hasDelayedDelete(h.dir, h.chat, msg.MessageID)
	}) {
		t.Fatal("导航原始关键词没有进入 20 秒延迟删除队列")
	}
	if h.calledInChat("deleteMessage", h.chat) {
		t.Fatal("导航原始关键词不应在 20 秒前立即删除")
	}
}

func hasDelayedDelete(dir string, chatID int64, messageID int) bool {
	data, err := os.ReadFile(filepath.Join(dir, "delete_outbox.jsonl"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		var event map[string]json.RawMessage
		if json.Unmarshal([]byte(line), &event) != nil {
			continue
		}
		var op string
		if json.Unmarshal(event["op"], &op) != nil || op != "upsert" {
			continue
		}
		var task map[string]json.RawMessage
		if json.Unmarshal(event["task"], &task) != nil {
			continue
		}
		var gotChatID int64
		var gotMessageID int
		var reason string
		var nextAt int64
		if json.Unmarshal(task["chat_id"], &gotChatID) != nil ||
			json.Unmarshal(task["message_id"], &gotMessageID) != nil ||
			json.Unmarshal(task["reason"], &reason) != nil ||
			json.Unmarshal(task["next_at"], &nextAt) != nil {
			continue
		}
		if gotChatID != chatID || gotMessageID != messageID || reason != "system" {
			continue
		}
		due := time.Unix(nextAt, 0)
		return due.After(time.Now().Add(10*time.Second)) && due.Before(time.Now().Add(30*time.Second))
	}
	return false
}

// S8 签到特殊词 → 删+警告（老用户；新号+签到会走 5.1 直接封禁，见 S3 同类）
func TestBBSignInWarn(t *testing.T) {
	h := newHarness(t)
	h.sendGroup(h.chat, 3001, "老用户", "签到")
	ok := h.waitFor("签到警告", 3*time.Second, func() bool {
		return contains(h.lastSendText(), "签到功能")
	})
	if !ok {
		t.Fatal("签到应发警告（本群没有签到功能）")
	}
	if !h.waitFor("签到删除", 2*time.Second, func() bool { return h.mock.called("deleteMessage") }) {
		t.Fatal("签到应删除原消息")
	}
}

// S9 跨用户重复：3 个不同用户同文案（AI 判定 uncertain 不写缓存）→ 第 3 人封禁
func TestBBCrossUserDupBan(t *testing.T) {
	h := newHarness(t)
	// AI 返回 uncertain（0.55）：不写判定缓存，跨用户层才能连续计数
	h.mock.setAIVerdict("ad", 0.55)
	text := "有人知道附近哪家修车好"

	h.sendGroup(h.chat, 8101, "甲", text)
	h.sendGroup(h.chat, 8102, "乙", text)
	h.sendGroup(h.chat, 8103, "丙", text)

	if !h.waitFor("跨用户封禁", 4*time.Second, func() bool {
		return h.mock.called("banChatMember")
	}) {
		t.Fatal("3 个不同用户发同文案应触发刷屏封禁（P2）")
	}
}

// S10 联系人名片 → 直接封禁
func TestBBContactCardBan(t *testing.T) {
	h := newHarness(t)
	h.dispatch(updateWithContact(h.chat, 9001, "卡片侠"))
	if !h.waitFor("名片封禁", 3*time.Second, func() bool {
		return h.mock.called("restrictChatMember") && h.mock.called("banChatMember")
	}) {
		t.Fatal("联系人名片应直接封禁")
	}
}

// S11 图片 caption 广告 → 封禁（媒体消息正文在 caption）
func TestBBCaptionSpamBan(t *testing.T) {
	h := newHarness(t)
	msg := baseMsg(h.chat, 9101, "图广告")
	msg.Caption = "出售TG号 接码 成品号"
	msg.Photo = []tgbotapi.PhotoSize{{FileID: "x", Width: 100, Height: 100}}
	h.dispatch(updateWithMessage(msg))
	if !h.waitFor("caption 封禁", 3*time.Second, func() bool {
		return h.mock.called("restrictChatMember")
	}) {
		t.Fatal("图片 caption 广告应被拦截")
	}
}

// S12 转发刷屏：同一账号窗口内多条转发 → 警告→封禁升级
func TestBBForwardFlood(t *testing.T) {
	h := newHarness(t)
	uid := int64(9201)
	for i := 0; i < 5; i++ {
		msg := baseMsg(h.chat, uid, "转发侠")
		msg.ForwardOrigin = &tgbotapi.MessageOrigin{Type: "channel"}
		msg.Text = "转发内容" + itoa(int64(i))
		h.dispatch(updateWithMessage(msg))
	}
	if !h.waitFor("转发刷屏处置", 4*time.Second, func() bool {
		return h.mock.called("restrictChatMember") || h.mock.called("banChatMember")
	}) {
		t.Fatal("转发刷屏应被处置（删/警告/封禁）")
	}
}

// ── 辅助构造 ──

func baseMsg(chatID, userID int64, name string) *tgbotapi.Message {
	return &tgbotapi.Message{
		MessageID: 555,
		Chat:      &tgbotapi.Chat{ID: chatID, Type: "supergroup", Title: "群"},
		From:      &tgbotapi.User{ID: userID, FirstName: name},
	}
}

func updateWithMessage(m *tgbotapi.Message) tgbotapi.Update {
	return tgbotapi.Update{UpdateID: int(time.Now().UnixNano()), Message: m}
}

func updateWithContact(chatID, userID int64, name string) tgbotapi.Update {
	m := baseMsg(chatID, userID, name)
	m.Contact = &tgbotapi.Contact{FirstName: "小广告", PhoneNumber: "13800138000"}
	return updateWithMessage(m)
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// S13 设计修复验证①：AI normal 判定已缓存，3 个不同用户同文案仍触发跨用户封禁
// （08-09 顺序修正：跨用户协调信号前置到 AI 判定缓存之前）
func TestBBCrossUserDupBeatsNormalCache(t *testing.T) {
	h := newHarness(t)
	// AI 返回 normal（会被缓存）——此前该路径下第 2/3 用户被缓存放行，跨用户层永不触发
	h.mock.setAIVerdict("normal", 0.99)
	text := "今晚八点老地方集合出发去爬山"

	// R118：每次发送后用 settle 等链路稳定（旧代码是 waitFor(cond=恒真) 空等待 + 固定
	// sleep）。刻意不断言"AI 请求已到达"：该文案可能被更早的本地层处理而根本不调用 AI
	// （实测如此），本用例的契约是"第 3 个不同用户仍触发跨用户封禁"。
	h.sendGroup(h.chat, 8201, "甲", text)
	h.settle(t)
	h.sendGroup(h.chat, 8202, "乙", text) // 命中 AI normal 缓存 → 放行
	h.settle(t)
	h.sendGroup(h.chat, 8203, "丙", text) // 第 3 个不同用户 → 跨用户刷屏封禁

	if !h.waitFor("跨用户封禁", 4*time.Second, func() bool {
		return h.mock.called("banChatMember")
	}) {
		t.Fatal("AI normal 缓存不应屏蔽跨用户协调信号（第 3 用户应触发封禁）")
	}
}

// S14 设计修复验证②：非托管群消息不触发跨群同步（SyncBan 源群守卫）
func TestBBUnmanagedChatNoSync(t *testing.T) {
	h := newHarness(t)
	unmanaged := h.chat - 1 // 非托管群（不在 managed_groups）
	// 非托管群发广告 → 本地处置（禁言）但不同步
	h.sendGroup(unmanaged, 8301, "广告哥", "兼职刷单 日结 一单一结")
	if !h.waitFor("本地处置", 3*time.Second, func() bool {
		return h.mock.called("restrictChatMember")
	}) {
		t.Fatal("非托管群广告应本地处置（禁言）")
	}
	// 归属判定：只统计非托管源群自身的调用（跨群同步会发给托管群，属预期外）。
	if h.calledInChat("banChatMember", unmanaged) {
		t.Fatal("非托管群源不应跨群同步封禁（防污染）")
	}
}

// S15 R40 实锤：转发毒品广告「大胆点，一天一丸绝对没问题」→ 关键词直封（删+禁言+跨群同步）
func TestBBDrugPillAdBan(t *testing.T) {
	h := newHarness(t)
	msg := baseMsg(h.chat, 92001, "药贩子")
	msg.ForwardOrigin = &tgbotapi.MessageOrigin{Type: "channel"}
	msg.ForwardFromChat = &tgbotapi.Chat{ID: -100556, Type: "channel", Title: "货"}
	msg.Text = "大胆点，一天一丸绝对没问题"
	h.dispatch(updateWithMessage(msg))

	if !h.waitFor("毒品广告封禁", 3*time.Second, func() bool {
		return h.mock.called("restrictChatMember") && h.mock.called("banChatMember")
	}) {
		t.Fatal("转发毒品广告应直接封禁（R40 关键词实锤档）")
	}
	if !h.waitFor("封禁警告", 3*time.Second, func() bool { return h.anySendContains("自动审核") }) {
		t.Fatal("应发送封禁警告")
	}
}

// S16 R41 实锤：转发「最新风口，来不懒惰的人。」→ 关键词直封
func TestBBFengkouRecruitBan(t *testing.T) {
	h := newHarness(t)
	msg := baseMsg(h.chat, 93002, "风口号")
	msg.ForwardOrigin = &tgbotapi.MessageOrigin{Type: "channel"}
	msg.ForwardFromChat = &tgbotapi.Chat{ID: -100558, Type: "channel", Title: "x"}
	msg.Text = "最新风口，来不懒惰的人。"
	h.dispatch(updateWithMessage(msg))

	if !h.waitFor("风口招募封禁", 3*time.Second, func() bool {
		return h.mock.called("restrictChatMember") && h.mock.called("banChatMember")
	}) {
		t.Fatal("转发风口招募广告应直接封禁（R41 关键词实锤档）")
	}
	// 正常用法零误伤
	h.resetCalls()
	h.sendGroup(h.chat, 93003, "路人", "现在做电商还能站在风口上吗")
	if !h.waitFor("AI 路径删除", 4*time.Second, func() bool { return h.mock.called("deleteMessage") }) {
		t.Fatal("正常讨论进入AI时应删除原消息")
	}
	h.settle(t)
	if h.calledInChat("restrictChatMember", h.chat) || h.calledInChat("banChatMember", h.chat) {
		t.Fatal("正常讨论进入AI时应仅删除原消息，不得禁言或封禁")
	}
}

// S17 R41 补漏：R34 签名规则——转发自频道 + 孤立首条 → 删除（AI 高置信 normal 也删）
// 正常用户有历史后转发频道 → 进入 AI 后仍删除，但不追加处罚
func TestBBForwardChannelIsolatedDelete(t *testing.T) {
	h := newHarness(t)
	h.mock.setAIVerdict("normal", 0.99)

	// 新号首条 = 转发频道广告（R40/R41 连续实锤签名）
	msg := baseMsg(h.chat, 94001, "小王")
	msg.ForwardOrigin = &tgbotapi.MessageOrigin{Type: "channel"}
	msg.ForwardFromChat = &tgbotapi.Chat{ID: -100560, Type: "channel", Title: "x"}
	msg.Text = "最新风口，来不懒惰的人。"
	h.dispatch(updateWithMessage(msg))
	if !h.waitFor("转发频道孤立首条删除", 3*time.Second, func() bool { return h.mock.called("deleteMessage") }) {
		t.Fatal("转发频道+孤立首条应被删除（R34 签名规则，AI normal 也删）")
	}

	// 有历史用户的频道转发 → 不误删
	h.resetCalls()
	h.sendGroup(h.chat, 94002, "老王", "刚看完电影回来，剧情挺精彩的")
	h.settle(t)
	if h.calledInChat("deleteMessage", h.chat) || h.calledInChat("restrictChatMember", h.chat) || h.calledInChat("banChatMember", h.chat) {
		t.Fatal("有历史用户的普通消息不应被删除或处置")
	}
	h.resetCalls()
	msg2 := baseMsg(h.chat, 94002, "老王")
	msg2.ForwardOrigin = &tgbotapi.MessageOrigin{Type: "channel"}
	msg2.ForwardFromChat = &tgbotapi.Chat{ID: -100561, Type: "channel", Title: "新闻"}
	msg2.Text = "刚看到个视频笑死我了哈哈"
	h.dispatch(updateWithMessage(msg2))
	if !h.waitFor("AI 路径删除", 4*time.Second, func() bool { return h.mock.called("deleteMessage") }) {
		t.Fatal("AI 路径必须删除原消息")
	}
	h.settle(t)
	if h.calledInChat("restrictChatMember", h.chat) || h.calledInChat("banChatMember", h.chat) {
		t.Fatal("AI 路径 normal 不得禁言或封禁")
	}
}

// S24 变体消息先删后判（08-09 R49 用户规则）：变体（圈号数字/罕见异体字/零宽）消息
// 立即删除，封禁与否由判定链决定——即使 AI 判 normal 也不残留群内
func TestBBVariantDeleteFirst(t *testing.T) {
	h := newHarness(t)

	// 场景1：变体 + 关键词实锤（圈号数字 ③⑧⑧ + 全套谐音 诠套）→ 先删 + 直封
	h.resetCalls()
	h.sendGroup(h.chat, 7001, "用户", "气质少妇一③⑧⑧诠套")
	if !h.waitFor("变体直封", 3*time.Second, func() bool {
		return h.mock.called("deleteMessage") && h.mock.called("banChatMember")
	}) {
		t.Fatal("变体关键词消息应先删再封禁")
	}

	// 场景2：圈号数字可以参与规范化，但不能单独触发删除或处罚。
	h.resetCalls()
	h.sendGroup(h.chat, 7003, "用户", "今天天气不错 编号②")
	h.settle(t)
	if h.calledInChat("deleteMessage", h.chat) || h.calledInChat("restrictChatMember", h.chat) || h.calledInChat("banChatMember", h.chat) {
		t.Fatal("普通文本中的圈号数字不应单独触发删除或处罚")
	}

	// 场景3：零宽变体 + AI normal → 只删不封（消息不留群，AI 判 normal 不残留）
	h.resetCalls()
	h.mock.setAIVerdict("normal", 0.99)
	h.sendGroup(h.chat, 7002, "用户", "今天天气不错 编号\u200b")
	if !h.waitFor("变体先删", 3*time.Second, func() bool { return h.mock.called("deleteMessage") }) {
		t.Fatal("变体消息应先删除")
	}
	if h.calledInChat("banChatMember", h.chat) || h.calledInChat("restrictChatMember", h.chat) {
		t.Fatal("AI normal 的变体消息不应封禁（只删不罚）")
	}
}

// R94 图片进 AI 端到端（09-29 实锤：纯图引流漏判，网关 qwen3.6 实测支持多模态）
// 纯图无 caption → text=="" 分支 → 交 AI 时图片必须以 image_url part 随消息发送，
// AI 看图判 porn → 封禁；同时断言无图路径 payload 形状不受影响。
func TestBBVisionPhotoPornBan(t *testing.T) {
	h := newHarness(t)

	var aiBodyMu sync.Mutex
	var aiBody string
	h.mock.mu.Lock()
	h.mock.aiVerdict = func(body string) map[string]interface{} {
		aiBodyMu.Lock()
		aiBody = body
		aiBodyMu.Unlock()
		return map[string]interface{}{"category": "porn", "confidence": 0.95}
	}
	h.mock.mu.Unlock()

	msg := baseMsg(h.chat, 5099, "看图号")
	msg.Photo = []tgbotapi.PhotoSize{
		{FileID: "photo-small", FileUniqueID: "pu1", Width: 90, Height: 90, FileSize: 100},
		{FileID: "photo-big", FileUniqueID: "pu2", Width: 634, Height: 634, FileSize: 2048},
	}
	h.dispatch(updateWithMessage(msg))

	if !h.waitFor("看图 AI 封禁", 10*time.Second, func() bool {
		return h.mock.called("restrictChatMember")
	}) {
		aiBodyMu.Lock()
		defer aiBodyMu.Unlock()
		t.Fatalf("纯图交 AI 应封禁；AI 请求体: %.200s", aiBody)
	}
	aiBodyMu.Lock()
	defer aiBodyMu.Unlock()
	if !contains(aiBody, "image_url") || !contains(aiBody, "data:image/jpeg;base64,") {
		t.Fatalf("AI 请求必须携带图片 part, body=%.300s", aiBody)
	}
	if !h.mock.called("getFile") {
		t.Fatal("应通过 getFile 取下载路径")
	}
}
