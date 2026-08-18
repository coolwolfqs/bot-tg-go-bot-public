package moderation

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"tg-go-bot/internal/common"
)

// ═══ 主备模型回退测试（08-07 用户需求：主模型 mimo-v2.5，备用 deepseek-v4-flash） ═══
//
// 主模型调用失败（网络/HTTP 非 2xx/解析失败）→ 按 AIFallbackModels 顺序回退重试；
// 全部失败 → aiFallback 降级。用 httptest 模拟 API 网关，不依赖真实网络。

// fakeAIAPI 模拟 AI 网关：按模型名返回不同结果。返回 (server, calls读取函数)
func fakeAIAPI(t *testing.T, perModel map[string]fakeAIResp) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	calls := []string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		calls = append(calls, req.Model)
		mu.Unlock()

		resp, ok := perModel[req.Model]
		if !ok {
			w.WriteHeader(404)
			w.Write([]byte(`{"error":{"message":"model not found"}}`))
			return
		}
		if resp.status != 0 {
			w.WriteHeader(resp.status)
			w.Write([]byte(`{"error":{"message":"upstream failed"}}`))
			return
		}
		if resp.rawBody != "" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(resp.rawBody))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		b, _ := json.Marshal(map[string]interface{}{
			"choices": []map[string]interface{}{
				{"message": map[string]string{"content": resp.content}},
			},
		})
		w.Write(b)
	}))
	getCalls := func() []string { mu.Lock(); defer mu.Unlock(); return append([]string{}, calls...) }
	return srv, getCalls
}

type fakeAIResp struct {
	status  int
	rawBody string
	content string
}

func withAIConfig(t *testing.T, cfg *common.Config) {
	t.Helper()
	common.SetConfig(cfg)
	t.Cleanup(func() { common.SetConfig(nil) })
}

func TestAIModelFailover(t *testing.T) {
	srv, getCalls := fakeAIAPI(t, map[string]fakeAIResp{
		"deepseek-v4-flash": {content: `{"category":"porn","confidence":0.9,"reason":"回退成功"}`},
	})
	defer srv.Close()

	withAIConfig(t, &common.Config{
		APIBase:          srv.URL,
		APIKey:           "test-key",
		AIModel:          "mimo-v2.5", // 主模型在网关上不存在 → 404
		AIFallbackModels: []string{"deepseek-v4-flash"},
	})

	result := aiAnalyze("测试消息", nil, "tester", nil, 0, 0, nil, nil, 0, false, 0, 0, 0, false, false, "", 0, nil, false)
	if result == nil {
		t.Fatal("回退应返回结果")
	}
	if result.Category != "porn" || result.Confidence < 0.8 {
		t.Fatalf("应返回备用模型结果, got %+v", result)
	}
	calls := getCalls()
	if len(calls) != 2 || calls[0] != "mimo-v2.5" || calls[1] != "deepseek-v4-flash" {
		t.Errorf("调用顺序应为 [mimo-v2.5, deepseek-v4-flash], got %v", calls)
	}
}

func TestAIModelMainSuccessNoFallback(t *testing.T) {
	srv, getCalls := fakeAIAPI(t, map[string]fakeAIResp{
		"mimo-v2.5": {content: `{"category":"normal","confidence":0.95,"reason":"ok"}`},
	})
	defer srv.Close()

	withAIConfig(t, &common.Config{
		APIBase:          srv.URL,
		APIKey:           "test-key",
		AIModel:          "mimo-v2.5",
		AIFallbackModels: []string{"deepseek-v4-flash"},
	})

	result := aiAnalyze("正常消息", nil, "tester", nil, 0, 0, nil, nil, 0, false, 0, 0, 0, false, false, "", 0, nil, false)
	if result == nil || result.Category != "normal" {
		t.Fatalf("主模型成功应直接用主模型结果, got %+v", result)
	}
	if calls := getCalls(); len(calls) != 1 {
		t.Errorf("主模型成功不应调用备用模型, got %v", calls)
	}
}

