package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

const providerBodyLimit = 1 << 20

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// Images 可选的图片 data URL 列表（多模态）。非空时 content 序列化为
	// OpenAI 兼容的 parts 数组（text + image_url），否则保持纯字符串。
	Images []string `json:"-"`
}

// MarshalJSON 在无图片时保持 {role,content} 字符串形状；有图片时把 content
// 转成 [{type:text},{type:image_url,...}] parts，网关（newapi/openai-compatible）直接识别。
func (m Message) MarshalJSON() ([]byte, error) {
	if len(m.Images) == 0 {
		type plain struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}
		return json.Marshal(plain{Role: m.Role, Content: m.Content})
	}
	parts := make([]map[string]any, 0, len(m.Images)+1)
	parts = append(parts, map[string]any{"type": "text", "text": m.Content})
	for _, img := range m.Images {
		parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": img}})
	}
	return json.Marshal(map[string]any{"role": m.Role, "content": parts})
}

type CompletionRequest struct {
	RouteID     string     `json:"routeId,omitempty"`
	HarnessID   string     `json:"harnessId,omitempty"`
	ChannelID   string     `json:"channelId,omitempty"`
	ModelID     string     `json:"modelId,omitempty"`
	Fallback    []ModelRef `json:"fallback,omitempty"`
	Messages    []Message  `json:"messages"`
	MaxTokens   int        `json:"maxTokens,omitempty"`
	Temperature *float64   `json:"temperature,omitempty"`
}

type CompletionResult struct {
	ChannelID string `json:"channelId"`
	ModelID   string `json:"modelId"`
	Content   string `json:"content"`
	Fallback  bool   `json:"fallback"`
}

type CompletionAttempt struct {
	ChannelID string `json:"-"`
	ModelID   string `json:"-"`
	Reason    string `json:"-"`
}

type CompletionError struct{ Attempts []CompletionAttempt }

func (e *CompletionError) Error() string {
	if len(e.Attempts) == 0 {
		return "模型服务暂时不可用，请检查渠道配置或稍后重试"
	}
	return "模型服务均不可用，请检查渠道配置或稍后重试"
}

type CompletionRequestError struct{ message string }

func (e *CompletionRequestError) Error() string { return e.message }

var providerHTTPClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true, ForceAttemptHTTP2: false}, Timeout: 125 * time.Second}

type modelsResponse struct {
	Data   []modelItem `json:"data"`
	Models []modelItem `json:"models"`
}

type modelItem struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	OwnedBy       string   `json:"owned_by"`
	Capabilities  []string `json:"capabilities"`
	ContextWindow int      `json:"context_window"`
}

func discoverChannel(ctx context.Context, channel Channel) ([]Catalog, error) {
	endpoint := strings.TrimRight(strings.TrimSpace(channel.BaseURL), "/")
	if strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint = strings.TrimSuffix(endpoint, "/chat/completions")
	}
	endpoint += "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.New("模型渠道地址无效")
	}
	req.Header.Set("Accept", "application/json")
	if strings.TrimSpace(channel.APIKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(channel.APIKey))
	}
	resp, err := providerHTTPClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errors.New("模型目录获取超时")
		}
		return nil, errors.New("模型目录暂时不可用")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDiscoveryBodyBytes+1))
	if err != nil || len(body) > maxDiscoveryBodyBytes {
		return nil, errors.New("模型目录响应过大或读取失败")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("模型目录上游返回 HTTP %d", resp.StatusCode)
	}
	var payload modelsResponse
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, errors.New("模型目录格式无效")
	}
	items := payload.Data
	if len(items) == 0 {
		items = payload.Models
	}
	result := make([]Catalog, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		id := strings.TrimSpace(item.ID)
		if id == "" || seen[id] || len(result) >= maxModelsPerChannel {
			continue
		}
		seen[id] = true
		name := strings.TrimSpace(item.Name)
		if name == "" {
			name = id
		}
		result = append(result, Catalog{ChannelID: channel.ID, ID: id, Name: name, OwnedBy: strings.TrimSpace(item.OwnedBy), Capabilities: sanitizeCapabilities(item.Capabilities), ContextWindow: item.ContextWindow, Available: true, Source: "provider"})
	}
	if len(result) == 0 {
		return nil, errors.New("模型目录为空")
	}
	return result, nil
}

func sanitizeCapabilities(values []string) []string {
	if len(values) > 32 {
		values = values[:32]
	}
	result := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || len(value) > 64 || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}

