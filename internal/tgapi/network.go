package tgapi

// Telegram 网络层：集中处理 Bot API 的可达性、有限重试和画像请求状态。
//
// 规则引擎不能把“网络没有拿到资料”当成“资料为空”。本文件只负责网络与
// Telegram API 响应的状态，不参与内容评分；调用方根据返回状态决定是否需要
// 保守复核。这样网络抖动不会污染规则分数，也不会被规则链静默吞掉。

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

type NetworkState string

const (
	NetworkUnknown        NetworkState = "unknown"
	NetworkHealthy        NetworkState = "healthy"
	NetworkDegraded       NetworkState = "degraded"
	NetworkUnavailable    NetworkState = "unavailable"
	profileMaxAttempts                 = 2
	profileLookupTimeout               = 3 * time.Second
	profileAttemptTimeout              = 2100 * time.Millisecond
	profileRetryDelay                  = 120 * time.Millisecond
	profileResponseLimit               = 64 << 10
)

// NetworkMethodSnapshot 是单个 Telegram API 方法的可达性状态。
// 例如 getUpdates 正常而 getChat 超时，不能用前者覆盖后者的故障。
type NetworkMethodSnapshot struct {
	State               NetworkState `json:"state"`
	ConsecutiveFailures int          `json:"consecutiveFailures"`
	LastSuccessAt       string       `json:"lastSuccessAt,omitempty"`
	LastFailureAt       string       `json:"lastFailureAt,omitempty"`
	LastError           string       `json:"lastError,omitempty"`
}

// NetworkSnapshot 是运维侧可读的 Telegram 网络状态；LastError 已脱敏。
// Methods 保存按 API 方法拆分的状态，避免“某个发送请求成功”把 getChat
// 的画像网络故障伪装成全局健康。
type NetworkSnapshot struct {
	State               NetworkState                     `json:"state"`
	ConsecutiveFailures int                              `json:"consecutiveFailures"`
	LastMethod          string                           `json:"lastMethod,omitempty"`
	LastFailureMethod   string                           `json:"lastFailureMethod,omitempty"`
	LastSuccessAt       string                           `json:"lastSuccessAt,omitempty"`
	LastFailureAt       string                           `json:"lastFailureAt,omitempty"`
	LastError           string                           `json:"lastError,omitempty"`
	Methods             map[string]NetworkMethodSnapshot `json:"methods,omitempty"`
}

var telegramNetwork = struct {
	sync.RWMutex
	snapshot NetworkSnapshot
}{snapshot: NetworkSnapshot{State: NetworkUnknown, Methods: map[string]NetworkMethodSnapshot{}}}

// ObserveTelegramNetwork records the transport-level reachability state. It is
// intentionally separate from content moderation and from the business metrics
// counters: a reachable Telegram API rejection is not a network outage.
func ObserveTelegramNetwork(method string, status int, err error) {
	method = strings.TrimSpace(method)
	if method == "" {
		method = "unknown"
	}
	now := time.Now().UTC()
	failed := err != nil || status == 0 || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError

	telegramNetwork.Lock()
	defer telegramNetwork.Unlock()
	s := telegramNetwork.snapshot
	if s.Methods == nil {
		s.Methods = map[string]NetworkMethodSnapshot{}
	}
	methodSnapshot := s.Methods[method]
	s.LastMethod = method
	if !failed {
		methodSnapshot.State = NetworkHealthy
		methodSnapshot.ConsecutiveFailures = 0
		methodSnapshot.LastSuccessAt = now.Format(time.RFC3339Nano)
		methodSnapshot.LastError = ""
		s.LastSuccessAt = methodSnapshot.LastSuccessAt
	} else {
		methodSnapshot.ConsecutiveFailures++
		if methodSnapshot.ConsecutiveFailures >= 3 {
			methodSnapshot.State = NetworkUnavailable
		} else {
			methodSnapshot.State = NetworkDegraded
		}
		methodSnapshot.LastFailureAt = now.Format(time.RFC3339Nano)
		if err != nil {
			methodSnapshot.LastError = truncateNetworkError(SanitizeError(err))
		} else {
			methodSnapshot.LastError = fmt.Sprintf("HTTP %d", status)
		}
		s.LastFailureAt = methodSnapshot.LastFailureAt
		s.LastError = methodSnapshot.LastError
		s.LastFailureMethod = method
	}
	s.Methods[method] = methodSnapshot
	s.ConsecutiveFailures = maxNetworkFailures(s.Methods)
	s.State = aggregateNetworkState(s.Methods)
	telegramNetwork.snapshot = s
}

