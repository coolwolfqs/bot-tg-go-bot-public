package moderation

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	modelcenter "tg-go-bot/internal/model"
	"tg-go-bot/internal/telemetry"
)

type stageFixtureResponse struct {
	status int
	answer string
}

type stageFixtureRequest struct {
	Model    string `json:"model"`
	Messages []struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	} `json:"messages"`
	Images []string `json:"images"`
}

func stagedAIAPI(t *testing.T, responses ...stageFixtureResponse) (*httptest.Server, func() []stageFixtureRequest) {
	t.Helper()
	var mu sync.Mutex
	var requests []stageFixtureRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var req stageFixtureRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode completion request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		index := len(requests)
		requests = append(requests, req)
		mu.Unlock()
		response := stageFixtureResponse{answer: `{"category":"normal","confidence":0.95,"reason":"日常交流"}`}
		if index < len(responses) {
			response = responses[index]
		}
		if response.status != 0 {
			w.WriteHeader(response.status)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream failed"}}`))
			return
		}
		payload, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": response.answer}}}})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
	get := func() []stageFixtureRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]stageFixtureRequest(nil), requests...)
	}
	return server, get
}

func withLegacyStageConfig(t *testing.T, server *httptest.Server) {
	t.Helper()
	modelcenter.ResetForTest()
	t.Cleanup(modelcenter.ResetForTest)
	withAIConfig(t, &common.Config{
		APIBase:          server.URL,
		APIKey:           "test-token",
		AIModel:          "qwen-primary-test",
		AIFallbackModels: []string{"qwen-fallback-test"},
	})
}

func runStageFixture(t *testing.T, responses ...stageFixtureResponse) (*common.AnalysisResult, []stageFixtureRequest) {
	t.Helper()
	server, getRequests := stagedAIAPI(t, responses...)
	t.Cleanup(server.Close)
	withLegacyStageConfig(t, server)
	result := aiAnalyzeWithSignalsTwoStageCorrelation(
		0, "私聊了解一下", []string{"群里最近在聊周末活动"}, "member",
		&common.AnalysisResult{Category: "ad", Confidence: .6}, 55, 55, nil, nil,
		0, false, 0, 0, 0, false, false, "", 0, nil, false, false, false, nil, "stage-fixture-correlation",
	)
	return result, getRequests()
}

func TestTwoStageAIUsesCompactFastAndKeepsPrimaryDecisionOnConflict(t *testing.T) {
	result, requests := runStageFixture(t,
		stageFixtureResponse{answer: `{"category":"ad","confidence":0.60,"reason":"需结合上下文"}`},
		stageFixtureResponse{answer: `{"category":"normal","confidence":0.98,"reason":"可能是正常社交，无法确认"}`},
	)
	if len(requests) != 2 {
		t.Fatalf("requests=%d want fast+deep 2 calls", len(requests))
	}
	if requests[0].Model != "qwen-primary-test" || requests[1].Model != requests[0].Model {
		t.Fatalf("model changed between stages: %q -> %q", requests[0].Model, requests[1].Model)
	}
	fastPrompt := requestUserText(requests[0])
	deepPrompt := requestUserText(requests[1])
	if len([]rune(fastPrompt)) >= len([]rune(deepPrompt)) {
		t.Fatalf("fast prompt is not compact: fast=%d deep=%d", len([]rune(fastPrompt)), len([]rune(deepPrompt)))
	}
	if !strings.Contains(deepPrompt, "按需深度复核") || !strings.Contains(fastPrompt, "转发本身不可单独定罪") {
		t.Fatalf("fast/deep prompts lack required safety framing")
	}
	if result == nil || result.Category != "ad" || result.Confidence != .60 || result.Origin != "ai" {
		t.Fatalf("deep conflict changed primary decision fields: %+v", result)
	}
	settings := common.GetEffectivePolicy(0).AI
	if !isUncertainWithAI(result, settings) || isAdOrPornWithAI(result, 0, settings) {
		t.Fatalf("deep evidence changed the primary review/restrict boundary: %+v", result)
	}
	if result.SecondaryReview == nil || result.SecondaryReview.Category != "normal" || result.SecondaryReview.Confidence != .98 {
		t.Fatalf("deep output was not retained as auxiliary evidence: %+v", result)
	}
	seenStages := map[string]bool{}
	for _, event := range telemetry.Snapshot().Recent {
		if event.Type == "moderation_model_stage" && event.CorrelationID == "stage-fixture-correlation" {
			if event.StrategyFingerprint == "" {
				t.Fatalf("model stage missing strategy fingerprint: %+v", event)
			}
			seenStages[event.Action] = true
		}
	}
	if !seenStages["fast"] || !seenStages["deep"] {
		t.Fatalf("fast/deep model stages were not correlated: %+v", seenStages)
	}
	if ev := aiEvidence(result); !strings.Contains(ev.Reason, "深度复核辅助证据：normal 0.98") {
		t.Fatalf("secondary evidence was not projected for policy explanation: %+v", ev)
	}
}

