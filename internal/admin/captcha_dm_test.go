package admin

// R135：入群验证改私聊发送，欢迎消息在群内发。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/admission"
)

type dmFakeBot struct {
	mu           sync.Mutex
	sent         []dmSent // sendMessage 记录
	unrestricted []int64
	restricted   []int64
	failDM       bool // 模拟"机器人无法主动私聊用户"
	nextID       int
}

type dmSent struct {
	ChatID   int64
	Text     string
	URL      string
	Buttons  []string
	IsInline bool
}

func (f *dmFakeBot) snapshot() ([]dmSent, []int64, []int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]dmSent(nil), f.sent...), append([]int64(nil), f.unrestricted...), append([]int64(nil), f.restricted...)
}

func newDMFakeBot(t *testing.T, failDM bool) (*tgbotapi.BotAPI, *dmFakeBot) {
	t.Helper()
	f := &dmFakeBot{failDM: failDM, nextID: 2000}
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
		chatID := int64(0)
		switch v := params["chat_id"].(type) {
		case float64:
			chatID = int64(v)
		case string:
			chatID, _ = strconv.ParseInt(v, 10, 64)
		}
		userID := int64(0)
		switch v := params["user_id"].(type) {
		case float64:
			userID = int64(v)
		case string:
			userID, _ = strconv.ParseInt(v, 10, 64)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch method {
		case "getMe":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": map[string]interface{}{
				"id": 990001, "is_bot": true, "first_name": "captcha-bot", "username": "captcha_bot",
			}})
			return
		case "sendMessage":
			// 私聊（chat_id 为正数）模拟"用户未 /start，机器人不能主动发起会话"
			if f.failDM && chatID > 0 {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"ok": false, "error_code": 403,
					"description": "Forbidden: bot can't initiate conversation with a user",
				})
				return
			}
			item := dmSent{ChatID: chatID, Text: fmt.Sprint(params["text"])}
			if raw, ok := params["reply_markup"].(string); ok && raw != "" {
				item.IsInline = true
				var markup struct {
					InlineKeyboard [][]struct {
						Text string `json:"text"`
						URL  string `json:"url"`
					} `json:"inline_keyboard"`
				}
				if json.Unmarshal([]byte(raw), &markup) == nil {
					for _, row := range markup.InlineKeyboard {
						for _, btn := range row {
							item.Buttons = append(item.Buttons, btn.Text)
							if btn.URL != "" {
								item.URL = btn.URL
							}
						}
					}
				}
			}
			f.sent = append(f.sent, item)
			f.nextID++
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": map[string]interface{}{
				"message_id": f.nextID, "chat": map[string]interface{}{"id": chatID},
			}})
			return
		case "restrictChatMember":
			// 解除禁言也走 restrictChatMember（can_send_messages=true），
			// 与"禁言"区分开，避免把解禁断言错。
			canSend := false
			switch raw := params["permissions"].(type) {
			case string:
				if raw != "" {
					var perms struct {
						CanSendMessages *bool `json:"can_send_messages"`
					}
					if json.Unmarshal([]byte(raw), &perms) == nil && perms.CanSendMessages != nil {
						canSend = *perms.CanSendMessages
					}
				}
			case map[string]interface{}:
				if v, ok := raw["can_send_messages"].(bool); ok {
					canSend = v
				}
			}
			if canSend {
				f.unrestricted = append(f.unrestricted, userID)
			} else {
				f.restricted = append(f.restricted, userID)
			}
		case "unbanChatMember":
			f.unrestricted = append(f.unrestricted, userID)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "result": map[string]interface{}{}})
	}))
	t.Cleanup(server.Close)

	bot, err := tgbotapi.NewBotAPIWithClient("990000:test", server.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatalf("create test bot: %v", err)
	}
	dir := tolerantTempDir(t)
	t.Setenv("DELETE_OUTBOX_PATH", dir+"/delete_outbox.jsonl")
	t.Setenv("ACTION_OUTBOX_PATH", dir+"/action_outbox.jsonl")

	oldStates := captchaStates
	captchaStates = make(map[string]*captchaState)
	admission.ResetForTest()
	t.Cleanup(func() {
		captchaMu.Lock()
		captchaStates = oldStates
		captchaMu.Unlock()
		admission.ResetForTest()
	})
	return bot, f
}