func TestAIModelAllFailFallback(t *testing.T) {
	srv, getCalls := fakeAIAPI(t, map[string]fakeAIResp{}) // 所有模型都 404
	defer srv.Close()

	withAIConfig(t, &common.Config{
		APIBase:          srv.URL,
		APIKey:           "test-key",
		AIModel:          "mimo-v2.5",
		AIFallbackModels: []string{"deepseek-v4-flash", "Qwen3.6-35B-A3B"},
	})
	kwHint := &common.AnalysisResult{Category: "ad", Confidence: 0.60}

	result := aiAnalyze("垃圾消息", nil, "tester", kwHint, 0, 0, nil, nil, 0, false, 0, 0, 0, false, false, "", 0, nil, false)
	if result == nil {
		t.Fatal("全失败应走 aiFallback 返回非 nil")
	}
	if result.Category != "ad" || result.Confidence < 0.5 {
		t.Errorf("aiFallback 应保留 kwHint 信号, got %+v", result)
	}
	if calls := getCalls(); len(calls) != 3 {
		t.Errorf("应尝试全部 3 个模型, got %v", calls)
	}
}

func TestAIModelHTTP500Failover(t *testing.T) {
	srv, getCalls := fakeAIAPI(t, map[string]fakeAIResp{
		"mimo-v2.5":         {status: 500}, // 网关 5xx → 切备用
		"deepseek-v4-flash": {content: `{"category":"ad","confidence":0.85,"reason":"ok"}`},
	})
	defer srv.Close()

	withAIConfig(t, &common.Config{
		APIBase:          srv.URL,
		APIKey:           "test-key",
		AIModel:          "mimo-v2.5",
		AIFallbackModels: []string{"deepseek-v4-flash"},
	})

	result := aiAnalyze("测试", nil, "tester", nil, 0, 0, nil, nil, 0, false, 0, 0, 0, false, false, "", 0, nil, false)
	if result == nil || result.Category != "ad" {
		t.Fatalf("5xx 应回退备用模型, got %+v", result)
	}
	if calls := getCalls(); len(calls) != 2 || calls[0] != "mimo-v2.5" || calls[1] != "deepseek-v4-flash" {
		t.Errorf("5xx 后应回退备用, got %v", calls)
	}
}

func TestAIModelBadContentFailover(t *testing.T) {
	// 主模型返回非 JSON 内容（解析失败）→ 也视为失败切备用
	srv, getCalls := fakeAIAPI(t, map[string]fakeAIResp{
		"mimo-v2.5":         {rawBody: `{"choices":[{"message":{"content":"抱歉我无法回答这个问题"}}]}`},
		"deepseek-v4-flash": {content: `{"category":"porn","confidence":0.9,"reason":"ok"}`},
	})
	defer srv.Close()

	withAIConfig(t, &common.Config{
		APIBase:          srv.URL,
		APIKey:           "test-key",
		AIModel:          "mimo-v2.5",
		AIFallbackModels: []string{"deepseek-v4-flash"},
	})

	result := aiAnalyze("测试", nil, "tester", nil, 0, 0, nil, nil, 0, false, 0, 0, 0, false, false, "", 0, nil, false)
	if result == nil || result.Category != "porn" {
		t.Fatalf("主模型内容解析失败应切备用, got %+v", result)
	}
	if calls := getCalls(); len(calls) != 2 {
		t.Errorf("解析失败后应调用备用模型, got %v", calls)
	}
}

func TestAIModelFallbackNoAPI(t *testing.T) {
	// 无 AI 配置 → 直接 normal（不 panic、不调用任何模型）
	withAIConfig(t, &common.Config{APIBase: "", APIKey: ""})
	result := aiAnalyze("测试", nil, "tester", nil, 0, 0, nil, nil, 0, false, 0, 0, 0, false, false, "", 0, nil, false)
	if result == nil || result.Category != "normal" {
		t.Fatalf("无 AI 配置应返回 normal, got %+v", result)
	}
}

// ── AI_MODEL_FALLBACK 环境变量解析（common.ParseModelList） ──

func TestParseModelList(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"deepseek-v4-flash", []string{"deepseek-v4-flash"}},
		{"mimo-v2.5,deepseek-v4-flash", []string{"mimo-v2.5", "deepseek-v4-flash"}},
		{" mimo-v2.5 , deepseek-v4-flash , ", []string{"mimo-v2.5", "deepseek-v4-flash"}},
		{"", []string{}},
		{",,", []string{}},
	}
	for _, c := range cases {
		got := common.ParseModelList(c.in)
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("ParseModelList(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}
