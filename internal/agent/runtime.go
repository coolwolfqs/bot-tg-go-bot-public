package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"tg-go-bot/internal/model"
)

const (
	maxCompletionMessages     = 48
	maxCompletionMessageRunes = 30000
	maxCompletionTotalRunes   = 120000
	maxCompletionDuration     = 130 * time.Second
)

// Message is the provider-neutral chat message used by every Agent caller.
// Keeping it in this package prevents Telegram and the 8099 adapter from
// inventing separate request contracts.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatMessage = Message

type CompletionRequest struct {
	// ScenarioID is the new global entry contract. ProfileID is a temporary
	// alias for pre-R81 callers; neither field contains a group identifier.
	ScenarioID     string         `json:"scenarioId,omitempty"`
	ProfileID      string         `json:"profileId,omitempty"`
	ServiceID      string         `json:"serviceId,omitempty"` // compatibility: model channel id only
	RuntimeContext RuntimeContext `json:"runtimeContext,omitempty"`
	Messages       []Message      `json:"messages"`
	MaxTokens      int            `json:"maxTokens,omitempty"`
	Temperature    *float64       `json:"temperature,omitempty"`
}

type RuntimeContext struct {
	ChatID    int64             `json:"chatId,omitempty"`
	UserID    int64             `json:"userId,omitempty"`
	ChatType  string            `json:"chatType,omitempty"`
	Variables map[string]string `json:"variables,omitempty"`
}

type CompletionResult struct {
	ScenarioID string `json:"scenarioId,omitempty"`
	ServiceID  string `json:"serviceId"`
	Model      string `json:"model"`
	Content    string `json:"content"`
	Fallback   bool   `json:"fallback"`
}

type CompletionAttempt struct {
	ServiceID string
	Model     string
	Reason    string
}

// CompletionError intentionally contains only service identifiers and safe
// classifications. It never stores upstream response bodies, URLs or keys.
type CompletionError struct {
	Attempts []CompletionAttempt
}

func (e *CompletionError) Error() string {
	if len(e.Attempts) == 0 {
		return "Agent 服务暂时不可用，请检查服务配置或稍后重试"
	}
	return "Agent 服务均不可用，请检查服务配置或稍后重试"
}

type CompletionRequestError struct{ message string }

func (e *CompletionRequestError) Error() string { return e.message }

// ValidateCompletionRequest is shared by the Control API and Complete so
// callers receive the same bounds regardless of which module invokes Agent.
func ValidateCompletionRequest(in CompletionRequest) error {
	if len(in.Messages) == 0 || len(in.Messages) > maxCompletionMessages {
		return &CompletionRequestError{message: fmt.Sprintf("Agent 消息数量应在 1-%d 条", maxCompletionMessages)}
	}
	if in.MaxTokens != 0 && (in.MaxTokens < minTokensLimit || in.MaxTokens > maxTokensLimit) {
		return &CompletionRequestError{message: fmt.Sprintf("Agent 最大输出应在 %d-%d token", minTokensLimit, maxTokensLimit)}
	}
	if in.Temperature != nil && (*in.Temperature < 0 || *in.Temperature > maxTemperature) {
		return &CompletionRequestError{message: fmt.Sprintf("Agent 温度应在 0-%d", maxTemperature)}
	}
	if len(in.RuntimeContext.Variables) > 32 {
		return &CompletionRequestError{message: "Agent 运行时变量过多"}
	}
	for key, value := range in.RuntimeContext.Variables {
		if strings.TrimSpace(key) == "" || utf8.RuneCountInString(key) > 96 || utf8.RuneCountInString(value) > 2000 {
			return &CompletionRequestError{message: "Agent 运行时变量无效"}
		}
	}
	total := 0
	for _, message := range in.Messages {
		role := strings.ToLower(strings.TrimSpace(message.Role))
		if role != "system" && role != "user" && role != "assistant" {
			return &CompletionRequestError{message: "Agent 消息角色无效"}
		}
		if strings.TrimSpace(message.Content) == "" {
			return &CompletionRequestError{message: "Agent 消息内容不能为空"}
		}
		runes := utf8.RuneCountInString(message.Content)
		if runes > maxCompletionMessageRunes {
			return &CompletionRequestError{message: fmt.Sprintf("Agent 单条消息不能超过 %d 字", maxCompletionMessageRunes)}
		}
		total += runes
	}
	if total > maxCompletionTotalRunes {
		return &CompletionRequestError{message: fmt.Sprintf("Agent 对话上下文不能超过 %d 字", maxCompletionTotalRunes)}
	}
	return nil
}