func TestTwoStageGateRequiresCompositeRiskAndFastUncertainty(t *testing.T) {
	tests := []struct {
		name      string
		fast      string
		kw        *common.AnalysisResult
		content   int
		user      int
		behavior  bool
		wantCalls int
	}{
		{name: "simple suspicious only fast", fast: `{"category":"ad","confidence":0.60,"reason":"疑似"}`, kw: &common.AnalysisResult{Category: "ad", Confidence: .6}, wantCalls: 1},
		{name: "uncertain alone never deep", fast: `{"category":"ad","confidence":0.60,"reason":"不确定"}`, wantCalls: 1},
		{name: "composite but fast normal", fast: `{"category":"normal","confidence":0.95,"reason":"正常"}`, kw: &common.AnalysisResult{Category: "ad", Confidence: .6}, content: 55, user: 60, behavior: true, wantCalls: 1},
		{name: "composite uncertain escalates", fast: `{"category":"porn","confidence":0.60,"reason":"需复核"}`, kw: &common.AnalysisResult{Category: "porn", Confidence: .7}, content: 55, user: 60, behavior: true, wantCalls: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, getRequests := stagedAIAPI(t,
				stageFixtureResponse{answer: tt.fast},
				stageFixtureResponse{answer: `{"category":"porn","confidence":0.8,"reason":"辅助说明"}`},
			)
			defer server.Close()
			withLegacyStageConfig(t, server)
			repeatCount, shortCount := 0, 0
			if tt.behavior {
				repeatCount, shortCount = 2, 2
			}
			result := aiAnalyzeWithSignals(
				"疑似内容", nil, "member", tt.kw, tt.user, tt.content, nil, nil,
				repeatCount, tt.behavior, 3, 3, shortCount, tt.behavior, tt.behavior,
				"", 0, nil, false, false, false, nil,
			)
			if got := len(getRequests()); got != tt.wantCalls {
				t.Fatalf("calls=%d want %d (result=%+v)", got, tt.wantCalls, result)
			}
		})
	}
}

