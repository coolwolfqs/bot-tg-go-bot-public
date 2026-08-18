package blackbox

import (
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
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
	// 跨群同步：B/C 被 ban（A 是源群跳过）
	if !h.waitFor("跨群同步", 3*time.Second, func() bool {
		calls := h.mock.callsOf("banChatMember")
		if len(calls) != 3 {
			return false
		}
		seen := map[string]bool{}
		for _, c := range calls {
			seen[c.Params["chat_id"]] = true
		}
		// 源群 h.chat 非托管 → 同步覆盖全部 3 个托管群（A/B/C）
		return seen["-1001001"] && seen["-1001002"] && seen["-1001003"]
	}) {
		t.Fatal("跨群同步封禁应覆盖全部托管群（A/B/C）")
	}
	// 警告通知（任意一条 sendMessage 含自动审核文案）
	if !h.anySendContains("自动审核") {
		t.Fatal("应发送警告通知")
	}
}

// S2 管理员豁免：管理员发广告不被处理
func TestBBAdminExempt(t *testing.T) {
	h := newHarness(t)
	h.mock.setMember(h.chat, adminU, "administrator")
	h.sendGroup(h.chat, adminU, "群主", "兼职刷单 日结 一单一结 每天收入3500")
	time.Sleep(300 * time.Millisecond) // 给链路时间（本应零动作）
	if h.mock.called("restrictChatMember") || h.mock.called("banChatMember") || h.mock.called("deleteMessage") {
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
	h.sendGroup(h.chat, uid, "老号", "洗咪")

	// 首次试探 → 投票消息（禁言+投票），不应跨群同步封禁
	ok := h.waitFor("投票消息", 3*time.Second, func() bool {
		txt := h.lastSendText()
		return contains(txt, "内容审核投票")
	})
	if !ok {
		t.Fatal("老号试探词首次应发起群友投票")
	}
	if h.mock.called("banChatMember") {
		t.Fatal("老号首次试探不应跨群封禁")
	}
}

// S5 本地明确正常直接放行，不占用 AI 队列
func TestBBNormalPass(t *testing.T) {
	h := newHarness(t)
	h.sendGroup(h.chat, 4001, "路人甲", "今天天气不错，出去走走，大家周末愉快")
	time.Sleep(500 * time.Millisecond)
	if h.mock.called("restrictChatMember") || h.mock.called("banChatMember") || h.mock.called("deleteMessage") {
		t.Fatal("本地明确正常消息不应有处置动作")
	}
}

// S5b 求助问句回归：用户说“怎么解封”不应被“解封”短词规则误判为垃圾。
func TestBBHelpQueryNoFalsePositive(t *testing.T) {
	h := newHarness(t)
	h.sendGroup(h.chat, 4002, "求助用户", "怎么解封")
	time.Sleep(500 * time.Millisecond)
	if h.mock.called("restrictChatMember") || h.mock.called("banChatMember") || h.mock.called("deleteMessage") {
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

// S7 导航特殊词 → 回复导航链接（不删）
func TestBBSpecialNav(t *testing.T) {
	h := newHarness(t)
	h.sendGroup(h.chat, 6001, "用户", "导航")
	ok := h.waitFor("导航回复", 2*time.Second, func() bool {
		return contains(h.lastSendText(), "example_search_index")
	})
	if !ok {
		t.Fatal("导航应回复搜索索引链接")
	}
	if h.mock.called("deleteMessage") {
		t.Fatal("导航回复不应删除消息")
	}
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
	m.Contact = &tgbotapi.Contact{FirstName: "Sample Contact", PhoneNumber: "0000000"}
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

	h.sendGroup(h.chat, 8201, "甲", text)
	h.waitFor("AI放行", 2*time.Second, func() bool { return true }) // 给 AI 缓存落盘时间
	time.Sleep(300 * time.Millisecond)
	h.sendGroup(h.chat, 8202, "乙", text) // 命中 AI normal 缓存 → 放行
	time.Sleep(200 * time.Millisecond)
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
	if h.mock.called("banChatMember") {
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
	if !h.anySendContains("自动审核") {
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
	time.Sleep(300 * time.Millisecond)
	if h.mock.called("restrictChatMember") || h.mock.called("banChatMember") || !h.mock.called("deleteMessage") {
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
	time.Sleep(300 * time.Millisecond)
	h.resetCalls()
	msg2 := baseMsg(h.chat, 94002, "老王")
	msg2.ForwardOrigin = &tgbotapi.MessageOrigin{Type: "channel"}
	msg2.ForwardFromChat = &tgbotapi.Chat{ID: -100561, Type: "channel", Title: "新闻"}
	msg2.Text = "刚看到个视频笑死我了哈哈"
	h.dispatch(updateWithMessage(msg2))
	time.Sleep(500 * time.Millisecond)
	if !h.mock.called("deleteMessage") || h.mock.called("restrictChatMember") || h.mock.called("banChatMember") {
		t.Fatal("AI 路径必须删除原消息，但 normal 不得禁言或封禁")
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

	// 场景2：变体 + AI normal → 只删不封（消息不留群，AI 判 normal 不残留）
	h.resetCalls()
	h.mock.setAIVerdict("normal", 0.99)
	h.sendGroup(h.chat, 7002, "用户", "今天天气不错 编号②")
	if !h.waitFor("变体先删", 3*time.Second, func() bool { return h.mock.called("deleteMessage") }) {
		t.Fatal("变体消息应先删除")
	}
	if h.mock.called("banChatMember") || h.mock.called("restrictChatMember") {
		t.Fatal("AI normal 的变体消息不应封禁（只删不罚）")
	}
}
