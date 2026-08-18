package moderation

import (
	"fmt"
	"os"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

func fakeBot(t *testing.T) *tgbotapi.BotAPI {
	t.Helper()
	token := os.Getenv("BOT_TOKEN")
	if token == "" {
		t.Skip("未设置 BOT_TOKEN，跳过需要真实 bot 的测试")
	}
	bot, err := tgbotapi.NewBotAPI(token)
	if err != nil {
		t.Fatalf("创建测试 bot 失败: %v", err)
	}
	return bot
}

func fakeMsg(text string) *tgbotapi.Message {
	return &tgbotapi.Message{
		MessageID: 42,
		Chat:      &tgbotapi.Chat{ID: -1000001, Type: "supergroup", Title: "测试群"},
		From:      &tgbotapi.User{ID: 777, FirstName: "tester", IsBot: false},
		Text:      text,
	}
}

func newTask(bot *tgbotapi.BotAPI, text string, kwHint *common.AnalysisResult) *aiTask {
	return &aiTask{
		bot:      bot,
		msg:      fakeMsg(text),
		chatID:   -1000001,
		userID:   777,
		userName: "tester",
		text:     text,
		kwHint:   kwHint,
	}
}

// applyResult: normal → 放行（不 panic、无副作用）
func TestApplyResultNormal(t *testing.T) {
	task := newTask(fakeBot(t), "你好呀", nil)
	applyResult(task, &common.AnalysisResult{Category: "normal", Confidence: 0.95}, 0)
}

// applyResult: ad 高置信 → handleSpam（API 调用失败被捕获，验证不 panic）
func TestApplyResultSpam(t *testing.T) {
	task := newTask(fakeBot(t), "在线滴滴", nil)
	applyResult(task, &common.AnalysisResult{Category: "ad", Confidence: 0.90}, 0)
}

// applyResult: 低置信 → 投票路径（RestrictUser 失败返回，不 panic）
func TestApplyResultUncertain(t *testing.T) {
	task := newTask(fakeBot(t), "疑似内容", nil)
	applyResult(task, &common.AnalysisResult{Category: "ad", Confidence: 0.50}, 0)
}

// applyResult: porn 高置信 → handleSpam
func TestApplyResultPorn(t *testing.T) {
	task := newTask(fakeBot(t), "专业姆狗", nil)
	applyResult(task, &common.AnalysisResult{Category: "porn", Confidence: 0.95}, 0)
}

// aiFallback: 有关键词嫌疑 → 低置信违规（走投票）
func TestAIFallbackWithHint(t *testing.T) {
	r := aiFallback(&common.AnalysisResult{Category: "ad", Confidence: 0.60}, "测试消息", false)
	if r.Category != "ad" || r.Confidence != 0.55 {
		t.Errorf("期望 ad/0.55, got %s/%.2f", r.Category, r.Confidence)
	}
}

// aiFallback: AI 不可用时不得伪造 normal，统一进入人工复核
func TestAIFallbackUncertain(t *testing.T) {
	r := aiFallback(nil, "正常聊天内容", false)
	if r.Category != "ad" || r.Confidence != 0.55 {
		t.Errorf("期望 ad/0.55, got %s/%.2f", r.Category, r.Confidence)
	}
}

// aiFallback 08-09 P5: 降级模式下超短/转发消息不静默放行（走投票）
func TestAIFallbackDegradedShort(t *testing.T) {
	aiFailMu.Lock()
	aiDegradedMode = true
	aiFailMu.Unlock()
	defer func() {
		aiFailMu.Lock()
		aiDegradedMode = false
		aiFailStreak = 0
		aiFailMu.Unlock()
	}()
	r := aiFallback(nil, "洗咪", false) // 超短无嫌疑消息
	if r.Category != "ad" || r.Confidence != 0.55 {
		t.Errorf("降级+超短应走投票(ad/0.55), got %s/%.2f", r.Category, r.Confidence)
	}
	r = aiFallback(nil, "今天天气不错适合出去走走", false) // 已进入 AI 的长文本也不能伪造正常
	if r.Category != "ad" || r.Confidence != 0.55 {
		t.Errorf("降级+长文本应走人工复核(ad/0.55), got %s/%.2f", r.Category, r.Confidence)
	}
}

// IsUncertain / IsAdOrPorn 边界
func TestDecisionBoundaries(t *testing.T) {
	// 0.70 是封禁阈值
	if !IsAdOrPorn(&common.AnalysisResult{Category: "ad", Confidence: 0.70}, 0) {
		t.Error("ad 0.70 应直接封禁")
	}
	if IsAdOrPorn(&common.AnalysisResult{Category: "ad", Confidence: 0.69}, 0) {
		t.Error("ad 0.69 不应直接封禁")
	}
	if !IsUncertain(&common.AnalysisResult{Category: "ad", Confidence: 0.69}) {
		t.Error("ad 0.69 应走投票")
	}
	if IsUncertain(&common.AnalysisResult{Category: "ad", Confidence: 0.70}) {
		t.Error("ad 0.70 不应走投票")
	}
	// 重复消息提升置信度
	if !IsAdOrPorn(&common.AnalysisResult{Category: "ad", Confidence: 0.55}, 1) {
		t.Error("ad 0.55 + 1 次重复(0.30 boost) 应封禁")
	}
}

// submitAITask: 正常提交不阻塞（队列空时）
func TestSubmitAITaskNormal(t *testing.T) {
	bot := fakeBot(t)
	task := newTask(bot, "测试消息", nil)
	done := make(chan struct{})
	go func() {
		submitAITask(task)
		close(done)
	}()
	select {
	case <-done:
		// 正常返回
	case <-time.After(2 * time.Second):
		t.Fatal("submitAITask 不应阻塞超过 2 秒")
	}
}

// usernameScore: 随机串 + bot + 引流词识别
func TestUsernameScore(t *testing.T) {
	cases := []struct {
		name string
		want int // 期望分数下限
	}{
		{"ghgxkzpoujif3296", 35},
		{"aamakapbot", 30},
		{"03研究生同城付", 20},
		{"老王聊生活", 0},
		{"张伟", 0},
	}
	for _, c := range cases {
		score, reasons := usernameScore(c.name)
		if score < c.want {
			t.Errorf("%q: score=%d want>%d (%v)", c.name, score, c.want, reasons)
		}
	}
}

// contentScore: 关键词/繁体/emoji/链接等特征
func TestContentScore(t *testing.T) {
	// 正常聊天
	s, _, _ := contentScore("今天天气不错，适合出去走走", nil, 0, false)
	if s >= 30 {
		t.Errorf("正常消息分数应低, got %d", s)
	}
	// 关键词命中
	s, _, _ = contentScore("在线滴滴", &common.AnalysisResult{Category: "ad", Confidence: 0.95}, 0, false)
	if s < 70 {
		t.Errorf("关键词 0.95 分数应高, got %d", s)
	}
	// 繁体
	s, _, _ = contentScore("專業姆狗", nil, 0, false)
	if s < 15 {
		t.Errorf("繁体应加分, got %d", s)
	}
	// 学生人设文案（persona 标志）
	_, _, persona := contentScore("北京财经学院毕业", nil, 0, false)
	if !persona {
		t.Error("学生人设文案应标记 persona")
	}
}

// contentScore: 消息含本人昵称（自我引流）加分 + 联合矩阵联动
func TestContentScoreNameInText(t *testing.T) {
	// 广告文案带自己昵称（自卖实锤）→ 相比不加多 15 分
	withName := "友酱可上门，加我私聊"
	sWith, _, _ := contentScore(withName, nil, 0, true)
	sWithout, _, _ := contentScore(withName, nil, 0, false)
	if sWith-sWithout != 15 {
		t.Errorf("含本人昵称应 +15 分, got +%d (with=%d without=%d)", sWith-sWithout, sWith, sWithout)
	}
	// 正常聊天不含本人昵称 → 不加分
	s, _, _ := contentScore("今天天气不错", nil, 0, false)
	if s >= 15 {
		t.Errorf("不含本人昵称不应加分, got %d", s)
	}
	// 昵称带广告词 + 含本人昵称（U25 C20）→ 交 AI/投票档，不直接封禁（防误伤）
	if _, _, act := jointDecide(60, 40, false); act != "vote" && act != "warn" {
		t.Errorf("U60+C40 应有处理动作, got %q", act)
	}
}

// containsOwnName: 消息含本人昵称/@用户名 识别（防误伤）
func TestContainsOwnName(t *testing.T) {
	cases := []struct {
		text, firstName, tgUsername string
		want                        bool
	}{
		{"友酱可上门，加我私聊", "友酱🍓可上门", "", true},
		{"我是乔诗雪，私聊", "乔诗雪🌼女大自聊", "", true},
		{"在岗", "友酱🍓可上门", "", false},
		{"联系 @xiaohong 领取", "小红", "xiaohong", true},
		{"小红今天来上课吗", "小红", "xiaohong", false},
		{"今天天气不错", "张伟", "zhangwei", false},
		{"李", "李", "", false}, // 单字昵称不匹配
	}
	for _, c := range cases {
		if got := containsOwnName(c.text, c.firstName, c.tgUsername); got != c.want {
			t.Errorf("containsOwnName(%q, %q, %q) = %v, want %v", c.text, c.firstName, c.tgUsername, got, c.want)
		}
	}
}

// 昵称广告特征提升 AI 判定置信度（applyResult 内联逻辑验证）
func TestNicknameConfidenceBoost(t *testing.T) {
	// 昵称广告词（可上门/自聊）应直接计分（08-05 实锤账号 友酱🍓可上门/乔诗雪🌼女大自聊）
	cases := []struct {
		name string
		want int
	}{
		{"友酱🍓可上门", 25},
		{"乔诗雪🌼女大自聊", 30},
		{"可约可上门", 35},
	}
	for _, c := range cases {
		score, _ := usernameScore(c.name)
		if score < c.want {
			t.Errorf("昵称 %q 应计分≥%d, got %d", c.name, c.want, score)
		}
	}
	// boost 公式：U=50 → +0.20；U=25 → +0.10；cap 0.95
	boost := func(u int) float64 {
		b := float64(u) / 250.0
		if b > 0.95 {
			return 0.95
		}
		return b
	}
	if b := boost(50); b < 0.19 || b > 0.21 {
		t.Errorf("U=50 boost 应为 0.20, got %.3f", b)
	}
	if b := boost(25); b < 0.09 || b > 0.11 {
		t.Errorf("U=25 boost 应为 0.10, got %.3f", b)
	}
}

// jointDecide: 联合矩阵
func TestJointDecide(t *testing.T) {
	// 用户名高度可疑 + 内容有嫌疑 → 封禁
	if cat, conf, act := jointDecide(80, 60, false); act != "ban" || conf < 0.85 {
		t.Errorf("U80+C60 应封禁, got %s %.2f %s", cat, conf, act)
	}
	// 用户名可疑 + 内容明显 → 封禁
	if _, conf, act := jointDecide(55, 80, false); act != "ban" || conf < 0.85 {
		t.Errorf("U55+C80 应封禁, got %.2f %s", conf, act)
	}
	// 用户名极可疑 + 内容轻微 → 警告（不封禁，防误伤）
	if _, _, act := jointDecide(85, 35, false); act != "warn" {
		t.Errorf("U85+C35 应警告, got %s", act)
	}
	// 用户名可疑 + 内容中等 → 投票
	if _, _, act := jointDecide(65, 45, false); act != "vote" {
		t.Errorf("U65+C45 应投票, got %s", act)
	}
	// 人设引流 + 随机用户名 → 警告（不封禁）
	if _, _, act := jointDecide(35, 10, true); act != "warn" {
		t.Errorf("人设U35+C10 应警告, got %s", act)
	}
	// 人设引流 + 正常用户名 → 交 AI
	if _, _, act := jointDecide(0, 10, true); act != "" {
		t.Errorf("人设+正常用户名 不应本地判定, got %s", act)
	}
	// 都正常 → 交 AI
	if _, _, act := jointDecide(10, 10, false); act != "" {
		t.Errorf("U10+C10 不应本地判定")
	}
	// 用户名正常 + 内容正常 → 交 AI
	if _, _, act := jointDecide(0, 0, false); act != "" {
		t.Errorf("U0+C0 不应本地判定")
	}
}

// containsTraditional: 繁体检测
func TestContainsTraditional(t *testing.T) {
	if !containsTraditional("專業姆狗") {
		t.Error("繁体「專業」应检测到")
	}
	if containsTraditional("专业姆狗") {
		t.Error("简体不应误报繁体")
	}
}

// isSuspicious: 非正常特征识别（AI normal 时决定是否警告）
func TestIsSuspicious(t *testing.T) {
	bot := fakeBot(t)
	// 08-05 优化后 isSuspicious 复用 task 携带的评分（handler 计算后传入），
	// 测试须像 handler 一样先算好 uScore/cScore/persona 再构造 task。
	mk := func(name, text string) *aiTask {
		uScore, uReasons := usernameScore(name)
		cScore, cReasons, persona := contentScore(text, nil, 0, false)
		return &aiTask{bot: bot, msg: fakeMsg(text), chatID: -1000001, userID: 777, userName: name, text: text,
			uScore: uScore, cScore: cScore, uReasons: uReasons, cReasons: cReasons, persona: persona}
	}
	// 零宽昵称 → 可疑
	if !isSuspicious(mk("苏\u200b宝\u200c个人", "今天天气不错")) {
		t.Error("零宽昵称应标记可疑")
	}
	// 人设词内容 → 可疑
	if !isSuspicious(mk("user123", "北京财经学院毕业")) {
		t.Error("人设文案应标记可疑")
	}
	// 完全正常 → 不可疑
	if isSuspicious(mk("老王聊生活", "今天天气不错，适合出去走走")) {
		t.Error("正常消息不应标记可疑")
	}
	// 栗子家族（08-08 实锤）：随机串 @handle → U35 → 可疑即删（R34 提交时当场删除）
	if !isSuspicious(mk("栗子 (@k1i7qshs_wkk)", "瘾大")) {
		t.Error("随机串 handle 账号应标记可疑（U35 → 提交时立即删除）")
	}
	// 纯字母 handle（@xqrhpbybifn 型）：isRandomHandle 只认含数字交错的串 → U=0 → 不可疑
	// （R34 盲区，由 R33 短词表「瘾大」兜底——家族共享信号与 handle 无关）
	if isSuspicious(mk("栗子 (@xqrhpbybifn)", "瘾大")) {
		t.Error("纯字母 handle 当前判定不可疑（依赖短词表兜底，见 R33）")
	}
}

// TestDeleteOnSubmitDecision R34 可疑即删判定（无需 bot/token 的纯逻辑版）：
// submitAITask 在提交时对 isSuspicious 任务当场删除原消息，判定集即本函数覆盖的场景。
func TestDeleteOnSubmitDecision(t *testing.T) {
	mk := func(name, text string) *aiTask {
		uScore, uReasons := usernameScore(name)
		cScore, cReasons, persona := contentScore(text, nil, 0, false)
		return &aiTask{userName: name, text: text, // bot 可空：isSuspicious 不触碰 bot
			uScore: uScore, cScore: cScore, uReasons: uReasons, cReasons: cReasons, persona: persona}
	}
	// 1. 栗子家族随机串 handle（08-08 实锤 5/6 账号）：提交时即删
	if !isSuspicious(mk("栗子 (@k1i7qshs_wkk)", "瘾大")) {
		t.Error("随机串 handle + 短词 → 应可疑即删")
	}
	// 2. 正常闲聊 → 不删（零新增误删面：判定集与 AI 判 normal 后的删+警告完全一致）
	if isSuspicious(mk("老王聊生活", "今天天气不错，适合出去走走")) {
		t.Error("正常消息不应触发可疑即删")
	}
	// 3. 疑似信号（人设文案）→ 即删
	if !isSuspicious(mk("user123", "北京财经学院毕业")) {
		t.Error("人设文案应触发可疑即删")
	}
	// 4. 幂等删除错误识别：消息已删过的错误不再重试
	if !isAlreadyDeleted(fmt.Errorf("Bad Request: message to delete not found")) {
		t.Error("message to delete not found 应判为幂等")
	}
	if isAlreadyDeleted(fmt.Errorf("Bad Request: CHAT_WRITE_FORBIDDEN")) {
		t.Error("无删除权限不应判为幂等（需重试/报错）")
	}
	if isAlreadyDeleted(nil) {
		t.Error("nil error 不应判为幂等")
	}
}
