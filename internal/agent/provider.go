package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const providerBodyLimit = 1 << 20

var providerHTTPClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true, ForceAttemptHTTP2: false}, Timeout: 125 * time.Second}

type chatRequest struct {
	Model       string    `json:"model"`
	Messages    []Message `json:"messages"`
	MaxTokens   int       `json:"max_tokens,omitempty"`
	Temperature *float64  `json:"temperature,omitempty"`
	Stream      bool      `json:"stream"`
}

func complete(ctx context.Context, svc Service, messages []chatMessage, maxTokens int) (string, error) {
	temperature := svc.Temperature
	return completeOnce(ctx, svc, messages, maxTokens, &temperature)
}

func completeOnce(ctx context.Context, svc Service, messages []Message, maxTokens int, temperature *float64) (string, error) {
	endpoint := strings.TrimRight(strings.TrimSpace(svc.BaseURL), "/")
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/chat/completions"
	}
	if maxTokens == 0 {
		maxTokens = svc.MaxTokens
	}
	if temperature == nil {
		t := svc.Temperature
		temperature = &t
	}
	payload := chatRequest{Model: svc.Model, Messages: messages, MaxTokens: maxTokens, Temperature: temperature}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", errors.New("生成 Agent 请求失败")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", errors.New("Agent 地址无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if strings.TrimSpace(svc.APIKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(svc.APIKey))
	}
	resp, err := providerHTTPClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", errors.New("Agent 请求超时")
		}
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return "", context.Canceled
		}
		return "", errors.New("Agent 上游暂时不可用")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, providerBodyLimit+1))
	if err != nil {
		return "", errors.New("读取 Agent 响应失败")
	}
	if len(body) > providerBodyLimit {
		return "", errors.New("Agent 响应过大")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("Agent 上游返回 HTTP %d", resp.StatusCode)
	}
	return normalizeProviderResponse(body)
}

// normalizeProviderResponse accepts the common OpenAI-compatible response
// variants used by reasoning gateways while deliberately ignoring hidden
// reasoning/tool-call fields when no final text is present.
func normalizeProviderResponse(body []byte) (string, error) {
	var root any
	if err := json.Unmarshal(body, &root); err != nil {
		return "", errors.New("Agent 响应格式无效")
	}
	object, ok := root.(map[string]any)
	if !ok {
		return "", errors.New("Agent 响应格式无效")
	}
	if choices, ok := object["choices"].([]any); ok {
		for _, rawChoice := range choices {
			choice, ok := rawChoice.(map[string]any)
			if !ok {
				continue
			}
			if message, ok := choice["message"].(map[string]any); ok {
				if text := textFromValue(message["content"]); text != "" {
					return text, nil
				}
				if text := textFromValue(message["output_text"]); text != "" {
					return text, nil
				}
			}
			for _, key := range []string{"text", "content", "output_text", "delta"} {
				if text := textFromValue(choice[key]); text != "" {
					return text, nil
				}
			}
		}
	}
	for _, key := range []string{"output_text", "output", "content", "text", "message"} {
		if text := textFromValue(object[key]); text != "" {
			return text, nil
		}
	}
	return "", errors.New("Agent 返回空内容")
}

func textFromValue(value any) string {
	switch item := value.(type) {
	case string:
		return strings.TrimSpace(item)
	case []any:
		var parts []string
		for _, part := range item {
			if text := textFromValue(part); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.TrimSpace(strings.Join(parts, "\n"))
	case map[string]any:
		typ, _ := item["type"].(string)
		switch strings.ToLower(strings.TrimSpace(typ)) {
		case "reasoning", "reasoning_content", "thinking", "tool_call", "tool_use", "function_call":
			return ""
		}
		for _, key := range []string{"text", "content", "output_text"} {
			if text := textFromValue(item[key]); text != "" {
				return text
			}
		}
	}
	return ""
}

func testService(ctx context.Context, svc Service) (string, error) {
	if svc.TimeoutSeconds > 10 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	text, err := complete(ctx, svc, []chatMessage{{Role: "user", Content: "你好，请只回复：连接成功"}}, 32)
	if err != nil {
		return "", err
	}
	return text, nil
}