// Complete is the single Agent entry point. It resolves a global scenario,
// obtains the referenced Harness from the model center, injects only the
// caller's runtime context, and delegates every provider call to model.
func Complete(ctx context.Context, in CompletionRequest) (CompletionResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ValidateCompletionRequest(in); err != nil {
		return CompletionResult{}, err
	}
	if model.Ready() {
		messages := in.Messages
		scenarioID := strings.TrimSpace(in.ScenarioID)
		if scenarioID == "" {
			scenarioID = strings.TrimSpace(in.ProfileID)
		}
		if scenarioID != "" {
			scenario, ok := GetAgentScenario(scenarioID)
			if !ok || !scenario.Enabled {
				return CompletionResult{}, &CompletionRequestError{message: "指定的 Agent 场景不存在或未启用"}
			}
			if strings.TrimSpace(scenario.HarnessRef) == "" {
				return CompletionResult{}, &CompletionRequestError{message: "指定的 Agent 场景未关联 Harness"}
			}
			messages = withScenarioContext(messages, scenario, in.RuntimeContext)
			central := model.CompletionRequest{HarnessID: scenario.HarnessRef, Messages: make([]model.Message, 0, len(messages)), MaxTokens: in.MaxTokens, Temperature: in.Temperature}
			for _, message := range messages {
				central.Messages = append(central.Messages, model.Message{Role: message.Role, Content: message.Content})
			}
			result, err := model.Complete(ctx, central)
			if err != nil {
				var requestErr *model.CompletionRequestError
				if errors.As(err, &requestErr) {
					return CompletionResult{}, &CompletionRequestError{message: requestErr.Error()}
				}
				return CompletionResult{}, err
			}
			return CompletionResult{ScenarioID: scenarioID, ServiceID: result.ChannelID, Model: result.ModelID, Content: result.Content, Fallback: result.Fallback}, nil
		}
		// Compatibility requests without a scenario still resolve through the
		// model center. ServiceID is interpreted only as a channel identifier;
		// no Agent-owned endpoint or credential is read here.
		central := model.CompletionRequest{ChannelID: strings.TrimSpace(in.ServiceID), Messages: make([]model.Message, 0, len(messages)), MaxTokens: in.MaxTokens, Temperature: in.Temperature}
		for _, message := range messages {
			central.Messages = append(central.Messages, model.Message{Role: message.Role, Content: message.Content})
		}
		result, err := model.Complete(ctx, central)
		if err != nil {
			var requestErr *model.CompletionRequestError
			if errors.As(err, &requestErr) {
				return CompletionResult{}, &CompletionRequestError{message: requestErr.Error()}
			}
			return CompletionResult{}, err
		}
		return CompletionResult{ServiceID: result.ChannelID, Model: result.ModelID, Content: result.Content, Fallback: result.Fallback}, nil
	}
	candidates, err := completionCandidates(in.ServiceID)
	if err != nil {
		return CompletionResult{}, err
	}
	if len(candidates) == 0 {
		return CompletionResult{}, &CompletionError{}
	}

	runtimeCtx := ctx
	cancelRuntime := func() {}
	if _, ok := ctx.Deadline(); !ok {
		runtimeCtx, cancelRuntime = context.WithTimeout(ctx, maxCompletionDuration)
	}
	defer cancelRuntime()

	attempts := make([]CompletionAttempt, 0, len(candidates))
	for index, svc := range candidates {
		if err := runtimeCtx.Err(); err != nil {
			attempts = append(attempts, CompletionAttempt{ServiceID: svc.ID, Model: svc.Model, Reason: completionReason(err)})
			break
		}
		attemptCtx := runtimeCtx
		cancelAttempt := func() {}
		if svc.TimeoutSeconds > 0 {
			attemptCtx, cancelAttempt = context.WithTimeout(runtimeCtx, time.Duration(svc.TimeoutSeconds)*time.Second)
		}
		started := time.Now()
		messages := withServicePrompt(in.Messages, svc.SystemPrompt)
		content, requestErr := completeOnce(attemptCtx, svc, messages, in.MaxTokens, in.Temperature)
		cancelAttempt()
		if requestErr == nil {
			if index > 0 {
				log.Printf("[agent-runtime] fallback service=%s model=%s attempt=%d latency=%s", svc.ID, svc.Model, index+1, time.Since(started).Round(time.Millisecond))
			}
			return CompletionResult{ServiceID: svc.ID, Model: svc.Model, Content: content, Fallback: index > 0}, nil
		}
		reason := completionReason(requestErr)
		attempts = append(attempts, CompletionAttempt{ServiceID: svc.ID, Model: svc.Model, Reason: reason})
		log.Printf("[agent-runtime] attempt failed service=%s model=%s attempt=%d latency=%s reason=%s", svc.ID, svc.Model, index+1, time.Since(started).Round(time.Millisecond), reason)
	}
	return CompletionResult{}, &CompletionError{Attempts: attempts}
}

