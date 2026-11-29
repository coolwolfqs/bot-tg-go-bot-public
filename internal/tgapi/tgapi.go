package tgapi

// Telegram API 操作封装（从 common 拆出，降低公共包耦合）。
// 包括：禁言/封禁/解封（原生 HTTP 避免 omitempty 问题）、自动删除等。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// ── 共享 HTTP client（08-09 P1 修复） ─────────────────────
//
// 背景：08-06 已实锤 api.telegram.org 经本地透明代理（DNS fake-IP 198.18.x.x），
// 代理会静默掐断池化的 keep-alive 连接；Go 复用死连接时挂到 OS TCP 超时（可达数分钟）。
// main.go 的轮询 client 已修（DisableKeepAlives），但 禁言/封禁/解封 三处此前用
// http.DefaultClient（零值 = 无超时）——RestrictUser 在主 worker 线程被调用，
// 4 个 worker 各挂 1 次禁言调用 → 整个机器人消息处理冻结，且不触发 R29 断连告警。
//
// 修复：包级共享 client（与轮询 client 同款配置：禁 h2 + 12s 超时）。
// 09-18 修复：使用 http.DefaultTransport——自定义 Transport 零值（包括 ForceAttemptHTTP2: false）
// 导致 Go HTTP client 无法连接 Telegram API（实测 default transport 正常，custom transport 超时）。
var apiClient = &http.Client{
	// 61 现网 Telegram 代理 P95 已接近 8s；动作队列本身是异步有界的，
	// 给一次请求留出 12s 比过早取消后再排队更能提高禁言/封禁成功率。
	Timeout:   12 * time.Second,
	Transport: InstrumentTransport(http.DefaultTransport),
}

// callbackClient is isolated from the long-running BotAPI client. A callback
// acknowledgement is a UI heartbeat, not a moderation side effect, but 1.5s
// was too aggressive for the Telegram proxy used by 61: a transient slow
// response was converted into a failed button click before the retry could
// help. Four seconds still leaves room for a retry inside Telegram's callback
// response window without tying up the moderation/action workers for 30s.
var callbackClient = &http.Client{
	// R137：实测代理路径单次 3–4s，4s 超时会把一半以上的回调应答判死
	// （用户表现"点了没反应"）。放宽到 8s，并在慢失败后不再重试。
	Timeout:   8 * time.Second,
	Transport: InstrumentTransport(http.DefaultTransport),
}

const callbackAttempts = 2

// tgAPIEndpoint Telegram API 端点（08-09 复查补充）：默认官方；可用 TGAPI_ENDPOINT
// 环境变量覆盖——测试需要确定性失败（指向本地不可达端口），或未来指向自定义网关。
// 注意：惰性读取（每次调用读 env），因为测试在 TestMain 里 Setenv，晚于包 init。
func tgAPIPath(method string) string {
	ep := "https://api.telegram.org"
	if p := os.Getenv("TGAPI_ENDPOINT"); p != "" {
		ep = p
	}
	return ep + "/bot%s/" + method
}

func tgAPIPathForBot(bot *tgbotapi.BotAPI, method string) string {
	if bot != nil {
		if endpoint := bot.APIEndpoint(); endpoint != "" {
			return fmt.Sprintf(endpoint, bot.Token, method)
		}
	}
	return fmt.Sprintf(tgAPIPath(method), bot.Token)
}

func telegramRequestError(method string, err error) error {
	if err == nil {
		return nil
	}
	// Preserve EOF/timeout/circuit details for retry classification and operator
	// diagnosis, while still removing the bot token from URL-bearing errors.
	return fmt.Errorf("telegram %s request failed: %s", method, SanitizeError(err))
}

var telegramTokenURL = regexp.MustCompile(`(?i)(https?://[^\s"']+/bot)[^/\s"']+`)

// SanitizeError removes Telegram bot tokens from third-party client errors
// before they reach operational logs.  The Bot API library includes the full
// request URL in some network errors, while the URL necessarily contains the
// credential.  Keep the rest of the message (EOF/timeout/status) for diagnosis.
func SanitizeError(err error) string {
	if err == nil {
		return ""
	}
	return telegramTokenURL.ReplaceAllString(err.Error(), `${1}REDACTED`)
}