func TestTwoStageDoesNotUpgradeFallbackOrDeepFallbackEvidence(t *testing.T) {
	t.Run("fast fallback never escalates", func(t *testing.T) {
		server, getRequests := stagedAIAPI(t,
			stageFixtureResponse{status: http.StatusBadGateway},
			stageFixtureResponse{answer: `{"category":"ad","confidence":0.60,"reason":"备胎结果"}`},
		)
		defer server.Close()
		withLegacyStageConfig(t, server)
		result := aiAnalyzeWithSignals("疑似内容", nil, "member", &common.AnalysisResult{Category: "ad", Confidence: .6}, 60, 55, nil, nil,
			2, true, 3, 3, 2, true, true, "", 0, nil, false, false, false, nil)
		requests := getRequests()
		if len(requests) != 2 || requests[0].Model != "qwen-primary-test" || requests[1].Model != "qwen-fallback-test" {
			t.Fatalf("fallback sequence=%v", requestModels(requests))
		}
		if result == nil || result.Origin != "ai_fallback" || result.SecondaryReview != nil {
			t.Fatalf("fallback must not produce a deep review: %+v", result)
		}
	})

	t.Run("deep fallback is not attached", func(t *testing.T) {
		server, getRequests := stagedAIAPI(t,
			stageFixtureResponse{answer: `{"category":"ad","confidence":0.60,"reason":"fast"}`},
			stageFixtureResponse{status: http.StatusBadGateway},
			stageFixtureResponse{answer: `{"category":"porn","confidence":0.99,"reason":"fallback deep"}`},
		)
		defer server.Close()
		withLegacyStageConfig(t, server)
		result := aiAnalyzeWithSignals("疑似内容", nil, "member", &common.AnalysisResult{Category: "ad", Confidence: .6}, 60, 55, nil, nil,
			2, true, 3, 3, 2, true, true, "", 0, nil, false, false, false, nil)
		requests := getRequests()
		if !equalStrings(requestModels(requests), []string{"qwen-primary-test", "qwen-primary-test", "qwen-fallback-test"}) {
			t.Fatalf("deep fallback sequence=%v", requestModels(requests))
		}
		if result == nil || result.Category != "ad" || result.Confidence != .60 || result.SecondaryReview != nil {
			t.Fatalf("fallback deep result changed fast decision/evidence: %+v", result)
		}
	})
}

func TestTwoStageImageIsReviewedOnceAndNeverResent(t *testing.T) {
	server, getRequests := stagedAIAPI(t,
		stageFixtureResponse{answer: `{"category":"ad","confidence":0.60,"reason":"图像需人工复核"}`},
		stageFixtureResponse{answer: `{"category":"porn","confidence":0.99,"reason":"不应调用"}`},
	)
	defer server.Close()
	withLegacyStageConfig(t, server)
	result := aiAnalyzeWithSignals("图片 caption", nil, "member", &common.AnalysisResult{Category: "ad", Confidence: .6}, 60, 55, nil, nil,
		2, true, 3, 3, 2, true, true, "", 0, nil, false, false, false, []string{"data:image/jpeg;base64,AA=="})
	requests := getRequests()
	if len(requests) != 1 || result == nil || result.SecondaryReview != nil {
		t.Fatalf("image should be reviewed exactly once, calls=%d result=%+v", len(requests), result)
	}
	if len(requests[0].Messages) < 2 {
		t.Fatalf("image request did not include user message: %+v", requests[0])
	}
	userContent, _ := json.Marshal(requests[0].Messages[len(requests[0].Messages)-1].Content)
	if !strings.Contains(string(userContent), "data:image/jpeg;base64,AA==") {
		t.Fatal("image was not present in the single fast request")
	}
}

func TestStaleMessageVersionFencesActionsAfterTwoStageResult(t *testing.T) {
	resetMessageVersionsForTest(t)
	server, _ := stagedAIAPI(t,
		stageFixtureResponse{answer: `{"category":"ad","confidence":0.60,"reason":"fast"}`},
		stageFixtureResponse{answer: `{"category":"normal","confidence":0.99,"reason":"conflict"}`},
	)
	defer server.Close()
	withLegacyStageConfig(t, server)
	const chatID int64 = -9012
	const messageID = 44
	if !registerMessageVersion(chatID, messageID, 101) {
		t.Fatal("failed to register first version")
	}
	result := aiAnalyzeWithSignals("疑似私聊引流", nil, "member", &common.AnalysisResult{Category: "ad", Confidence: .6}, 60, 55, nil, nil,
		2, true, 3, 3, 2, true, true, "", 0, nil, false, false, false, nil)
	if result == nil || result.SecondaryReview == nil {
		t.Fatalf("expected a completed two-stage result: %+v", result)
	}
	task := &aiTask{chatID: chatID, msg: &tgbotapi.Message{MessageID: messageID}, messageVersion: 101, editedReview: true}
	if !registerMessageVersion(chatID, messageID, 102) {
		t.Fatal("failed to register newer edited version")
	}
	// applyResult is fenced atomically; with a stale version its callback (the
	// only route to policy/action execution) is not entered.
	called := false
	if withCurrentMessageVersion(task, func() {
		called = true
		applyResultForCurrentVersion(task, result, 0, "stale-test")
	}) || called {
		t.Fatal("stale two-stage result reached policy/action execution")
	}
}

