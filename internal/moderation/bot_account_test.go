package moderation

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

func TestHasBotUsernameSuffix(t *testing.T) {
	cases := []struct {
		username string
		want     bool
	}{
		{"alpha_bot", true},
		{"AlphaBot", true},
		{"@alpha_bot", true},
		{"bot", true},
		{"alpha_bot2", false},
		{"botanical", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := hasBotUsernameSuffix(tc.username); got != tc.want {
			t.Errorf("hasBotUsernameSuffix(%q) = %v, want %v", tc.username, got, tc.want)
		}
	}
}

func TestNewBotFirstMessageReviewGate(t *testing.T) {
	cases := []struct {
		name         string
		newcomer     bool
		firstSeenNow bool
		want         bool
	}{
		{"new bot username first message", true, true, true},
		{"case insensitive handle", true, true, true},
		{"old account", false, true, false},
		{"second message", true, false, false},
		{"non bot suffix", true, true, false},
		{"not first seen", true, false, false},
	}
	for _, tc := range cases {
		username := "alpha_bot"
		if tc.name == "case insensitive handle" {
			username = "AlphaBot"
		}
		if tc.name == "non bot suffix" {
			username = "alpha_bot2"
		}
		if got := newBotFirstMessageReview(username, tc.newcomer, tc.firstSeenNow); got != tc.want {
			t.Errorf("%s: gate = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestBotFirstMessageBypassesLocalAllow(t *testing.T) {
	msg := &tgbotapi.Message{}
	if localClearlyNormal(msg, "今天天气不错", nil, 0, 0, false, 0, false, false, false, false, true) {
		t.Fatal("new bot first message must not take the local allow path")
	}
	if !localClearlyNormal(msg, "今天天气不错", nil, 0, 0, false, 0, false, false, false, false, false) {
		t.Fatal("ordinary clean message should remain locally allowable")
	}
}

func TestRecordFirstSeenInChatReportsOnlyCreation(t *testing.T) {
	const chatID int64 = -100987654321
	const userID int64 = 987654321
	key := fmt.Sprintf("%d:%d", chatID, userID)

	probeMu.Lock()
	previous, existed := firstSeen[key]
	previousDirty := probeDirty
	delete(firstSeen, key)
	probeMu.Unlock()
	t.Cleanup(func() {
		probeMu.Lock()
		defer probeMu.Unlock()
		if existed {
			firstSeen[key] = previous
		} else {
			delete(firstSeen, key)
		}
		probeDirty = previousDirty
	})

	if !recordFirstSeenInChat(chatID, userID) {
		t.Fatal("first observation should report creation")
	}
	if recordFirstSeenInChat(chatID, userID) {
		t.Fatal("second observation must not be treated as the first message")
	}
}

func TestAIAnalyzeIncludesNewBotFirstMessageSignal(t *testing.T) {
	// R117 加固：保留**每一次**请求的 prompt（而不是只留最后一次），断言改为
	// "任一请求包含该信号"。旧写法下，链路若在 fast 之后又发一次上下文不同的请求
	// （deep/重试），最后一次会覆盖 `prompt`，表现为低频假失败
	// （TEST_FLAKINESS_2026-10-18.md §2.5）。
	var capturedMu sync.Mutex
	var captured []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(request.Messages) > 1 {
			capturedMu.Lock()
			captured = append(captured, request.Messages[1].Content)
			capturedMu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"category\":\"normal\",\"confidence\":0.95,\"reason\":\"test\"}"}}]}`))
	}))
	defer srv.Close()

	previous := common.GetConfig()
	common.SetConfig(&common.Config{APIBase: srv.URL, APIKey: "test-key", AIModel: "test-model"})
	t.Cleanup(func() { common.SetConfig(previous) })

	result := aiAnalyzeWithSignals("欢迎交流", nil, "显示名 (@new_bot)", nil, 0, 0, nil, nil,
		0, false, 0, 0, 0, false, false, "", 0, nil, true, true, false, nil)
	if result == nil || result.Category != "normal" {
		t.Fatalf("fake AI result should be returned, got %+v", result)
	}
	capturedMu.Lock()
	prompts := append([]string(nil), captured...)
	capturedMu.Unlock()
	if len(prompts) == 0 {
		t.Fatal("未捕获任何 AI 请求（mock 未被调用）")
	}
	for _, want := range []string{"账号级加强审核信号", "username 以 bot 结尾", "首条消息"} {
		if !anyPromptContains(prompts, want) {
			t.Errorf("AI prompt missing %q（共 %d 次请求，逐次内容如下）:\n%s",
				want, len(prompts), strings.Join(prompts, "\n---\n"))
		}
	}
}

// TestAIAnalyzeSignalNotClobberedByLateForeignRequest 复现并守护 R118 定位到的原始抖动机制。
//
// 机理（经代码路径 + 负向对照确认）：
//  1. 只有 fast prompt（`buildCompactFastPrompt`，ai_two_stage.go:114）会产生"弱上下文：…"行，
//     且 `bot后缀首条=false` 只可能来自 `newBotFirstMessage=false` 的调用；本用例自己的调用传 true。
//  2. moderation 包的 AI worker 池是**进程级单例**（`initAIWorkers` 的 `aiOnce`，ai_worker.go:267），
//     其它用例经由真实管线入队的 AI 任务会在之后任意时刻执行；它们调用
//     `aiAnalyzeWithSignalsForChat` 时读取的是**当前**全局 `common.GetConfig()`（analyzer.go:182），
//     而本用例刚把该配置指向自己的 mock → 于是 mock 会收到一条"外来请求"。
//  3. 旧断言只保留**最后一次**请求的 prompt → 被外来请求覆盖 → 低概率假失败（越满载越容易命中）。
//
// 本用例确定性地制造"外来请求"，保证信号仍能被找到（修复后），并在旧断言口径下必然失败。
func TestAIAnalyzeSignalNotClobberedByLateForeignRequest(t *testing.T) {
	var capturedMu sync.Mutex
	var captured []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(request.Messages) > 1 {
			capturedMu.Lock()
			captured = append(captured, request.Messages[1].Content)
			capturedMu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"category\":\"normal\",\"confidence\":0.95,\"reason\":\"test\"}"}}]}`))
	}))
	defer srv.Close()

	previous := common.GetConfig()
	common.SetConfig(&common.Config{APIBase: srv.URL, APIKey: "test-key", AIModel: "test-model"})
	t.Cleanup(func() { common.SetConfig(previous) })

	// 本用例的目标请求：bot 后缀 + 新号首条（信号必须在 prompt 里）。
	result := aiAnalyzeWithSignals("欢迎交流", nil, "显示名 (@new_bot)", nil, 0, 0, nil, nil,
		0, false, 0, 0, 0, false, false, "", 0, nil, true, true, false, nil)
	if result == nil {
		t.Fatal("目标请求应返回结果")
	}

	// 模拟"迟到的外来任务"：另一条普通消息（newcomer=false/newBotFirstMessage=false），
	// 它会命中同一个 mock 并成为"最后一次请求"。旧断言口径在此必然失败。
	_ = aiAnalyzeWithSignalsForChat(0, "群友的普通闲聊", nil, "普通用户", nil, 0, 0, nil, nil,
		0, false, 0, 0, 0, false, false, "", 0, nil, false, false, false, nil, "")

	capturedMu.Lock()
	prompts := append([]string(nil), captured...)
	capturedMu.Unlock()
	if len(prompts) < 2 {
		t.Fatalf("应捕获至少 2 次请求（目标 + 外来），got %d", len(prompts))
	}
	if !anyPromptContains(prompts, "账号级加强审核信号") {
		t.Fatalf("目标信号被外来请求覆盖（旧断言口径的真实抖动）: %s", strings.Join(prompts, "\n---\n"))
	}
	if !anyPromptContains(prompts, "bot后缀首条=true") {
		t.Fatalf("目标请求应带 bot 后缀首条信号: %s", strings.Join(prompts, "\n---\n"))
	}
}

// anyPromptContains 判断任意一次 AI 请求的 prompt 是否包含子串。
func anyPromptContains(prompts []string, want string) bool {
	for _, p := range prompts {
		if strings.Contains(p, want) {
			return true
		}
	}
	return false
}