func completionCandidates(requestedID string) ([]Service, error) {
	cfg := Snapshot()
	requestedID = strings.TrimSpace(requestedID)
	services := make([]Service, 0, len(cfg.Services))
	seen := map[string]bool{}
	if requestedID != "" {
		found := false
		for _, svc := range cfg.Services {
			if svc.ID != requestedID {
				continue
			}
			found = true
			if !svc.Enabled || strings.TrimSpace(svc.Model) == "" {
				return nil, &CompletionRequestError{message: "指定的 Agent 服务未启用"}
			}
			services = append(services, svc)
			seen[svc.ID] = true
			break
		}
		if !found {
			return nil, &CompletionRequestError{message: "指定的 Agent 服务不存在"}
		}
	}
	// Default first, then the configured order. The order is stable and is
	// also the fallback priority exposed by the service editor.
	for _, svc := range cfg.Services {
		if svc.Enabled && svc.Default && strings.TrimSpace(svc.Model) != "" && !seen[svc.ID] {
			services = append(services, svc)
			seen[svc.ID] = true
		}
	}
	for _, svc := range cfg.Services {
		if svc.Enabled && strings.TrimSpace(svc.Model) != "" && !seen[svc.ID] {
			services = append(services, svc)
			seen[svc.ID] = true
		}
	}
	if len(services) == 0 {
		return nil, &CompletionError{}
	}
	return services, nil
}

func withServicePrompt(messages []Message, prompt string) []Message {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return append([]Message(nil), messages...)
	}
	out := append([]Message(nil), messages...)
	addition := "管理员补充要求：" + prompt
	for i := range out {
		if strings.EqualFold(strings.TrimSpace(out[i].Role), "system") {
			out[i].Content = strings.TrimSpace(out[i].Content) + "\n" + addition
			return out
		}
	}
	return append([]Message{{Role: "system", Content: addition}}, out...)
}

func withScenarioContext(messages []Message, scenario AgentScenario, runtime RuntimeContext) []Message {
	addition := make([]string, 0, 3)
	if mode := strings.TrimSpace(scenario.Mode); mode != "" {
		addition = append(addition, "当前受控模式："+mode+"。不得绕过该模式执行未授权动作。")
	}
	if runtime.ChatID != 0 || runtime.UserID != 0 || runtime.ChatType != "" || len(runtime.Variables) > 0 {
		parts := make([]string, 0, 3+len(runtime.Variables))
		if runtime.ChatID != 0 {
			parts = append(parts, fmt.Sprintf("chat_id=%d", runtime.ChatID))
		}
		if runtime.UserID != 0 {
			parts = append(parts, fmt.Sprintf("user_id=%d", runtime.UserID))
		}
		if runtime.ChatType != "" {
			parts = append(parts, "chat_type="+strings.TrimSpace(runtime.ChatType))
		}
		for key, value := range runtime.Variables {
			parts = append(parts, key+"="+value)
		}
		addition = append(addition, "本次请求的运行时上下文（群组是变量，不是持久化配置）："+strings.Join(parts, ", "))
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

func withHarness(messages []Message, profile AgentProfile) []Message {
	addition := make([]string, 0, 6)
	if prompt := strings.TrimSpace(profile.Harness.SystemPrompt); prompt != "" {
		addition = append(addition, "Agent 场景要求："+prompt)
	}
	if mode := strings.TrimSpace(profile.Mode); mode != "" {
		addition = append(addition, "当前受控模式："+mode+"。不得绕过该模式执行未授权动作。")
	}
	if scope := strings.TrimSpace(profile.Harness.ContextScope); scope != "" {
		addition = append(addition, "允许使用的上下文范围："+scope+"。不要推断范围之外的信息。")
	}
	if len(profile.Harness.Tools) > 0 {
		addition = append(addition, "可用工具白名单："+strings.Join(profile.Harness.Tools, "、")+"。只可使用白名单内的工具；未接入工具时仅输出建议，不要假装已执行。")
	}
	if profile.Harness.RequireConfirmation {
		addition = append(addition, "受控动作要求确认：任何写入、发布、删除或影响全局的动作，都必须先输出计划并等待管理员明确确认。")
	}
	if schema := strings.TrimSpace(profile.Harness.OutputSchema); schema != "" {
		addition = append(addition, "输出格式约束："+schema)
	}
	if len(addition) == 0 {
		return append([]Message(nil), messages...)
	}
	out := append([]Message(nil), messages...)
	content := strings.Join(addition, "\n")
	for i := range out {
		if strings.EqualFold(strings.TrimSpace(out[i].Role), "system") {
			out[i].Content = strings.TrimSpace(out[i].Content) + "\n" + content
			return out
		}
	}
	return append([]Message{{Role: "system", Content: content}}, out...)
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