func requestUserText(request stageFixtureRequest) string {
	if len(request.Messages) == 0 {
		return ""
	}
	content, _ := request.Messages[len(request.Messages)-1].Content.(string)
	return content
}

func requestModels(requests []stageFixtureRequest) []string {
	models := make([]string, 0, len(requests))
	for _, request := range requests {
		models = append(models, request.Model)
	}
	return models
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestCompactFastPromptIsBoundedAndHasOutputSchema(t *testing.T) {
	content := strings.Repeat("测试", 2000)
	prompt := buildCompactFastPrompt(content, nil, nil, 0, 0, nil, nil, 0, false, 0, 0, 0, false, false, 0, nil, false, false, false)
	if len([]rune(prompt)) > compactFastPromptLimit {
		t.Fatalf("prompt length=%d exceeds limit=%d", len([]rune(prompt)), compactFastPromptLimit)
	}
	if !strings.Contains(prompt, `"category":"normal|ad|porn"`) || !strings.Contains(prompt, "当前消息") {
		t.Fatalf("compact prompt missing required framing: %s", prompt)
	}
}

func TestSecondaryEvidenceProjectionIsBounded(t *testing.T) {
	ev := aiEvidence(&common.AnalysisResult{
		Category: "ad", Confidence: .6, Origin: "ai", Reason: "首轮仍需复核",
		SecondaryReview: &common.SecondaryReviewEvidence{Category: "normal", Confidence: .99, Reason: strings.Repeat("x", 200)},
	})
	if len([]rune(ev.Reason)) > 180 {
		t.Fatalf("policy explanation length=%d exceeds 180 runes", len([]rune(ev.Reason)))
	}
	if !strings.Contains(ev.Reason, "深度复核辅助证据") {
		t.Fatalf("missing secondary projection: %s", ev.Reason)
	}
}

func TestDeepReviewSignalFamilies(t *testing.T) {
	cases := []struct {
		name string
		in   deepReviewSignals
		want bool
	}{
		{name: "single content signal", in: deepReviewSignals{kwConfidence: .7}},
		{name: "single behavioral signal", in: deepReviewSignals{rotation: true}},
		{name: "content plus account", in: deepReviewSignals{contentScore: 50, usernameScore: 55}, want: true},
		{name: "content plus behavior", in: deepReviewSignals{kwConfidence: .6, forwarded: true}, want: true},
		{name: "weak newcomer excluded", in: deepReviewSignals{shortCount: 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := deepReviewSignalsQualify(tc.in); got != tc.want {
				t.Fatalf("deepReviewSignalsQualify()=%v want %v", got, tc.want)
			}
		})
	}
}

func TestValidDeepReviewResultRejectsFallbackAndMalformedValues(t *testing.T) {
	cases := []struct {
		name string
		in   *common.AnalysisResult
		want bool
	}{
		{name: "primary result", in: &common.AnalysisResult{Category: "normal", Confidence: .9, Origin: "ai"}, want: true},
		{name: "fallback", in: &common.AnalysisResult{Category: "ad", Confidence: .9, Origin: "ai_fallback"}},
		{name: "invalid category", in: &common.AnalysisResult{Category: "restrict", Confidence: .9, Origin: "ai"}},
		{name: "invalid confidence", in: &common.AnalysisResult{Category: "ad", Confidence: 1.1, Origin: "ai"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validDeepReviewResult(tc.in); got != tc.want {
				t.Fatalf("validDeepReviewResult()=%v want %v", got, tc.want)
			}
		})
	}
}

// ── R114：快速首轮提示的广告召回与档位一致性 ──

// 首轮 category/confidence 是唯一进入策略的模型输出（深度复核只产出辅助证据），
// 因此首轮提示必须自带 MECE 广告品类清单；档位必须与代码阈值一致
// （AutoBanConfidence=0.70 / VoteConfidence=0.55）。0.40-0.54 低于投票阈值
// ＝直接放行，不能再被当作"疑似"的输出档位——这是本地关键词未命中的广告
// 被判 normal 放行的直接原因。
func TestCompactFastPromptCarriesAdChecklistAndCalibratedBands(t *testing.T) {
	prompt := buildCompactFastPrompt("今天天气不错，晚上一起吃饭吗", nil, nil, 0, 0, nil, nil,
		0, false, 0, 0, 0, false, false, 0, nil, false, false, false)
	for _, want := range []string{
		"MECE 品类清单", "联系方式", "刷单", "博彩", "账号交易", "违禁品", "招嫖", "规避手法",
		"0.70", "0.55-0.69", "0.40-0.54",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("快速首轮提示缺少 %q（广告召回依赖它）", want)
		}
	}
	if strings.Contains(prompt, "拿不准请给 0.4-0.6") {
		t.Error("旧的 0.4-0.6 档位建议必须删除：0.40-0.54 低于投票阈值＝直接放行")
	}
	// 两阶段口径必须一致：深度提示（aiPromptPrefix）同样不得再出现 0.4-0.6。
	if !strings.Contains(aiPromptPrefix, "0.55-0.69") || strings.Contains(aiPromptPrefix, "0.4-0.6") {
		t.Error("深度提示的档位文案必须与首轮一致（0.55-0.69，不得再出现 0.4-0.6）")
	}
}