func ValidateCompletionRequest(in CompletionRequest) error {
	if len(in.Messages) == 0 || len(in.Messages) > maxMessageCount {
		return &CompletionRequestError{message: fmt.Sprintf("模型消息数量应在 1-%d 条", maxMessageCount)}
	}
	if in.MaxTokens != 0 && (in.MaxTokens < minTokensLimit || in.MaxTokens > maxTokensLimit) {
		return &CompletionRequestError{message: fmt.Sprintf("模型最大输出应在 %d-%d token", minTokensLimit, maxTokensLimit)}
	}
	if in.Temperature != nil && (*in.Temperature < 0 || *in.Temperature > maxTemperature) {
		return &CompletionRequestError{message: fmt.Sprintf("模型温度应在 0-%d", maxTemperature)}
	}
	total := 0
	for _, message := range in.Messages {
		role := strings.ToLower(strings.TrimSpace(message.Role))
		if role != "system" && role != "user" && role != "assistant" {
			return &CompletionRequestError{message: "模型消息角色无效"}
		}
		if strings.TrimSpace(message.Content) == "" {
			return &CompletionRequestError{message: "模型消息内容不能为空"}
		}
		if len(message.Images) > maxImagesPerMessage {
			return &CompletionRequestError{message: fmt.Sprintf("单条模型消息图片不能超过 %d 张", maxImagesPerMessage)}
		}
		for _, img := range message.Images {
			if len(img) > maxImageURLChars {
				return &CompletionRequestError{message: fmt.Sprintf("模型消息图片不能超过 %dKB（base64）", maxImageURLChars>>10)}
			}
			if !strings.HasPrefix(img, "data:image/") {
				return &CompletionRequestError{message: "模型消息图片必须是 image data URL"}
			}
		}
		if len([]rune(message.Content)) > maxMessageRunes {
			return &CompletionRequestError{message: fmt.Sprintf("单条模型消息不能超过 %d 字", maxMessageRunes)}
		}
		total += len([]rune(message.Content))
	}
	if total > maxContextRunes {
		return &CompletionRequestError{message: fmt.Sprintf("模型上下文不能超过 %d 字", maxContextRunes)}
	}
	return nil
}

func Complete(ctx context.Context, in CompletionRequest) (CompletionResult, error) {
	if err := ValidateCompletionRequest(in); err != nil {
		return CompletionResult{}, err
	}
	if harnessID := strings.TrimSpace(in.HarnessID); harnessID != "" {
		harness, ok := GetHarness(harnessID)
		if !ok {
			return CompletionResult{}, &CompletionRequestError{message: "指定的 Harness 不存在"}
		}
		in = applyHarness(in, harness)
	}
	candidates, err := candidates(in)
	if err != nil {
		return CompletionResult{}, err
	}
	if len(candidates) == 0 {
		return CompletionResult{}, &CompletionError{}
	}
	runtimeCtx, cancel := context.WithTimeout(ctxOrBackground(ctx), 130*time.Second)
	defer cancel()
	isModerationLane := strings.TrimSpace(in.RouteID) == "moderation" || strings.TrimSpace(in.HarnessID) == "ban-judgement"
	release, err := acquireRuntimeFor(runtimeCtx, isModerationLane)
	if err != nil {
		return CompletionResult{}, err
	}
	defer release()
	requestID := nextRuntimeRequestID()
	attempts := make([]CompletionAttempt, 0, len(candidates))
	for index, ref := range candidates {
		if err := runtimeCtx.Err(); err != nil {
			attempts = append(attempts, CompletionAttempt{ChannelID: ref.ChannelID, ModelID: ref.ModelID, Reason: completionReason(err)})
			break
		}
		if circuitOpen(ref) {
			attempts = append(attempts, CompletionAttempt{ChannelID: ref.ChannelID, ModelID: ref.ModelID, Reason: "circuit_open"})
			continue
		}
		channel, ok := GetChannel(ref.ChannelID)
		if !ok || !channel.Enabled {
			attempts = append(attempts, CompletionAttempt{ChannelID: ref.ChannelID, ModelID: ref.ModelID, Reason: "channel_disabled"})
			continue
		}
		channel.APIKey = secretFor(ref.ChannelID)
		attemptTimeout := moderationAttemptTimeout(channel.TimeoutSeconds, isModerationLane, index, len(candidates))
		attemptCtx, cancelAttempt := context.WithTimeout(runtimeCtx, attemptTimeout)
		started := time.Now()
		content, requestErr := completeOnce(attemptCtx, channel, ref.ModelID, in)
		elapsedMs := time.Since(started).Milliseconds()
		cancelAttempt()
		if isModerationLane && elapsedMs >= moderationSlowWarnMs {
			log.Printf("[model-runtime] slow-attempt request=%s channel=%s model=%s latency=%dms err=%v", requestID, ref.ChannelID, ref.ModelID, elapsedMs, requestErr != nil)
		}
		if requestErr == nil {
			recordHealthSuccess(ref)
			if index > 0 {
				// Keep operational logs free of URL/key/body data.
				recordRuntimeFallback()
				log.Printf("[model-runtime] request=%s fallback channel=%s model=%s latency=%s", requestID, ref.ChannelID, ref.ModelID, time.Since(started).Round(time.Millisecond))
			}
			recordRuntimeSuccess()
			recordHarnessOutcome(in.HarnessID, ref.ModelID, elapsedMs, true, index > 0)
			return CompletionResult{ChannelID: ref.ChannelID, ModelID: ref.ModelID, Content: content, Fallback: index > 0}, nil
		}
		reason := completionReason(requestErr)
		recordHealthFailure(ref, requestErr)
		recordRuntimeReason(reason)
		attempts = append(attempts, CompletionAttempt{ChannelID: ref.ChannelID, ModelID: ref.ModelID, Reason: reason})
	}
	recordRuntimeFailure()
	recordHarnessOutcome(in.HarnessID, "", 0, false, false)
	return CompletionResult{}, &CompletionError{Attempts: attempts}
}

