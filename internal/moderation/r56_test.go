package moderation

import (
	"testing"
	"time"

	"github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"tg-go-bot/internal/common"
)

// ═══ R56 跨群同文案协同封禁（08-11 实锤：有号做演员涞 5 账号 4 群 25 分钟轮发）═══

// 实锤场景回放：广州→上海→上海→北京→郑州，同一文案 6 字，5 个不同账号 4 个不同群。
// 期望：第 1 个账号不计、第 2 个账号删+投票、第 3 个账号起直接封禁。
func TestCrossGroupCampaignYanYuan(t *testing.T) {
	resetCrossGroupCampaign()

	text := "有号做演员涞" // 归一化后 有号做演员来（6 字）
	// 群 ID 用不同群（对应 广州/上海/北京/郑州 等不同 chatID）
	guangzhou, shanghai1, shanghai2, beijing, zhengzhou := int64(-100101), int64(-100102), int64(-100103), int64(-100104), int64(-100105)
	// 账号：Katharine/Chrisoula/Toinette/Victorfox68/Ronny
	users := []struct {
		uid int64
		ch  int64
	}{
		{8950479805, guangzhou},
		{8750047227, shanghai1},
		{8968026616, shanghai2},
		{8891540382, beijing},
		{8784022061, zhengzhou},
	}
	want := []int{0, 1, 2, 2, 2}
	for i, u := range users {
		tier, us, chs := markCrossGroupCampaign(u.uid, u.ch, text)
		if tier != want[i] {
			t.Fatalf("第%d个账号: tier=%d 期望 %d", i+1, tier, want[i])
		}
		if tier > 0 && (us < 2 || chs < 2) {
			t.Fatalf("第%d个账号: 触发时账号数/群数异常 users=%d chats=%d", i+1, us, chs)
		}
	}
}

// 跨群同文案防误伤：
//   - 同一账号跨多群 → 不触发（协调信号必须来自不同账号）
//   - 不同账号同一群 → 不触发（必须 ≥2 群）
//   - <5 字 / 白名单 / 纯数字 → 不触发
//   - 窗口过期 → 重置
func TestCrossGroupCampaignNoFalsePositive(t *testing.T) {
	resetCrossGroupCampaign()
	text := "今晚八点老地方集合"

	// 1. 同一账号在 2 个群发 → 0
	if tier, _, _ := markCrossGroupCampaign(9001, -100201, text); tier != 0 {
		t.Fatal("同一账号跨 2 群不应触发")
	}
	if tier, _, _ := markCrossGroupCampaign(9001, -100202, text); tier != 0 {
		t.Fatal("同一账号跨 2 群不应触发（需不同账号）")
	}

	// 2. 2 个账号同一群 → 0（需 ≥2 群）
	resetCrossGroupCampaign()
	if tier, _, _ := markCrossGroupCampaign(9002, -100203, text); tier != 0 {
		t.Fatal("不应触发")
	}
	if tier, _, _ := markCrossGroupCampaign(9003, -100203, text); tier != 0 {
		t.Fatal("2 账号 1 群不应触发（需 ≥2 群）")
	}

	// 3. 短文本（<5 字，叚币玩m=4 字同款）→ 0
	resetCrossGroupCampaign()
	if tier, _, _ := markCrossGroupCampaign(9004, -100204, "叚币玩m"); tier != 0 {
		t.Fatal("4 字短文本不应计入跨群同文案（由 叚→假+假币关键词 覆盖）")
	}

	// 4. 白名单短词 → 0
	resetCrossGroupCampaign()
	if tier, _, _ := markCrossGroupCampaign(9005, -100205, "谢谢大家"); tier != 0 {
		t.Fatal("白名单短词不应计入")
	}

	// 5. 纯数字 → 0
	resetCrossGroupCampaign()
	if tier, _, _ := markCrossGroupCampaign(9006, -100206, "1234567890"); tier != 0 {
		t.Fatal("纯数字不应计入")
	}

	// 6. 窗口过期 → 重置（第 2 个账号在窗口外 → 从 0 重新计）
	resetCrossGroupCampaign()
	if tier, _, _ := markCrossGroupCampaign(9007, -100207, text); tier != 0 {
		t.Fatal("首个账号不应触发")
	}
	campaignMu.Lock()
	for uid, chats := range campaignTexts[text].participants {
		for cid := range chats {
			chats[cid] = time.Now().Unix() - campaignWindow - 1
		}
		campaignTexts[text].participants[uid] = chats
	}
	campaignTexts[text].lastTs = time.Now().Unix() - campaignWindow - 1
	campaignMu.Unlock()
	if tier, _, _ := markCrossGroupCampaign(9008, -100208, text); tier != 0 {
		t.Fatal("窗口外应重置，2 账号 2 群不应触发")
	}
}