// 消息块优先于动态信号：旧实现对整段 truncate（保留头部），指令/信号较长时
// 会把末尾的「当前消息」一起截掉，模型看不到正文却照常返回类别。
func TestCompactFastPromptKeepsMessageUnderWorstCaseBudget(t *testing.T) {
	marker := "MESSAGE_TAIL_MARKER_9f3a"
	text := strings.Repeat("测", 900) + marker + strings.Repeat("尾", 2000)
	history := []string{strings.Repeat("历", 300), strings.Repeat("史", 300)}
	prompt := buildCompactFastPrompt(text, history,
		&common.AnalysisResult{Category: "ad", Confidence: 0.9},
		88, 90, []string{strings.Repeat("昵称原因", 40)}, []string{strings.Repeat("内容原因", 40)},
		7, true, 5, 6, 9, true, true,
		77, []string{strings.Repeat("简介原因", 40)}, true, true, true)

	if got := len([]rune(prompt)); got > compactFastPromptLimit {
		t.Fatalf("提示词长度 %d 超出上限 %d", got, compactFastPromptLimit)
	}
	if !strings.Contains(prompt, marker) {
		t.Fatal("长消息/多信号时「当前消息」块被截断：模型看不到正文")
	}
	if !strings.Contains(prompt, "0.55-0.69") {
		t.Fatal("预算裁剪不得丢掉决策档位（品类清单与档位必须保留）")
	}
}

// 预算不变量：规则头 + 最长消息块必须能同时放进上限，动态信号才有空间。
// 若此断言失败，说明规则头膨胀到会把动态信号（本地关键词提示/行为信号）挤掉，
// 需要压缩规则头或上调上限——不允许静默退化。
func TestCompactFastPromptBudgetInvariant(t *testing.T) {
	maxTail := "\n当前消息：\n" + strings.Repeat("测", compactFastPromptTextLimit+1) +
		"\n只返回 JSON：{\"category\":\"normal|ad|porn\",\"confidence\":0.0,\"reason\":\"简短依据\"}"
	head, tail := len([]rune(fastPromptPrefix)), len([]rune(maxTail))
	if head+tail > compactFastPromptLimit {
		t.Fatalf("规则头(%d)+最长消息块(%d)=%d 超出上限 %d：动态信号将无预算",
			head, tail, head+tail, compactFastPromptLimit)
	}
	if head+tail+300 > compactFastPromptLimit {
		t.Fatalf("规则头(%d)+最长消息块(%d)+动态信号余量(300)=%d 超出上限 %d",
			head, tail, head+tail+300, compactFastPromptLimit)
	}
}