func maxNetworkFailures(methods map[string]NetworkMethodSnapshot) int {
	max := 0
	for _, method := range methods {
		if method.ConsecutiveFailures > max {
			max = method.ConsecutiveFailures
		}
	}
	return max
}

func aggregateNetworkState(methods map[string]NetworkMethodSnapshot) NetworkState {
	if len(methods) == 0 {
		return NetworkUnknown
	}
	degraded := false
	for _, method := range methods {
		switch method.State {
		case NetworkUnavailable:
			return NetworkUnavailable
		case NetworkDegraded:
			degraded = true
		}
	}
	if degraded {
		return NetworkDegraded
	}
	return NetworkHealthy
}

func truncateNetworkError(s string) string {
	const maxLen = 240
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…"
}

// TelegramNetworkSnapshot returns a copy suitable for diagnostics or a control
// endpoint. It does not expose tokens or request bodies.
func TelegramNetworkSnapshot() NetworkSnapshot {
	telegramNetwork.RLock()
	s := telegramNetwork.snapshot
	telegramNetwork.RUnlock()
	if s.Methods != nil {
		methods := make(map[string]NetworkMethodSnapshot, len(s.Methods))
		for method, snapshot := range s.Methods {
			methods[method] = snapshot
		}
		s.Methods = methods
	}
	return s
}

// ChatInfoStatus distinguishes a usable Telegram response from a network or
// protocol failure. Profile consumers must not treat non-resolved as an empty
// profile.
type ChatInfoStatus string

const (
	ChatInfoResolved    ChatInfoStatus = "resolved"
	ChatInfoUnavailable ChatInfoStatus = "unavailable"
	ChatInfoRejected    ChatInfoStatus = "rejected"
)

type ChatInfoResult struct {
	Bio                  string         `json:"-"`
	PersonalChatTitle    string         `json:"-"`
	PersonalChatUsername string         `json:"-"`
	CreatedAt            int64          `json:"-"`
	Status               ChatInfoStatus `json:"status"`
	Attempts             int            `json:"attempts"`
	Error                string         `json:"error,omitempty"`
}

// profileClient is the single bounded client for low-frequency profile and
// membership lookups. The retry policy below is deliberately bounded by a
// total deadline so it cannot hold a moderation worker indefinitely.
var profileClient = &http.Client{
	Timeout: profileLookupTimeout,
	Transport: InstrumentTransport(&http.Transport{
		DisableKeepAlives: true,
		ForceAttemptHTTP2: false,
		TLSNextProto:      map[string]func(string, *tls.Conn) http.RoundTripper{},
	}),
}

