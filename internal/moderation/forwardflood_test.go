package moderation

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestIsForwarded(t *testing.T) {
	cases := []struct {
		name string
		msg  *tgbotapi.Message
		want bool
	}{
		{"普通消息", &tgbotapi.Message{Text: "你好"}, false},
		{"转发用户消息", &tgbotapi.Message{ForwardFrom: &tgbotapi.User{ID: 100}}, true},
		{"转发频道消息", &tgbotapi.Message{ForwardFromChat: &tgbotapi.Chat{ID: -100}}, true},
		{"隐私模式转发", &tgbotapi.Message{ForwardSenderName: "某用户"}, true},
		{"新版 forward_origin 转发(隐藏用户)", &tgbotapi.Message{ForwardOrigin: &tgbotapi.MessageOrigin{Type: "hidden_user"}}, true},
		{"新版 forward_origin 转发(频道)", &tgbotapi.Message{ForwardOrigin: &tgbotapi.MessageOrigin{Type: "channel"}}, true},
	}
	for _, c := range cases {
		if got := isForwarded(c.msg); got != c.want {
			t.Errorf("%s: isForwarded = %v, want %v", c.name, got, c.want)
		}
	}
}

// 本地补丁字段的 JSON 反序列化验证（forward_origin / quote 真实解析）
func TestForwardOriginQuoteParsing(t *testing.T) {
	raw := `{"message_id":1,"text":"好嫩","forward_origin":{"type":"channel","date":1720000000,"chat":{"id":-100123,"type":"channel","title":"某频道"},"message_id":99},"quote":{"text":"在线滴滴 上门服务","position":0,"is_manual":true}}`
	var msg tgbotapi.Message
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if !isForwarded(&msg) {
		t.Error("forward_origin 应判定为转发")
	}
	if msg.ForwardOrigin == nil || msg.ForwardOrigin.Type != "channel" || msg.ForwardOrigin.Chat == nil || msg.ForwardOrigin.Chat.ID != -100123 {
		t.Errorf("forward_origin 解析错误: %+v", msg.ForwardOrigin)
	}
	if msg.Quote == nil || msg.Quote.Text != "在线滴滴 上门服务" {
		t.Errorf("quote 解析错误: %+v", msg.Quote)
	}
	// 合并判定：引用文本 + 评论
	if got := mergeReplyText("好嫩", &msg); !strings.Contains(got, "在线滴滴 上门服务") || !strings.Contains(got, "好嫩") {
		t.Errorf("quote 合并失败: %q", got)
	}
}

// 重置全局状态，保证测试隔离
func resetFwd() {
	fwdMu.Lock()
	fwdStates = map[int64]*fwdState{}
	fwdGlobalState = nil
	fwdMu.Unlock()
	gTextMu.Lock()
	gTexts = map[string]*fwdTextState{}
	gTextMu.Unlock()
	gSrcMu.Lock()
	gSrcs = map[int64]*fwdSrcState{}
	gSrcMu.Unlock()
}

func TestRecordForwardSingleUserThreshold(t *testing.T) {
	resetFwd()
	// 单账号连续转发：第 4 条触发警告（fwdUserWarn=4），第 5 条二次触发 → 封禁
	for i := 1; i <= 3; i++ {
		action, _, _, self := recordForward(111, 1, 0, "text")
		if action != fwdActPass {
			t.Fatalf("第%d条不应触发: action=%d (self=%d)", i, action, self)
		}
	}
	action, _, _, _ := recordForward(111, 1, 0, "text")
	if action != fwdActWarn {
		t.Fatalf("第4条应首次触发警告, got action=%d", action)
	}
	action, _, _, _ = recordForward(111, 1, 0, "text")
	if action != fwdActBan {
		t.Fatalf("第5条应二次触发封禁, got action=%d", action)
	}
}

func TestRecordForwardMultiUserThreshold(t *testing.T) {
	resetFwd()
	// 多账号轮换（单群）：第 5 个不同账号转发时触发（fwdUsersWarn=5），各账号文本不同
	for i := int64(1); i <= 4; i++ {
		action, _, users, _ := recordForward(222, i, 0, fmt.Sprintf("txt-%d", i))
		if action != fwdActPass {
			t.Fatalf("第%d个账号不应触发, action=%d users=%d", i, action, users)
		}
	}
	action, _, users, _ := recordForward(222, 5, 0, "txt-5")
	if action != fwdActWarn {
		t.Fatalf("第5个账号应触发警告, action=%d users=%d", action, users)
	}
}