func TestCrossGroupCampaignExpiresParticipantsIndividually(t *testing.T) {
	resetCrossGroupCampaign()
	text := "跨群活动窗口按参与者时间收敛"
	now := time.Now().Unix()
	campaignMu.Lock()
	campaignTexts[text] = &campaignEntry{
		participants: map[int64]map[int64]int64{
			1: {-1001: now - campaignWindow - 5},
			2: {-1002: now - 10},
		},
		lastTs: now - 10,
	}
	campaignMu.Unlock()
	tier, users, chats := markCrossGroupCampaign(3, -1002, text)
	if tier != 0 || users != 2 || chats != 1 {
		t.Fatalf("旧参与者/群应先过期，tier=%d users=%d chats=%d", tier, users, chats)
	}
}

// 涞→来 / 叚→假 变体映射 + 关键词命中（08-11 实锤家族）
func TestLaiJiaVariantAndKeywords(t *testing.T) {
	// 涞→来：有号做演员涞 → 有号做演员来
	if got := normalizeForDetection("有号做演员涞"); got != "有号做演员来" {
		t.Fatalf("涞→来 归一化失败: %q", got)
	}
	if !isVariantEvasion("有号做演员涞") {
		t.Error("涞 应属变体先删信号（rareEvasionChars）")
	}
	// 归一化后命中 有号做演员 0.95（直封线）
	kw := localKeywordMatch("有号做演员涞")
	if kw == nil || kw.Category != "ad" || kw.Confidence < 0.95 {
		t.Fatalf("有号做演员涞 应命中 有号做演员≥0.95，got %+v", kw)
	}
	kw = localKeywordMatch("有号做演员来")
	if kw == nil || kw.Confidence < 0.95 {
		t.Fatalf("有号做演员来 应命中 ≥0.95，got %+v", kw)
	}
	// 做演员 家族锚点（0.85 直封线）
	kw = localKeywordMatch("招人做演员")
	if kw == nil || kw.Confidence < 0.85 {
		t.Fatalf("招人做演员 应命中 做演员≥0.85，got %+v", kw)
	}
	// 进群演个 家族
	kw = localKeywordMatch("进群演个二十")
	if kw == nil || kw.Confidence < 0.90 {
		t.Fatalf("进群演个二十 应命中 ≥0.90，got %+v", kw)
	}
	// 叚→假：叚币玩m → 假币玩m → 假币 0.9
	if got := normalizeForDetection("叚币玩m"); got != "假币玩m" {
		t.Fatalf("叚→假 归一化失败: %q", got)
	}
	if !isVariantEvasion("叚币玩m") {
		t.Error("叚 应属变体先删信号")
	}
	kw = localKeywordMatch(normalizeForDetection("叚币玩m")) // handler 传入的是归一化文本
	if kw == nil || kw.Confidence < 0.90 {
		t.Fatalf("叚币玩m 应命中 假币≥0.90，got %+v", kw)
	}
	// 躺赚/刷单话术家族
	for _, tc := range []struct {
		text string
		min  float64
	}{
		{"睡后收太香了", 0.85},
		{"真后悔没早到", 0.90},
		{"看完别声张", 0.90},
		{"比我上班强百倍", 0.90},
		{"躺赚项目", 0.90},
	} {
		kw = localKeywordMatch(tc.text)
		if kw == nil || kw.Confidence < tc.min {
			t.Fatalf("%s 应命中 ≥%.2f，got %+v", tc.text, tc.min, kw)
		}
	}
	// 防误伤：过泛词不收录（睡后/风口/加鸡腿/富贵迷人眼）
	for _, safe := range []string{"睡后起床", "站在风口上", "今天要加鸡腿咯", "富贵迷人眼啊", "你们好厉害"} {
		if kw := localKeywordMatch(safe); kw != nil {
			t.Fatalf("%s 不应命中关键词，got %+v", safe, kw)
		}
	}
}

