package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/admission"
)

func TestCaptchaTimeoutKeepsMemberMutedAndOffersPrivateAppeal(t *testing.T) {
	oldTimeout := captchaTimeoutDuration
	captchaTimeoutDuration = 20 * time.Millisecond
	defer func() { captchaTimeoutDuration = oldTimeout }()

	captchaMu.Lock()
	oldStates := captchaStates
	captchaStates = make(map[string]*captchaState)
	captchaMu.Unlock()
	defer func() {
		captchaMu.Lock()
		captchaStates = oldStates
		captchaMu.Unlock()
	}()

	deleteOutbox := tolerantTempDir(t) + "/delete_outbox.jsonl"
	t.Setenv("DELETE_OUTBOX_PATH", deleteOutbox)
	// Keep the durable action queue inside the test sandbox.  Without an
	// explicit path this package would fall back to /opt/tg-unban-bot when the
	// test process has no CONFIG_PATH, contaminating the production outbox.
	t.Setenv("ACTION_OUTBOX_PATH", tolerantTempDir(t)+"/action_outbox.jsonl")

	var mu sync.Mutex
	var methods []string
	var kickUsers []int64
	var sentTexts []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := path.Base(r.URL.Path)
		var params map[string]interface{}
		if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
			_ = json.NewDecoder(r.Body).Decode(&params)
		} else {
			_ = r.ParseMultipartForm(1 << 20)
			params = make(map[string]interface{}, len(r.Form))
			for key, values := range r.Form {
				if len(values) > 0 {
					params[key] = values[0]
				}
			}
		}
		mu.Lock()
		methods = append(methods, method)
		if method == "banChatMember" || method == "unbanChatMember" {
			switch value := params["user_id"].(type) {
			case float64:
				kickUsers = append(kickUsers, int64(value))
			case string:
				if userID, parseErr := strconv.ParseInt(value, 10, 64); parseErr == nil {
					kickUsers = append(kickUsers, userID)
				}
			}
		}
		if method == "sendMessage" && params != nil {
			if text, ok := params["text"].(string); ok {
				sentTexts = append(sentTexts, text)
			}
		}
		mu.Unlock()

		var result interface{} = map[string]interface{}{}
		switch method {
		case "getMe":
			result = map[string]interface{}{"id": 990001, "is_bot": true, "first_name": "captcha-bot", "username": "captcha_bot"}
		case "sendMessage":
			result = map[string]interface{}{"message_id": 1001, "chat": map[string]interface{}{"id": -10099010}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": result})
	}))
	defer server.Close()

	bot, err := tgbotapi.NewBotAPIWithClient("990000:test", server.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatalf("create test bot: %v", err)
	}
	// R117 隔离：startCaptcha 会写入 admission 包级 pending 状态，若不清理，
	// 同包后续用例（bot gate 的固定用户 ID）会看到"该用户仍在等待验证"，
	// 从而把永久封禁降级为禁言 —— -count≥2 下确定性失败。
	admission.ResetForTest()
	t.Cleanup(admission.ResetForTest)
	startCaptcha(bot, -10099010, 990002, "待验证用户")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		hasTimeoutMute := false
		hasKick := false
		for _, method := range methods {
			if method == "restrictChatMember" {
				hasTimeoutMute = true
			}
		}
		for _, userID := range kickUsers {
			if userID == 990002 {
				hasKick = true
			}
		}
		messageFound := false
		for _, text := range sentTexts {
			messageFound = messageFound || (strings.Contains(text, "仍保留在群内") && strings.Contains(text, "/start") && strings.Contains(text, "解除禁言"))
		}
		mu.Unlock()
		if hasTimeoutMute && messageFound {
			if hasKick {
				t.Fatal("captcha timeout must not ban or unban the member")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("captcha timeout did not keep the member muted and provide appeal instructions; methods=%v kickUsers=%v texts=%v", methods, kickUsers, sentTexts)
}