func TestRecordForwardTotalThreshold(t *testing.T) {
	resetFwd()
	// 单群总量：第 12 条转发触发（fwdTotalWarn=12），4 个账号各 3 条，无单号达 4 次、无 5 号
	for i := 0; i < 11; i++ {
		action, _, _, _ := recordForward(333, int64(i%4), 0, fmt.Sprintf("msg-%d", i))
		if action != fwdActPass {
			t.Fatalf("第%d条不应触发, action=%d", i+1, action)
		}
	}
	action, _, _, _ := recordForward(333, int64(0), 0, "msg-99")
	if action != fwdActWarn {
		t.Fatalf("第12条应触发总量阈值, action=%d", action)
	}
}

func TestRecordForwardWindowReset(t *testing.T) {
	resetFwd()
	// 不同 chat 相互独立
	recordForward(444, 1, 0, "a")
	_, _, users, _ := recordForward(555, 1, 0, "b")
	if users != 1 {
		t.Fatalf("不同 chat 应独立统计, users=%d", users)
	}
}

func TestGlobalTotalThreshold(t *testing.T) {
	resetFwd()
	// 跨群分散转发：单群都不到阈值，但全托管群 10 分钟 ≥8 条（fwdGlobalTotalWarn=8）→ 触发
	// 8 个账号 × 8 个群各 1 条：单群 users=1 total=1，全局 total 累计；各账号文本不同
	for i := 0; i < 7; i++ {
		action, _, _, _ := recordForward(int64(600+i), int64(i+1), 0, fmt.Sprintf("g-%d", i))
		if action != fwdActPass {
			t.Fatalf("全局%d条不应触发, action=%d", i+1, action)
		}
	}
	// 第 8 条：全局总量 8 → 触发警告
	action, total, _, _ := recordForward(607, 99, 0, "g-99")
	if action != fwdActWarn {
		t.Fatalf("全局第8条应触发警告, action=%d total=%d", action, total)
	}
}

func TestSameTextMultiAccountBan(t *testing.T) {
	resetFwd()
	// 广告号轮换：不同账号在不同群转发同一广告文本（如 @example_campaign 案例）→ 第 3 个账号直接封禁
	action, _, _, _ := recordForward(700, 101, 0, "广告联系 @abc123")
	if action != fwdActPass {
		t.Fatalf("第1个账号不应触发, action=%d", action)
	}
	action, _, _, _ = recordForward(701, 102, 0, "广告联系 @abc123")
	if action != fwdActPass {
		t.Fatalf("第2个账号不应触发, action=%d", action)
	}
	action, _, _, _ = recordForward(702, 103, 0, "广告联系 @abc123")
	if action != fwdActBan {
		t.Fatalf("第3个账号转发同文本应直接封禁, action=%d", action)
	}
}

func TestSameTextDifferentContentNoBan(t *testing.T) {
	resetFwd()
	// 不同账号转发不同文本 → 不触发
	recordForward(700, 101, 0, "第一条内容")
	action, _, _, _ := recordForward(701, 102, 0, "第二条内容")
	if action != fwdActPass {
		t.Fatalf("不同文本不应触发, action=%d", action)
	}
}

// ── 同源多账号转发（08-07 用户规则：他可能是多个账号转发消息）──
// 垃圾号用多个账号转发自己频道/群的**不同帖子**（文本各不相同，同文本规则失效），
// 但转发来源相同 → 协调垃圾圈 → 第 3 个账号直接封禁。
func TestSameSourceMultiAccountBan(t *testing.T) {
	resetFwd()
	// 3 个不同账号从同一来源频道（-100999）转发不同内容 → 第 3 个账号封禁
	action, _, _, _ := recordForward(700, 101, -100999, "帖子A")
	if action != fwdActPass {
		t.Fatalf("第1个账号同源转发不应触发, action=%d", action)
	}
	action, _, _, _ = recordForward(701, 102, -100999, "帖子B")
	if action != fwdActPass {
		t.Fatalf("第2个账号同源转发不应触发, action=%d", action)
	}
	action, _, _, _ = recordForward(702, 103, -100999, "帖子C")
	if action != fwdActBan {
		t.Fatalf("第3个账号同源转发应直接封禁, action=%d", action)
	}
}