// R56 关键词直封集成：有号做演员涞/进群演个二十/叚币玩m → HandleGroupMessage 本地直封
func TestR56YanYuanKeywordBan(t *testing.T) {
	resetBehaviorState(t)
	resetCrossGroupCampaign()
	bot := fakeBotNoToken(t)
	common.SetModeration(beChat, true)
	send := func(userID int64, name, text string) {
		seedAdmin(beChat, userID, false)
		HandleGroupMessage(bot, beMsg(beChat, userID, name, text))
	}

	// 实锤文案：有号做演员涞 → 关键词 0.95 直封（不依赖 AI）
	send(7801, "Ronny", "有号做演员涞")
	if !banned(7801) {
		t.Error("有号做演员涞 应本地直封（有号做演员 0.95）")
	}
	// 同族：进群演个二十（郑州+上海 08-11 全放实锤）
	send(7802, "Ronal", "进群演个二十")
	if !banned(7802) {
		t.Error("进群演个二十 应本地直封（进群演个 0.90）")
	}
	// 同族：叚币玩m（武汉+上海 12 秒内两条全放实锤）→ 变体先删 + 假币 0.9
	send(7803, "洋", "叚币玩m")
	if !banned(7803) {
		t.Error("叚币玩m 应本地直封（叚→假 + 假币 0.90）")
	}
	// 同族：睡后收太香了（上海+武汉 全放实锤）
	send(7804, "Jerry", "睡后收太香了")
	if !banned(7804) {
		t.Error("睡后收太香了 应本地直封（睡后收 0.85）")
	}
	// 防误伤：正常闲聊不触发
	send(7805, "李雷", "你们好厉害")
	if banned(7805) {
		t.Error("正常闲聊不应被 R56 封禁")
	}
}

// R62：机器人首次见到不是 Telegram 注册时间，不能单独触发禁言或投票。
func TestR62FirstSeenMidShortDoesNotPunish(t *testing.T) {
	resetBehaviorState(t)
	resetCrossGroupCampaign()
	bot := fakeBotNoToken(t)
	common.SetModeration(beChat, true)
	send := func(userID int64, name, text string) {
		seedAdmin(beChat, userID, false)
		HandleGroupMessage(bot, beMsg(beChat, userID, name, text))
	}

	// 首次见到的 6 字非白名单非关键词只能继续走 AI，不得直接处罚。
	send(7901, "新人甲", "闲来无事聊聊")
	if banned(7901) {
		t.Error("首次见到的 6 字中短词不应直接封禁")
	}
	if voteExists(beChat, 7901) {
		t.Error("首次见到不能冒充注册时间并直接触发投票")
	}

	// 防误伤：带回复上下文 → 不触发
	resetBehaviorState(t)
	resetCrossGroupCampaign()
	bot2 := fakeBotNoToken(t)
	common.SetModeration(beChat, true)
	m := beMsg(beChat, 7902, "新人乙", "闲来无事聊聊")
	m.ReplyToMessage = &tgbotapi.Message{From: &tgbotapi.User{ID: 999, FirstName: "对方"}, Text: "在吗"}
	seedAdmin(beChat, 7902, false)
	HandleGroupMessage(bot2, m)
	if voteExists(beChat, 7902) || banned(7902) {
		t.Error("带回复上下文的 6 字中短词不应触发 R56 投票")
	}
}

// R56 规则卫生：新词仅进 keyword_patterns（跨表 ∅），子串取最高置信不叠加
func TestR56RuleHygiene(t *testing.T) {
	newWords := []string{"有号做演员", "做演员", "进群演个", "躺赚", "睡后收", "看完别声张", "比我上班强", "真后悔没早到"}
	for _, w := range newWords {
		if isShortSensitive(w) {
			t.Errorf("%s 不应进 shortSensitiveWords（跨表重复计分）", w)
		}
		wl := currentWordlists()
		if wl.fwdProbe[w] {
			t.Errorf("%s 不应进 fwdProbeWords", w)
		}
		if wl.knownProbe[w] {
			t.Errorf("%s 不应进 knownProbeWords", w)
		}
	}
	// 子串共存：有号做演员涞 命中多个关键词时取最高置信（0.95），不是叠加
	kw := localKeywordMatch("有号做演员来")
	if kw == nil || kw.Confidence != 0.95 {
		t.Fatalf("子串关键词应取最高置信 0.95，got %+v", kw)
	}
}
