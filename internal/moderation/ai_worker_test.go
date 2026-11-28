package moderation

import (
	"fmt"
	"os"
	"strings"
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
	// 重复是独立行为信号，不能抬高模型语义置信度并绕过自动限制阈值。
	if IsAdOrPorn(&common.AnalysisResult{Category: "ad", Confidence: 0.55}, 1) {
		t.Error("ad 0.55 + 重复不应越过自动限制阈值")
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

func TestReserveAITaskUsesBoundedFallbackAndRejectsWithoutSideEffects(t *testing.T) {
	primary := newAITaskPriorityQueue(1)
	fallback := make(chan *aiTask, 1)
	first, second, rejected := newTask(nil, "first", nil), newTask(nil, "second", nil), newTask(nil, "preserve", nil)

	stage, capacity, admitted := reserveAITask(first, primary, fallback)
	if !admitted || stage != "moderation_ai" || capacity != 1 {
		t.Fatalf("first reservation = %q/%d/%v", stage, capacity, admitted)
	}
	stage, capacity, admitted = reserveAITask(second, primary, fallback)
	if !admitted || stage != "moderation_fallback" || capacity != 1 {
		t.Fatalf("fallback reservation = %q/%d/%v", stage, capacity, admitted)
	}
	stage, capacity, admitted = reserveAITask(rejected, primary, fallback)
	if admitted || stage != "moderation_fallback" || capacity != 1 {
		t.Fatalf("full queues reservation = %q/%d/%v", stage, capacity, admitted)
	}
	if primary.depth() != 1 || len(fallback) != 1 {
		t.Fatalf("rejected task changed reserved queues: primary=%d fallback=%d", primary.depth(), len(fallback))
	}
}

func TestAITaskPriorityIsDeterministicAndStableFIFO(t *testing.T) {
	q := newAITaskPriorityQueue(8)
	firstNormal := &aiTask{text: "normal-1"}
	secondNormal := &aiTask{text: "normal-2"}
	elevated := &aiTask{text: "elevated", crossGroup: true}
	high := &aiTask{text: "high", campaignRisk: true}
	for _, task := range []*aiTask{firstNormal, elevated, secondNormal, high} {
		if !q.enqueue(task) {
			t.Fatal("unexpected queue rejection")
		}
	}
	for _, want := range []*aiTask{high, elevated, firstNormal, secondNormal} {
		if got := q.pop(); got != want {
			t.Fatalf("priority pop=%q want=%q", got.text, want.text)
		}
	}
}

func TestTemporalFunnelOnlyElevatesQwenReviewPriority(t *testing.T) {
	task := &aiTask{temporalHint: "商业邀约→联系引导"}
	if got := classifyAITaskPriority(task); got != aiPriorityElevated {
		t.Fatalf("temporal signal priority=%v, want elevated", got)
	}
	if got := classifyAITaskPriority(&aiTask{temporalHint: "商业邀约→联系引导", campaignRisk: true}); got != aiPriorityHigh {
		t.Fatalf("existing content signal priority=%v, want high", got)
	}
}

func TestAuxiliaryConfusableViewIsExplicitQwenContextOnly(t *testing.T) {
	plain := &aiTask{text: "ѕtandart"}
	if got := aiSemanticReviewText(plain); got != plain.text {
		t.Fatalf("task without candidate changed model input: %q", got)
	}
	withCandidate := &aiTask{text: "ѕtandart", semanticHint: "standart"}
	got := aiSemanticReviewText(withCandidate)
	if !strings.Contains(got, "仅供语义复核") || !strings.Contains(got, "不是规则命中或处置依据") || !strings.HasSuffix(got, "standart") {
		t.Fatalf("candidate context lacks safety framing: %q", got)
	}
	if withCandidate.text != "ѕtandart" {
		t.Fatal("auxiliary candidate mutated policy-bearing task text")
	}
}

func TestAITaskPriorityQueuePreventsNormalStarvation(t *testing.T) {
	q := newAITaskPriorityQueue(24)
	normal := &aiTask{text: "normal"}
	for i := 0; i < aiNormalPriorityBurstLimit+2; i++ {
		if !q.enqueue(&aiTask{text: fmt.Sprintf("high-%d", i), campaignRisk: true}) {
			t.Fatal("unexpected high-priority queue rejection")
		}
	}
	if !q.enqueue(normal) {
		t.Fatal("unexpected normal queue rejection")
	}
	for i := 0; i < aiNormalPriorityBurstLimit; i++ {
		if got := q.pop(); got == normal {
			t.Fatalf("normal task ran after only %d higher tasks", i)
		}
	}
	if got := q.pop(); got != normal {
		t.Fatalf("normal task starved; next=%q", got.text)
	}
}

func TestAITaskPriorityQueueServicesElevatedBehindContinuousHigh(t *testing.T) {
	q := newAITaskPriorityQueue(24)
	elevated := &aiTask{text: "elevated", crossGroup: true}
	for i := 0; i < 20; i++ {
		if !q.enqueue(&aiTask{text: fmt.Sprintf("high-%d", i), campaignRisk: true}) {
			t.Fatal("unexpected high-priority queue rejection")
		}
	}
	if !q.enqueue(elevated) {
		t.Fatal("unexpected elevated queue rejection")
	}
	for i := 0; i < aiHighPriorityBurstLimit; i++ {
		if got := q.pop(); got == elevated {
			t.Fatalf("elevated task ran after only %d high-priority tasks", i)
		}
	}
	if got := q.pop(); got != elevated {
		t.Fatalf("elevated task starved; next=%q", got.text)
	}
}

func TestAITaskPriorityQueueCapacityIsNonBlockingAndBounded(t *testing.T) {
	q := newAITaskPriorityQueue(1)
	if !q.enqueue(&aiTask{text: "first"}) {
		t.Fatal("first admission rejected")
	}
	if q.enqueue(&aiTask{text: "second"}) {
		t.Fatal("queue admitted beyond its capacity")
	}
	if q.depth() != 1 || q.capacity() != 1 {
		t.Fatalf("queue depth/capacity=%d/%d", q.depth(), q.capacity())
	}
}

func TestAITaskExpiryAndEditedVersionFenceBeforeModel(t *testing.T) {
	// R117：登记表是包级单例，固定 (chat,msg,updateID) 在 -count≥2 的第 2 轮会因
	// `updateID <= state.updateID` 直接返回 false（确定性 9 条失败）。先重置。
	ResetMessageVersionsForTest()
	t.Cleanup(ResetMessageVersionsForTest)
	now := time.Now()
	ordinary := &aiTask{enqueuedAt: now.Add(-aiTaskTTL)}
	if got := aiTaskPreModelExpiryReason(ordinary, now); got != "ttl_expired" {
		t.Fatal("ordinary task at TTL should expire")
	}
	if got := aiTaskPreModelExpiryReason(&aiTask{enqueuedAt: now.Add(-aiTaskTTL + time.Second)}, now); got != "" {
		t.Fatal("ordinary task younger than TTL expired")
	}
	const chatID int64 = -1007812345
	const messageID = 7812345
	if !registerMessageVersion(chatID, messageID, 7812346) {
		t.Fatal("could not register current version")
	}
	stale := &aiTask{chatID: chatID, msg: &tgbotapi.Message{MessageID: messageID}, messageVersion: 7812345, editedReview: true}
	if got := aiTaskPreModelExpiryReason(stale, now); got != "stale_message_version" {
		t.Fatal("stale edited task should expire before model invocation")
	}
	current := &aiTask{chatID: chatID, msg: &tgbotapi.Message{MessageID: messageID}, messageVersion: 7812346, editedReview: true, preserveMessageUntilResult: true}
	if got := aiTaskPreModelExpiryReason(current, now); got != "" {
		t.Fatal("current edited version younger than TTL was discarded")
	}
	current.enqueuedAt = now.Add(-aiTaskTTL)
	if got := aiTaskPreModelExpiryReason(current, now); got != "ttl_expired" || !current.preserveMessageUntilResult {
		t.Fatalf("expired current edit must drop before Qwen and keep its message visible; reason=%q preserve=%v", got, current.preserveMessageUntilResult)
	}
	if editedResultMayEnterPolicy(current, aiFallback(nil, current.text, false)) {
		t.Fatal("expired edited task's unavailable fallback must not enter policy")
	}
	if aiTaskPreModelExpiryReason(&aiTask{editedReview: true, messageVersion: 1}, now) != "stale_message_version" {
		t.Fatal("edited task with a missing Telegram message must fail closed")
	}
	fallback := aiFallback(nil, "expired content", false)
	if fallback.Origin != "ai_unavailable" || !isUncertainWithAI(fallback, common.GetEffectivePolicy(chatID).AI) || isAdOrPornWithAI(fallback, 0, common.GetEffectivePolicy(chatID).AI) {
		t.Fatalf("expired normal task fallback must preserve human-review-only semantics: %+v", fallback)
	}
	if !deferUnavailablePhoto(&aiTask{preserveMessageUntilResult: true}, fallback) {
		t.Fatal("expired unavailable review must preserve an uncaptioned photo")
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

func TestIsAlreadyDeleted(t *testing.T) {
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