func TestSameSourceDifferentSourceNoBan(t *testing.T) {
	resetFwd()
	// 不同账号转发不同来源 → 不触发
	recordForward(700, 101, -100001, "帖子A")
	action, _, _, _ := recordForward(701, 102, -100002, "帖子B")
	if action != fwdActPass {
		t.Fatalf("不同来源不应触发, action=%d", action)
	}
}

func TestSameSourceUnknownSourceNoTrack(t *testing.T) {
	resetFwd()
	// 未知来源（sourceID=0：隐私模式转发无 chat 来源）→ 不参与同源判定
	recordForward(700, 101, 0, "帖子A")
	recordForward(701, 102, 0, "帖子B")
	recordForward(702, 103, 0, "帖子C")
	if len(gSrcs) != 0 {
		t.Fatalf("未知来源不应计入同源表, gSrcs=%d", len(gSrcs))
	}
}

func TestForwardSourceID(t *testing.T) {
	cases := []struct {
		name string
		msg  *tgbotapi.Message
		want int64
	}{
		{"普通消息", &tgbotapi.Message{Text: "你好"}, 0},
		{"旧字段转发频道", &tgbotapi.Message{ForwardFromChat: &tgbotapi.Chat{ID: -100777}}, -100777},
		{"新版 channel origin", &tgbotapi.Message{ForwardOrigin: &tgbotapi.MessageOrigin{Type: "channel", Chat: &tgbotapi.Chat{ID: -100888}}}, -100888},
		{"新版 chat origin", &tgbotapi.Message{ForwardOrigin: &tgbotapi.MessageOrigin{Type: "chat", SenderChat: &tgbotapi.Chat{ID: -100999}}}, -100999},
		{"旧字段优先于 origin", &tgbotapi.Message{ForwardFromChat: &tgbotapi.Chat{ID: -100111}, ForwardOrigin: &tgbotapi.MessageOrigin{Type: "channel", Chat: &tgbotapi.Chat{ID: -100222}}}, -100111},
		{"hidden_user 无来源", &tgbotapi.Message{ForwardOrigin: &tgbotapi.MessageOrigin{Type: "hidden_user"}}, 0},
	}
	for _, c := range cases {
		if got := forwardSourceID(c.msg); got != c.want {
			t.Errorf("%s: forwardSourceID = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestEmptyForwardCounter(t *testing.T) {
	resetFwd()
	// 空文本转发计数：同账号 3 条空文本转发（10 分钟内）→ 达到 emptyFwdWarn（08-05 上调：
	// 正常用户转发 2 张无字图片/视频不被警告，只有批量转发 3+ 才触发）
	for i := 0; i < emptyFwdWarn-1; i++ {
		recordForward(800, 201, 0, "")
	}
	if n := emptyForwardCount(201); n != emptyFwdWarn-1 {
		t.Fatalf("第%d条空文本后 empty=%d, want %d", emptyFwdWarn-1, n, emptyFwdWarn-1)
	}
	recordForward(801, 201, 0, "")
	if n := emptyForwardCount(201); n != emptyFwdWarn {
		t.Fatalf("第%d条空文本后 empty=%d, want %d", emptyFwdWarn, n, emptyFwdWarn)
	}
}

func TestForwardedProbeAction(t *testing.T) {
	// adReasons：昵称含真实广告信号（如 上门/自聊）时的 usernameScore reasons
	adReasons := []string{"昵称含引流词「上门」"}
	// weakReasons：只有通用弱信号（长串随机字母）——不得触发投票
	weakReasons := []string{"长串随机字母数字"}
	cases := []struct {
		name      string
		text      string
		isFwd     bool
		probeN    int
		uReasons  []string
		rotActive bool
		want      int
	}{
		// 已知试探词 + 转发 → 单条实锤直接封禁（无条件，不依赖任何附加信号）
		{"转发 好做 封禁", "好做", true, 0, nil, false, fwdProbeActBan},
		{"转发 洗咪 封禁", "洗咪", true, 0, nil, false, fwdProbeActBan},
		{"转发 在岗 封禁", "在岗", true, 0, nil, false, fwdProbeActBan},
		{"转发 洗咪咪 封禁", "洗咪咪", true, 0, nil, false, fwdProbeActBan},
		{"转发 好干 封禁", "好干", true, 0, nil, false, fwdProbeActBan}, // 08-07 实锤：好 干
		// 无意义 ASCII 短串 → 投票
		{"转发 单字符y 投票", "y", true, 0, nil, false, fwdProbeActVote},
		{"转发 乱码drs 投票", "drs", true, 0, nil, false, fwdProbeActVote},
		// 超短非白名单词：转发+无意义词 = 强垃圾签名（R15）→ **无条件投票，不静默放行**
		// （08-07 用户重点强调：好 干 转发多次漏判——不再要求 probeN/轮换/昵称信号）
		{"转发 4字非白名单词 投票", "周末去哪", true, 0, nil, false, fwdProbeActVote},
		{"转发 新变体 投票", "好做做做", true, 0, nil, false, fwdProbeActVote},
		{"转发 短词+仅随机串昵称 投票", "周末去哪", true, 0, weakReasons, false, fwdProbeActVote},
		{"转发 短词+账号有试探记录 投票", "周末去哪", true, 1, nil, false, fwdProbeActVote},
		{"转发 短词+昵称真实广告信号 投票", "周末去哪", true, 0, adReasons, false, fwdProbeActVote},
		{"转发 短词+群内轮换活跃 投票", "周末去哪", true, 0, nil, true, fwdProbeActVote},
		// 纯数字转发 caption（常见手势）→ 放行
		{"转发 数字6 放行", "6", true, 1, nil, false, fwdProbeActPass},
		{"转发 数字666 放行", "666", true, 1, nil, false, fwdProbeActPass},
		{"转发 数字1 放行", "1", true, 0, nil, false, fwdProbeActPass},
		// 白名单/正常内容 → 放行（误伤防护：常见转发反应词 震惊/哭了 已入白名单）
		{"转发 白名单词 放行", "好的", true, 0, nil, false, fwdProbeActPass},
		{"转发 口语短词 放行", "笑死", true, 0, nil, false, fwdProbeActPass},
		{"转发 反应词 放行", "震惊", true, 0, nil, false, fwdProbeActPass},
		{"转发 长文本 放行", "这是一条正常转发的长内容新闻", true, 0, nil, false, fwdProbeActPass},
		// 规则只针对转发动作
		{"非转发 好做 放行", "好做", false, 0, nil, false, fwdProbeActPass},
		{"非转发 y 放行", "y", false, 0, nil, false, fwdProbeActPass},
		// 空文本
		{"转发 空文本 放行", "", true, 0, nil, false, fwdProbeActPass},
	}
	for _, c := range cases {
		if got := forwardedProbeAction(c.text, c.isFwd, c.probeN, c.uReasons, c.rotActive); got != c.want {
			t.Errorf("%s: forwardedProbeAction(%q,%v,%d,%v,%v) = %d, want %d", c.name, c.text, c.isFwd, c.probeN, c.uReasons, c.rotActive, got, c.want)
		}
	}
}

// ── 08-05 避免误杀：试探计数只认「明确试探特征」词 ──

func TestProbeCandidateNarrow(t *testing.T) {
	// 试探词（应计入账号试探计数）
	probes := []string{"洗咪", "好做", "在岗", "兼职", "洗饯", "轲抈", "drs", "y", "反差"}
	for _, s := range probes {
		if !isProbeCandidate(s) {
			t.Errorf("%q 应为试探候选", s)
		}
	}
	// 日常口语短词（不应计入——此前「去哪」两次即封禁是误杀）
	legit := []string{"去哪", "周末去哪", "笑死", "谁啊", "好的", "在吗", "快看"}
	for _, s := range legit {
		if isProbeCandidate(s) {
			t.Errorf("%q 不应为试探候选", s)
		}
	}
}

// ── 08-05 避免误杀：昵称广告加权只认真实广告信号 ──

func TestNicknameAdBoost(t *testing.T) {
	cases := []struct {
		name    string
		reasons []string
		want    float64
	}{
		{"无信号", nil, 0},
		{"仅随机串昵称 不加权", []string{"长串随机字母数字"}, 0},
		{"仅纯数字 不加权", []string{"纯数字用户名"}, 0},
		{"上门 引流词", []string{"昵称含引流词「上门」"}, 0.10},
		{"自聊+女大 色情词", []string{"昵称含色情/引流词「自聊」", "昵称含色情/引流词「女大」"}, 0.24},
		{"零宽 最高档", []string{"昵称含零宽字符（规避检测）"}, 0.20},
		{"机器人账号", []string{"机器人账号"}, 0.12},
		{"随机串+引流词 只认引流词", []string{"长串随机字母数字", "昵称含引流词「面付」"}, 0.10},
	}
	for _, c := range cases {
		got := adBoostFromReasons(c.reasons)
		if got != c.want {
			t.Errorf("%s: adBoostFromReasons = %.2f, want %.2f", c.name, got, c.want)
		}
	}
}

// ── 08-05 避免误杀：裸 handle 边界匹配 ──

func TestContainsOwnNameBoundary(t *testing.T) {
	cases := []struct {
		name      string
		text      string
		firstName string
		handle    string
		want      bool
	}{
		// 裸 handle 不得命中普通英文单词子串
		{"handle=love2024 命中普通文本 love 不中", "I love life and coding", "测试", "love2024", false},
		{"handle=love2024 独立出现 命中", "明天加 love2024 聊聊", "测试", "love2024", true},
		{"handle=news 不中 newsletter 子串", "read the newsletter today", "测试", "news", false},
		{"handle=news 带@命中", "看这个 @news 的频道", "测试", "news", true},
		// @handle 后接其他字母 = 不同用户名，不中
		{"@love2024xyz 不中", "加我 @love2024xyz", "测试", "love2024", false},
		{"@love2024 精确命中", "加我 @love2024", "测试", "love2024", true},
		// 昵称匹配不受影响
		{"昵称前缀 命中", "我是小红帽，大家好啊", "小红帽同学", "", true},
		{"2字前缀后接CJK 不中", "小红今天来吗", "小红", "", false},
		{"2字前缀独立 命中", "我是小红", "小红", "", true},
		{"单字昵称 跳过", "我是李", "李", "", false},
	}
	for _, c := range cases {
		if got := containsOwnName(c.text, c.firstName, c.handle); got != c.want {
			t.Errorf("%s: containsOwnName(%q,%q,%q) = %v, want %v", c.name, c.text, c.firstName, c.handle, got, c.want)
		}
	}
}

// ── 08-06 引用回复/转发评论合并判定 ──

func TestMergeReplyText(t *testing.T) {
	reply := &tgbotapi.Message{Text: "在线滴滴 上门服务 私聊"}
	got := mergeReplyText("好嫩", reply)
	for _, must := range []string{"在线滴滴", "好嫩", "[评论]"} {
		if !strings.Contains(got, must) {
			t.Errorf("合并结果缺少 %q: %q", must, got)
		}
	}
	// 边界：nil 引用 / 空文本 / 无文本引用
	if mergeReplyText("好嫩", nil) != "好嫩" {
		t.Error("nil reply 不应改变文本")
	}
	if mergeReplyText("", reply) != "" {
		t.Error("空文本不应合并")
	}
	if mergeReplyText("好嫩", &tgbotapi.Message{}) != "好嫩" {
		t.Error("无正文引用的引用消息不应改变文本")
	}
	// 引用媒体 caption
	if got := mergeReplyText("好嫩", &tgbotapi.Message{Caption: "资源联系"}); got != "资源联系\n[评论] 好嫩" {
		t.Errorf("caption 合并: %q", got)
	}
	// 引用文本优先于 caption
	both := &tgbotapi.Message{Text: "引用正文", Caption: "引用说明"}
	if got := mergeReplyText("好嫩", both); !strings.Contains(got, "引用正文") || strings.Contains(got, "引用说明") {
		t.Errorf("应优先合并 Text: %q", got)
	}
}