// GetChatInfoDetailed fetches the public profile through the shared Telegram
// network policy. A quick transient EOF/5xx gets one bounded retry; a timeout
// consumes the remaining budget and is returned as unavailable. The caller can
// therefore distinguish “no bio” from “bio could not be fetched”.
func GetChatInfoDetailed(bot *tgbotapi.BotAPI, userID int64) ChatInfoResult {
	if bot == nil {
		return ChatInfoResult{Status: ChatInfoUnavailable, Error: "bot unavailable"}
	}
	url := tgAPIPathForBot(bot, "getChat") + fmt.Sprintf("?chat_id=%d", userID)
	ctx, cancel := context.WithTimeout(context.Background(), profileLookupTimeout)
	defer cancel()

	var lastErr error
	lastStatus := 0
	attempts := 0
	for attempt := 1; attempt <= profileMaxAttempts; attempt++ {
		attempts = attempt
		remaining := time.Until(deadlineFromContext(ctx))
		if remaining <= 0 {
			break
		}
		budget := remaining
		if budget > profileAttemptTimeout {
			budget = profileAttemptTimeout
		}
		attemptCtx, attemptCancel := context.WithTimeout(ctx, budget)
		req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, url, nil)
		if err != nil {
			attemptCancel()
			return ChatInfoResult{Status: ChatInfoUnavailable, Attempts: attempt, Error: truncateNetworkError(SanitizeError(err))}
		}
		resp, err := profileClient.Do(req)
		attemptCancel()
		if err != nil {
			lastErr = err
			if attempt < profileMaxAttempts && waitForProfileRetry(ctx) {
				continue
			}
			break
		}
		lastStatus = resp.StatusCode
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, profileResponseLimit))
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			if attempt < profileMaxAttempts && waitForProfileRetry(ctx) {
				continue
			}
			break
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError {
			lastErr = fmt.Errorf("telegram getChat HTTP %d", resp.StatusCode)
			if attempt < profileMaxAttempts && waitForProfileRetry(ctx) {
				continue
			}
			break
		}
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			return ChatInfoResult{Status: ChatInfoRejected, Attempts: attempt, Error: truncateNetworkError(string(body))}
		}

		var result struct {
			OK          bool   `json:"ok"`
			Description string `json:"description"`
			Result      struct {
				Bio          string `json:"bio"`
				Date         int64  `json:"date"`
				PersonalChat *struct {
					Title    string `json:"title"`
					Username string `json:"username"`
					Type     string `json:"type"`
				} `json:"personal_chat"`
			} `json:"result"`
		}
		if err := json.Unmarshal(body, &result); err != nil {
			return ChatInfoResult{Status: ChatInfoRejected, Attempts: attempt, Error: truncateNetworkError(err.Error())}
		}
		if !result.OK {
			detail := strings.TrimSpace(result.Description)
			if detail == "" {
				detail = fmt.Sprintf("telegram getChat rejected (HTTP %d)", resp.StatusCode)
			}
			return ChatInfoResult{Status: ChatInfoRejected, Attempts: attempt, Error: truncateNetworkError(detail)}
		}
		pcTitle := ""
		pcUsername := ""
		if result.Result.PersonalChat != nil {
			pcTitle = strings.TrimSpace(result.Result.PersonalChat.Title)
			pcUsername = strings.TrimSpace(result.Result.PersonalChat.Username)
		}
		return ChatInfoResult{
			Bio:                  strings.TrimSpace(result.Result.Bio),
			PersonalChatTitle:    pcTitle,
			PersonalChatUsername: pcUsername,
			CreatedAt:            result.Result.Date,
			Status:               ChatInfoResolved,
			Attempts:             attempt,
		}
	}

	status := ChatInfoUnavailable
	errText := "profile request unavailable"
	if lastErr != nil {
		errText = truncateNetworkError(SanitizeError(lastErr))
	} else if lastStatus > 0 {
		errText = fmt.Sprintf("telegram getChat HTTP %d", lastStatus)
	}
	log.Printf("[tgapi/profile] getChat(%d) unavailable after %d attempt(s): %s", userID, attempts, errText)
	return ChatInfoResult{Status: status, Attempts: attempts, Error: errText}
}

func deadlineFromContext(ctx context.Context) time.Time {
	deadline, ok := ctx.Deadline()
	if !ok {
		return time.Now().Add(profileLookupTimeout)
	}
	return deadline
}

func waitForProfileRetry(ctx context.Context) bool {
	t := time.NewTimer(profileRetryDelay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// GetChatBio preserves the original compact API for callers that only need the
// resolved bio. Detailed callers should use GetChatInfoDetailed.
func GetChatBio(bot *tgbotapi.BotAPI, userID int64) (string, bool) {
	result := GetChatInfoDetailed(bot, userID)
	return result.Bio, result.Status == ChatInfoResolved
}

// GetChatInfo preserves the original API while keeping the detailed status in
// the network/profile module for new callers.
func GetChatInfo(bot *tgbotapi.BotAPI, userID int64) (bio string, createdAt int64, ok bool) {
	result := GetChatInfoDetailed(bot, userID)
	return result.Bio, result.CreatedAt, result.Status == ChatInfoResolved
}