// IsTransientError reports whether a Telegram transport failure is safe to
// retry.  Callers use it for bounded synchronous operations such as appeals;
// durable action workers have the same policy plus their own backoff/age
// limits.
func IsTransientError(err error) bool {
	s := strings.ToLower(SanitizeError(err))
	for _, marker := range []string{
		"request failed", "timeout", "deadline", "context canceled", "eof",
		"connection reset", "broken pipe", "temporary", "internal server",
		"too many requests", "circuit open", "status code 5",
	} {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

const synchronousRequestAttempts = 2

func operationName(operations []string, fallback string) string {
	if len(operations) > 0 && strings.TrimSpace(operations[0]) != "" {
		return strings.TrimSpace(operations[0])
	}
	return fallback
}

// Request is the single boundary for synchronous Telegram Chattable calls.
// It keeps BotAPI errors sanitized and gives callers a stable operation label
// without misclassifying Telegram permission rejections as network failures.
func Request(bot *tgbotapi.BotAPI, config tgbotapi.Chattable, operations ...string) (*tgbotapi.APIResponse, error) {
	if bot == nil || config == nil {
		return nil, fmt.Errorf("telegram %s: bot or request is nil", operationName(operations, "request"))
	}
	response, err := bot.Request(config)
	if err != nil {
		return response, fmt.Errorf("telegram %s: %s", operationName(operations, "request"), SanitizeError(err))
	}
	return response, nil
}

// RequestWithRetry retries only transient synchronous operations. It is meant
// for idempotent reads/edits/deletes/leave calls; non-idempotent sends stay on
// the bounded send queue and are never blindly duplicated here.
func RequestWithRetry(bot *tgbotapi.BotAPI, config tgbotapi.Chattable, operations ...string) (*tgbotapi.APIResponse, error) {
	var lastErr error
	for attempt := 0; attempt < synchronousRequestAttempts; attempt++ {
		response, err := Request(bot, config, operations...)
		if err == nil || !IsTransientError(err) || attempt == synchronousRequestAttempts-1 {
			return response, err
		}
		lastErr = err
		time.Sleep(time.Duration(attempt+1) * 250 * time.Millisecond)
	}
	return nil, lastErr
}

// Send is the synchronous send boundary used by low-frequency UI paths. The
// method intentionally performs one attempt; retrying a successful send whose
// response was lost can duplicate a user-visible message. Burst/notification
// paths should use EnqueueText or SafeSendWithAutoDelete instead.
func Send(bot *tgbotapi.BotAPI, message tgbotapi.Chattable, operations ...string) (tgbotapi.Message, error) {
	if bot == nil || message == nil {
		return tgbotapi.Message{}, fmt.Errorf("telegram %s: bot or message is nil", operationName(operations, "send_message"))
	}
	sent, err := bot.Send(message)
	if err != nil {
		return tgbotapi.Message{}, fmt.Errorf("telegram %s: %s", operationName(operations, "send_message"), SanitizeError(err))
	}
	return sent, nil
}

// GetMe, GetChatMember, GetChatAdministrators and GetChat keep identity and
// group metadata calls on the same bounded/sanitized boundary as mutations.
func GetMe(bot *tgbotapi.BotAPI) (tgbotapi.User, error) {
	var result tgbotapi.User
	var lastErr error
	for attempt := 0; attempt < synchronousRequestAttempts; attempt++ {
		if bot == nil {
			return result, errors.New("telegram getMe: bot is nil")
		}
		result, lastErr = bot.GetMe()
		if lastErr == nil || !IsTransientError(lastErr) || attempt == synchronousRequestAttempts-1 {
			if lastErr != nil {
				lastErr = fmt.Errorf("telegram getMe: %s", SanitizeError(lastErr))
			}
			return result, lastErr
		}
		time.Sleep(time.Duration(attempt+1) * 250 * time.Millisecond)
	}
	return result, fmt.Errorf("telegram getMe: %s", SanitizeError(lastErr))
}

func GetChatMember(bot *tgbotapi.BotAPI, config tgbotapi.GetChatMemberConfig) (tgbotapi.ChatMember, error) {
	var result tgbotapi.ChatMember
	var lastErr error
	for attempt := 0; attempt < synchronousRequestAttempts; attempt++ {
		if bot == nil {
			return result, errors.New("telegram getChatMember: bot is nil")
		}
		result, lastErr = bot.GetChatMember(config)
		if lastErr == nil || !IsTransientError(lastErr) || attempt == synchronousRequestAttempts-1 {
			if lastErr != nil {
				lastErr = fmt.Errorf("telegram getChatMember: %s", SanitizeError(lastErr))
			}
			return result, lastErr
		}
		time.Sleep(time.Duration(attempt+1) * 250 * time.Millisecond)
	}
	return result, fmt.Errorf("telegram getChatMember: %s", SanitizeError(lastErr))
}

func GetChatAdministrators(bot *tgbotapi.BotAPI, config tgbotapi.ChatAdministratorsConfig) ([]tgbotapi.ChatMember, error) {
	var result []tgbotapi.ChatMember
	var lastErr error
	for attempt := 0; attempt < synchronousRequestAttempts; attempt++ {
		if bot == nil {
			return result, errors.New("telegram getChatAdministrators: bot is nil")
		}
		result, lastErr = bot.GetChatAdministrators(config)
		if lastErr == nil || !IsTransientError(lastErr) || attempt == synchronousRequestAttempts-1 {
			if lastErr != nil {
				lastErr = fmt.Errorf("telegram getChatAdministrators: %s", SanitizeError(lastErr))
			}
			return result, lastErr
		}
		time.Sleep(time.Duration(attempt+1) * 250 * time.Millisecond)
	}
	return result, fmt.Errorf("telegram getChatAdministrators: %s", SanitizeError(lastErr))
}

func GetChat(bot *tgbotapi.BotAPI, config tgbotapi.ChatInfoConfig) (tgbotapi.Chat, error) {
	var result tgbotapi.Chat
	var lastErr error
	for attempt := 0; attempt < synchronousRequestAttempts; attempt++ {
		if bot == nil {
			return result, errors.New("telegram getChat: bot is nil")
		}
		result, lastErr = bot.GetChat(config)
		if lastErr == nil || !IsTransientError(lastErr) || attempt == synchronousRequestAttempts-1 {
			if lastErr != nil {
				lastErr = fmt.Errorf("telegram getChat: %s", SanitizeError(lastErr))
			}
			return result, lastErr
		}
		time.Sleep(time.Duration(attempt+1) * 250 * time.Millisecond)
	}
	return result, fmt.Errorf("telegram getChat: %s", SanitizeError(lastErr))
}

// PermissionsMap 用于构建可包含 false 值的权限 JSON
// go-telegram-bot-api 的 ChatPermissions 用 bool+omitempty 导致 false 被忽略
type PermissionsMap map[string]bool

// MutePermissions 完全禁言权限
func MutePermissions() PermissionsMap {
	return PermissionsMap{
		"can_send_messages":         false,
		"can_send_media_messages":   false,
		"can_send_polls":            false,
		"can_send_other_messages":   false,
		"can_add_web_page_previews": false,
		"can_change_info":           false,
		"can_invite_users":          false,
		"can_pin_messages":          false,
	}
}

// UnmutePermissions 解除禁言（允许正常发言）
func UnmutePermissions() PermissionsMap {
	return PermissionsMap{
		"can_send_messages":         true,
		"can_send_media_messages":   true,
		"can_send_polls":            true,
		"can_send_other_messages":   true,
		"can_add_web_page_previews": true,
		"can_change_info":           false,
		"can_invite_users":          true,
		"can_pin_messages":          false,
	}
}

// IsChatAdmin performs a bounded one-off getChatMember lookup for callers that
// explicitly need a fresh identity check. The moderation hot path uses its
// weekly-scan cache instead; callers must choose the appropriate action when
// this low-frequency lookup cannot confirm identity.
func IsChatAdmin(bot *tgbotapi.BotAPI, chatID, userID int64) (isAdmin, ok bool) {
	if bot == nil {
		return false, false
	}
	payload := map[string]interface{}{"chat_id": chatID, "user_id": userID}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, tgAPIPathForBot(bot, "getChatMember"), bytes.NewReader(body))
	if err != nil {
		return false, false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := profileClient.Do(req)
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()
	var result struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
		Result      struct {
			Status string `json:"status"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil || !result.OK {
		return false, false
	}
	return result.Result.Status == "creator" || result.Result.Status == "administrator", true
}

// RestrictUser 使用原生 HTTP 请求限制用户（避免 go-telegram-bot-api 的 omitempty 问题）
func RestrictUser(bot *tgbotapi.BotAPI, chatID, userID int64, perms PermissionsMap) error {
	return restrictUser(bot, chatID, userID, perms, 0)
}

// RestrictUserUntil 限制用户到指定时间（unix 秒），到期后 Telegram 自动恢复
func RestrictUserUntil(bot *tgbotapi.BotAPI, chatID, userID int64, perms PermissionsMap, until int64) error {
	return restrictUser(bot, chatID, userID, perms, until)
}

func restrictUser(bot *tgbotapi.BotAPI, chatID, userID int64, perms PermissionsMap, until int64) error {
	payload := map[string]interface{}{
		"chat_id":     chatID,
		"user_id":     userID,
		"permissions": perms,
	}
	if until > 0 {
		payload["until_date"] = until
	}

	body, _ := json.Marshal(payload)

	req, err := http.NewRequest(
		"POST",
		tgAPIPathForBot(bot, "restrictChatMember"),
		strings.NewReader(string(body)),
	)
	if err != nil {
		return telegramRequestError("restrictChatMember", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := apiClient.Do(req)
	if err != nil {
		return telegramRequestError("restrictChatMember", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	var result struct {
		Ok          bool   `json:"ok"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(respBody, &result); err != nil {
		return fmt.Errorf("解析响应失败: %w", err)
	}
	if !result.Ok {
		return fmt.Errorf("%s", result.Description)
	}
	return nil
}

// BanUser 使用原生 HTTP 请求封禁用户
func BanUser(bot *tgbotapi.BotAPI, chatID, userID int64) error {
	payload := map[string]interface{}{
		"chat_id": chatID,
		"user_id": userID,
	}

	body, _ := json.Marshal(payload)

	req, err := http.NewRequest(
		"POST",
		tgAPIPathForBot(bot, "banChatMember"),
		strings.NewReader(string(body)),
	)
	if err != nil {
		return telegramRequestError("banChatMember", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := apiClient.Do(req)
	if err != nil {
		return telegramRequestError("banChatMember", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	var result struct {
		Ok          bool   `json:"ok"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(respBody, &result); err != nil {
		return fmt.Errorf("解析响应失败: %w", err)
	}
	if !result.Ok {
		return fmt.Errorf("%s", result.Description)
	}
	return nil
}

// UnbanUser 使用原生 HTTP 请求解封用户
func UnbanUser(bot *tgbotapi.BotAPI, chatID, userID int64) error {
	payload := map[string]interface{}{
		"chat_id":        chatID,
		"user_id":        userID,
		"only_if_banned": true,
	}

	body, _ := json.Marshal(payload)

	req, err := http.NewRequest(
		"POST",
		tgAPIPathForBot(bot, "unbanChatMember"),
		strings.NewReader(string(body)),
	)
	if err != nil {
		return telegramRequestError("unbanChatMember", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := apiClient.Do(req)
	if err != nil {
		return telegramRequestError("unbanChatMember", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	var result struct {
		Ok          bool   `json:"ok"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(respBody, &result); err != nil {
		return fmt.Errorf("解析响应失败: %w", err)
	}
	if !result.Ok {
		return fmt.Errorf("%s", result.Description)
	}
	return nil
}

// AutoDelete 在 delay 后自动删除消息
func AutoDelete(bot *tgbotapi.BotAPI, chatID int64, messageID int, delay time.Duration) {
	// All bot-message cleanup goes through the durable outbox. The old
	// per-message goroutine was lost on restart and made one network request per
	// warning, which amplified Telegram proxy failures under a burst.
	TrackBotMessage(bot, chatID, messageID, delay, DeleteReasonBotMessage)
}

// SendWithAutoDelete 发送消息并自动删除
func SendWithAutoDelete(bot *tgbotapi.BotAPI, msg tgbotapi.Chattable, delay time.Duration) (*tgbotapi.Message, error) {
	sent, err := Send(bot, msg, "send_message")
	if err != nil {
		return nil, err
	}
	AutoDelete(bot, sent.Chat.ID, sent.MessageID, delay)
	return &sent, nil
}

// ReplyWithAutoDelete 回复消息并自动删除
func ReplyWithAutoDelete(bot *tgbotapi.BotAPI, chatID int64, text string, replyToID int, delay time.Duration) (*tgbotapi.Message, error) {
	msg := tgbotapi.NewMessage(chatID, text)
	msg.ReplyToMessageID = replyToID
	return SendWithAutoDelete(bot, msg, delay)
}

// SafeSend 安全发送消息，忽略聊不到的错误
func SafeSend(bot *tgbotapi.BotAPI, msg tgbotapi.Chattable) *tgbotapi.Message {
	sent, err := Send(bot, msg, "send_message")
	if err != nil {
		log.Printf("[SafeSend] 发送失败: %s", SanitizeError(err))
		return nil
	}
	return &sent
}

// SafeAnswerCallback 安全回答回调
func SafeAnswerCallback(bot *tgbotapi.BotAPI, callbackID string, text string) {
	if err := AnswerCallback(bot, callbackID, text); err != nil {
		log.Printf("[回调应答] 失败: %s", SanitizeError(err))
	}
}

// AnswerCallback acknowledges a Telegram callback with a short, isolated
// timeout. It is intentionally separate from the long-running vote/action
// path, so a flaky upstream cannot make the button appear frozen for 30s.
func AnswerCallback(bot *tgbotapi.BotAPI, callbackID string, text string) error {
	if bot == nil || strings.TrimSpace(callbackID) == "" {
		return errors.New("invalid callback")
	}
	var lastErr error
	for attempt := 0; attempt < callbackAttempts; attempt++ {
		startedAt := time.Now()
		if err := answerCallbackOnce(bot, callbackID, text); err == nil {
			return nil
		} else {
			lastErr = err
		}
		// R137：慢失败（已耗时 >3s）重试只会让 Telegram 判定 query 过期，
		// 徒增延迟；只在"快速失败"（连接被重置/EOF）时重试一次。
		if time.Since(startedAt) > 3*time.Second {
			break
		}
		if attempt+1 < callbackAttempts {
			// Transparent proxies occasionally drop the first short request. A
			// single delayed retry is enough to recover without holding the
			// callback lane behind a long Telegram timeout.
			time.Sleep(120 * time.Millisecond)
		}
	}
	return lastErr
}

func answerCallbackOnce(bot *tgbotapi.BotAPI, callbackID, text string) error {
	body, _ := json.Marshal(map[string]string{"callback_query_id": callbackID, "text": text})
	req, err := http.NewRequest(http.MethodPost, tgAPIPathForBot(bot, "answerCallbackQuery"), bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build callback request: %s", SanitizeError(err))
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := callbackClient.Do(req)
	if err != nil {
		// Keep the transport/circuit/timeout cause. The old generic error made
		// an upstream EOF indistinguishable from a Telegram API rejection.
		return fmt.Errorf("telegram callback request failed: %s", SanitizeError(err))
	}
	defer resp.Body.Close()
	var result struct {
		OK          bool   `json:"ok"`
		ErrorCode   int    `json:"error_code"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return fmt.Errorf("telegram callback response invalid: %s", SanitizeError(err))
	}
	if !result.OK || resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		detail := strings.TrimSpace(result.Description)
		if detail == "" {
			if result.ErrorCode > 0 {
				detail = fmt.Sprintf("error code %d", result.ErrorCode)
			} else {
				detail = fmt.Sprintf("http status %d", resp.StatusCode)
			}
		}
		return fmt.Errorf("telegram callback rejected: %s", SanitizeError(errors.New(detail)))
	}
	return nil
}

// EditMessageReplyMarkup updates a vote card without waiting on the generic
// BotAPI client timeout. It is deliberately isolated from the action queue's
// moderation side effects so a failed visual refresh never loses the vote.
func EditMessageReplyMarkup(bot *tgbotapi.BotAPI, chatID int64, messageID int, markup tgbotapi.InlineKeyboardMarkup) error {
	if bot == nil || chatID == 0 || messageID <= 0 {
		return errors.New("invalid message markup request")
	}
	body, _ := json.Marshal(map[string]interface{}{
		"chat_id":      chatID,
		"message_id":   messageID,
		"reply_markup": markup,
	})
	req, err := http.NewRequest(http.MethodPost, tgAPIPathForBot(bot, "editMessageReplyMarkup"), bytes.NewReader(body))
	if err != nil {
		return errors.New("build message markup request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := apiClient.Do(req)
	if err != nil {
		return fmt.Errorf("telegram edit message markup request failed: %s", SanitizeError(err))
	}
	defer resp.Body.Close()
	var result struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return errors.New("invalid telegram edit message markup response")
	}
	if result.OK || strings.Contains(strings.ToLower(result.Description), "message is not modified") {
		return nil
	}
	return fmt.Errorf("telegram edit message markup rejected: %s", strings.TrimSpace(result.Description))
}