var dmQuestionRe = regexp.MustCompile(`等于\s*(\d+)\s*\+\s*(\d+)`)

// 私聊可达：验证卡片必须发给用户私聊，而不是群里。
func TestCaptchaCardSentToPrivateChat(t *testing.T) {
	bot, f := newDMFakeBot(t, false)
	const group, user = int64(-10099101), int64(991001)
	startCaptcha(bot, group, user, "新成员")

	sent, _, restricted := f.snapshot()
	if len(restricted) == 0 {
		t.Fatal("入群验证必须先禁言用户")
	}
	var dmCard *dmSent
	for i := range sent {
		if sent[i].ChatID == user {
			dmCard = &sent[i]
		}
		if sent[i].ChatID == group && strings.Contains(sent[i].Text, "请点击等于") {
			t.Fatalf("验证题目不应再发到群里: %+v", sent[i])
		}
	}
	if dmCard == nil {
		t.Fatalf("验证卡片应私聊发送给用户，实际发送记录: %+v", sent)
	}
	if !dmQuestionRe.MatchString(dmCard.Text) {
		t.Fatalf("私聊卡片缺少题目: %q", dmCard.Text)
	}
	if !dmCard.IsInline {
		t.Fatal("私聊卡片应带解答按钮")
	}
}

// 私聊不可达：回退到群内验证卡片（保证验证流程始终可用，不依赖私聊对话）。
func TestCaptchaFallsBackToGroupCard(t *testing.T) {
	bot, f := newDMFakeBot(t, true)
	const group, user = int64(-10099102), int64(991002)
	startCaptcha(bot, group, user, "新成员")

	sent, _, _ := f.snapshot()
	var groupCard *dmSent
	for i := range sent {
		if sent[i].ChatID == group && dmQuestionRe.MatchString(sent[i].Text) {
			groupCard = &sent[i]
		}
	}
	if groupCard == nil {
		t.Fatalf("私聊不可达时应在群内发送验证卡片，实际: %+v", sent)
	}
	if !groupCard.IsInline {
		t.Fatal("群内验证卡片应带解答按钮")
	}
}

// 私聊点按钮通过验证：解除禁言，欢迎消息发在群里。
func TestCaptchaPassedInPrivateSendsGroupWelcome(t *testing.T) {
	bot, f := newDMFakeBot(t, false)
	const group, user = int64(-10099103), int64(991003)
	SetWelcomeEnabled(group, true)
	SetWelcomeText(group, "欢迎 {name} 加入")
	t.Cleanup(func() { SetWelcomeEnabled(group, false) })
	startCaptcha(bot, group, user, "新成员")

	sent, _, _ := f.snapshot()
	var dmText string
	for _, item := range sent {
		if item.ChatID == user && dmQuestionRe.MatchString(item.Text) {
			dmText = item.Text
		}
	}
	m := dmQuestionRe.FindStringSubmatch(dmText)
	if m == nil {
		t.Fatalf("未找到私聊验证题目: %q", dmText)
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	answer := fmt.Sprintf("captcha_%d", a+b)

	cq := &tgbotapi.CallbackQuery{
		ID:   "cb-1",
		From: &tgbotapi.User{ID: user, FirstName: "新成员"},
		Data: answer,
		Message: &tgbotapi.Message{
			MessageID: 2001,
			Chat:      &tgbotapi.Chat{ID: user, Type: "private"},
		},
	}
	if !HandleCaptchaCallback(bot, cq) {
		t.Fatal("私聊验证回调应被处理")
	}

	deadline := time.Now().Add(2 * time.Second)
	unmuted := false
	for time.Now().Before(deadline) {
		_, unrestrict, _ := f.snapshot()
		if len(unrestrict) > 0 {
			unmuted = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !unmuted {
		t.Fatal("验证通过后应解除禁言")
	}
	sent2, _, _ := f.snapshot()
	welcomeInGroup := false
	for _, item := range sent2 {
		if item.ChatID == group && strings.Contains(item.Text, "欢迎") {
			welcomeInGroup = true
		}
	}
	if !welcomeInGroup {
		t.Fatalf("欢迎消息应在群内发送，实际: %+v", sent2)
	}
	_ = time.Now
}