func applyHarness(in CompletionRequest, harness Harness) CompletionRequest {
	if strings.TrimSpace(in.RouteID) == "" && strings.TrimSpace(in.ChannelID) == "" && strings.TrimSpace(in.ModelID) == "" {
		in.RouteID = harness.RouteID
	}
	if in.MaxTokens == 0 {
		in.MaxTokens = harness.MaxTokens
	}
	if in.Temperature == nil {
		temperature := harness.Temperature
		in.Temperature = &temperature
	}
	in.Messages = withHarnessMessages(in.Messages, harness)
	return in
}

func withHarnessMessages(messages []Message, harness Harness) []Message {
	addition := make([]string, 0, 5)
	if prompt := strings.TrimSpace(harness.SystemPrompt); prompt != "" {
		addition = append(addition, "Harness 场景要求："+prompt)
	}
	if scope := strings.TrimSpace(harness.ContextScope); scope != "" {
		addition = append(addition, "允许使用的上下文范围："+scope+"。不要推断范围之外的信息。")
	}
	if len(harness.Tools) > 0 {
		addition = append(addition, "可用工具白名单："+strings.Join(harness.Tools, "、")+"。未接入工具时仅输出建议，不要假装已执行。")
	}
	if harness.RequireConfirmation {
		addition = append(addition, "受控动作要求确认：任何写入、发布、删除或影响全局的动作，都必须先输出计划并等待管理员明确确认。")
	}
	if schema := strings.TrimSpace(harness.OutputSchema); schema != "" {
		addition = append(addition, "输出格式约束："+schema)
	}
	if len(addition) == 0 {
		return append([]Message(nil), messages...)
	}
	out := append([]Message(nil), messages...)
	content := strings.Join(addition, "\n")
	for index := range out {
		if strings.EqualFold(strings.TrimSpace(out[index].Role), "system") {
			out[index].Content = strings.TrimSpace(out[index].Content) + "\n" + content
			return out
		}
	}
	return append([]Message{{Role: "system", Content: content}}, out...)
}

func candidates(in CompletionRequest) ([]ModelRef, error) {
	cfg := Snapshot()
	refs := make([]ModelRef, 0, len(cfg.Channels)+4)
	seen := map[string]bool{}
	add := func(ref ModelRef) {
		if ref.ChannelID == "" || ref.ModelID == "" {
			return
		}
		key := ref.ChannelID + "\x00" + ref.ModelID
		if !seen[key] {
			seen[key] = true
			refs = append(refs, ref)
		}
	}
	if routeID := strings.TrimSpace(in.RouteID); routeID != "" {
		found := false
		for _, route := range cfg.Routes {
			if route.ID != routeID {
				continue
			}
			found = true
			if !route.Enabled {
				return nil, &CompletionRequestError{message: "指定的模型路由未启用"}
			}
			if routeID == "moderation" || in.ModelID == "" || route.Primary.ModelID == in.ModelID {
				add(route.Primary)
			}
			if routeID != "moderation" {
				for _, ref := range route.Fallback {
					if in.ModelID == "" || ref.ModelID == in.ModelID {
						add(ref)
					}
				}
			}
			break
		}
		if !found {
			return nil, &CompletionRequestError{message: "指定的模型路由不存在"}
		}
	}
	if in.ChannelID != "" {
		channel, ok := GetChannel(in.ChannelID)
		if !ok {
			return nil, &CompletionRequestError{message: "指定的模型渠道不存在"}
		}
		if !channel.Enabled {
			return nil, &CompletionRequestError{message: "指定的模型渠道未启用"}
		}
		modelID := strings.TrimSpace(in.ModelID)
		if modelID == "" {
			modelID = channel.DefaultModel
		}
		add(ModelRef{ChannelID: channel.ID, ModelID: modelID})
		for _, ref := range in.Fallback {
			add(ref)
		}
		// An explicit channel is the preferred route, not a single point of
		// failure. Other enabled default models remain available as bounded
		// fallbacks unless the caller selected a route with its own chain.
		if strings.TrimSpace(in.RouteID) == "" {
			for _, fallback := range cfg.Channels {
				if fallback.Enabled && fallback.ID != channel.ID && fallback.DefaultModel != "" {
					add(ModelRef{ChannelID: fallback.ID, ModelID: fallback.DefaultModel})
				}
			}
		}
	}
	for _, ref := range in.Fallback {
		add(ref)
	}
	if len(refs) == 0 && in.ModelID != "" {
		for _, channel := range cfg.Channels {
			if channel.Enabled && (channel.DefaultModel == in.ModelID || catalogHas(cfg.Catalog, channel.ID, in.ModelID)) {
				add(ModelRef{ChannelID: channel.ID, ModelID: in.ModelID})
			}
		}
	}
	if len(refs) == 0 {
		primary := firstDefaultRef(cfg.Channels)
		add(primary)
		for _, channel := range cfg.Channels {
			if channel.Enabled && channel.DefaultModel != "" {
				add(ModelRef{ChannelID: channel.ID, ModelID: channel.DefaultModel})
			}
		}
	}
	return refs, nil
}

func secretFor(id string) string {
	state.RLock()
	defer state.RUnlock()
	return state.secrets[id]
}

func catalogHas(catalog []Catalog, channelID, modelID string) bool {
	for _, item := range catalog {
		if item.ChannelID == channelID && item.ID == modelID {
			return true
		}
	}
	return false
}

type providerRequest struct {
	Model              string          `json:"model"`
	Messages           []Message       `json:"messages"`
	MaxTokens          int             `json:"max_tokens,omitempty"`
	Temperature        *float64        `json:"temperature,omitempty"`
	ChatTemplateKwargs map[string]bool `json:"chat_template_kwargs,omitempty"`
	Stream             bool            `json:"stream"`
}

func completeOnce(ctx context.Context, channel Channel, modelID string, in CompletionRequest) (string, error) {
	endpoint := strings.TrimRight(strings.TrimSpace(channel.BaseURL), "/")
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/chat/completions"
	}
	maxTokens := in.MaxTokens
	if maxTokens == 0 {
		maxTokens = channel.MaxTokens
	}
	temperature := in.Temperature
	if temperature == nil {
		t := channel.Temperature
		temperature = &t
	}
	var chatTemplateKwargs map[string]bool
	// Qwen3.6 defaults to thinking mode. Moderation has a strict output-token
	// budget and expects a compact classification object; reasoning can consume
	// the entire budget and leave message.content empty. The formal gateway
	// supports this Qwen chat-template switch (verified against production).
	if strings.EqualFold(strings.TrimSpace(modelID), "qwen3.6-35b-a3b") {
		chatTemplateKwargs = map[string]bool{"enable_thinking": false}
	}
	raw, err := json.Marshal(providerRequest{Model: modelID, Messages: in.Messages, MaxTokens: maxTokens, Temperature: temperature, ChatTemplateKwargs: chatTemplateKwargs})
	if err != nil {
		return "", errors.New("生成模型请求失败")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", errors.New("模型渠道地址无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if strings.TrimSpace(channel.APIKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(channel.APIKey))
	}
	resp, err := providerHTTPClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", errors.New("模型请求超时")
		}
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return "", context.Canceled
		}
		return "", errors.New("模型上游暂时不可用")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, providerBodyLimit+1))
	if err != nil {
		return "", errors.New("读取模型响应失败")
	}
	if len(body) > providerBodyLimit {
		return "", errors.New("模型响应过大")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("模型上游返回 HTTP %d", resp.StatusCode)
	}
	return normalizeResponse(body)
}

func completionReason(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "超时") {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if strings.Contains(err.Error(), "HTTP") {
		return "http_error"
	}
	if strings.Contains(err.Error(), "格式") || strings.Contains(err.Error(), "内容") {
		return "invalid_response"
	}
	return "unavailable"
}

func normalizeResponse(body []byte) (string, error) {
	var root any
	if err := json.Unmarshal(body, &root); err != nil {
		return "", errors.New("模型响应格式无效")
	}
	object, ok := root.(map[string]any)
	if !ok {
		return "", errors.New("模型响应格式无效")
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
	return "", errors.New("模型返回空内容")
}

func textFromValue(value any) string {
	switch item := value.(type) {
	case string:
		return strings.TrimSpace(item)
	case []any:
		parts := make([]string, 0)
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
