package controlapi

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"tg-go-bot/internal/common"
)

func sanitizeAgentAction(raw map[string]any, defaultChatID int64) (AgentAction, bool) {
	tool, _ := raw["tool"].(string)
	action := AgentAction{Tool: strings.TrimSpace(tool), ChatID: numberAsInt64(raw["chatId"], numberAsInt64(raw["chat_id"], defaultChatID)), Reason: cleanAgentText(fmt.Sprint(raw["reason"]))}
	if action.Reason == "<nil>" || action.Reason == "" {
		action.Reason = "Agent 建议的配置变更"
	}
	if action.ChatID != defaultChatID || action.ChatID == 0 {
		return AgentAction{}, false
	}
	if template, ok := raw["template"].(string); ok {
		action.Template = strings.TrimSpace(template)
	}
	changes, ok := asMap(raw["changes"])
	if !ok {
		changes = map[string]any{}
	}
	switch action.Tool {
	case "group_policy_patch":
		action.Changes, ok = sanitizePolicyAction(changes)
	case "group_controls_patch":
		action.Changes, ok = sanitizeControlsAction(changes)
	case "group_messages_patch":
		action.Changes, ok = sanitizeMessagesAction(changes)
	case "wordlist_patch":
		action.Changes, ok = sanitizeWordlistAction(changes)
	default:
		return AgentAction{}, false
	}
	if !ok || (len(action.Changes) == 0 && action.Template == "") {
		return AgentAction{}, false
	}
	action.Risk = agentActionRisk(action)
	return action, true
}

func numberAsInt64(value any, fallback int64) int64 {
	switch typed := value.(type) {
	case int64:
		return typed
	case int:
		return int64(typed)
	case float64:
		return int64(typed)
	case json.Number:
		if parsed, err := typed.Int64(); err == nil {
			return parsed
		}
	case string:
		if parsed, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64); err == nil {
			return parsed
		}
	}
	return fallback
}

func asMap(value any) (map[string]any, bool) {
	if value == nil {
		return map[string]any{}, true
	}
	if result, ok := value.(map[string]any); ok {
		return cloneAnyMap(result), true
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	var result map[string]any
	if json.Unmarshal(raw, &result) != nil || result == nil {
		return nil, false
	}
	return result, true
}

func cloneAnyMap(value map[string]any) map[string]any {
	result := make(map[string]any, len(value))
	for key, item := range value {
		if nested, ok := item.(map[string]any); ok {
			result[key] = cloneAnyMap(nested)
		} else if list, ok := item.([]any); ok {
			result[key] = append([]any(nil), list...)
		} else {
			result[key] = item
		}
	}
	return result
}

func mergeAnyMap(base, patch map[string]any) map[string]any {
	result := cloneAnyMap(base)
	for key, value := range patch {
		if nested, ok := value.(map[string]any); ok {
			old, _ := result[key].(map[string]any)
			result[key] = mergeAnyMap(old, nested)
		} else {
			result[key] = value
		}
	}
	return result
}

func sameAny(a, b any) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return string(left) == string(right)
}

func onlyScalarChanges(changes map[string]any, allowed map[string]bool) (map[string]any, bool) {
	result := map[string]any{}
	for key, value := range changes {
		if !allowed[key] {
			return nil, false
		}
		switch value.(type) {
		case bool, float64, float32, int, int64, json.Number:
			result[key] = value
		default:
			return nil, false
		}
	}
	return result, true
}

func sanitizePolicyAction(changes map[string]any) (map[string]any, bool) {
	allowed := map[string]map[string]bool{
		"moderation": {"keywords": true, "bayes": true, "bio": true, "garbage": true, "ai": true, "bayes_ban_score": true, "bayes_warn_score": true, "bayes_min_evidence": true},
		"behavior":   {"newcomer_days": true, "probe_ban_count": true, "cross_user_ban_count": true},
		"ai":         {"auto_ban_confidence": true, "vote_confidence": true, "failure_threshold": true},
		"punishment": {"cross_group_ban": true, "vote_limit": true, "vote_timeout_minutes": true, "warn_ban_threshold": true},
		"appeal":     {"auto_unban": true, "auto_unmute": true, "max_success_count": true},
	}
	result := map[string]any{}
	for section, raw := range changes {
		nested, ok := asMap(raw)
		if !ok || allowed[section] == nil {
			return nil, false
		}
		clean, ok := onlyScalarChanges(nested, allowed[section])
		if !ok || len(clean) == 0 {
			return nil, false
		}
		result[section] = clean
	}
	return result, true
}

func sanitizeControlsAction(changes map[string]any) (map[string]any, bool) {
	result := map[string]any{}
	if raw, exists := changes["captcha"]; exists {
		value, ok := asMap(raw)
		enabled, enabledOK := value["enabled"].(bool)
		if !ok || !enabledOK || len(value) != 1 {
			return nil, false
		}
		result["captcha"] = map[string]any{"enabled": enabled}
	}
	if raw, exists := changes["antiflood"]; exists {
		value, ok := asMap(raw)
		if !ok {
			return nil, false
		}
		clean, ok := onlyScalarChanges(value, map[string]bool{"enabled": true, "messages": true, "seconds": true})
		if !ok || len(clean) == 0 {
			return nil, false
		}
		result["antiflood"] = clean
	}
	if raw, exists := changes["locks"]; exists {
		value, ok := asMap(raw)
		if !ok {
			return nil, false
		}
		clean, ok := onlyScalarChanges(value, map[string]bool{"links": true, "sticker": true, "gif": true, "voice": true, "photo": true, "video": true, "forward": true})
		if !ok || len(clean) == 0 {
			return nil, false
		}
		result["locks"] = clean
	}
	return result, len(result) > 0
}

func sanitizeMessagesAction(changes map[string]any) (map[string]any, bool) {
	result := map[string]any{}
	for _, key := range []string{"welcome", "goodbye"} {
		if raw, exists := changes[key]; exists {
			value, ok := asMap(raw)
			if !ok || len(value) == 0 {
				return nil, false
			}
			clean := map[string]any{}
			for field, item := range value {
				switch field {
				case "enabled":
					if typed, ok := item.(bool); ok {
						clean[field] = typed
					} else {
						return nil, false
					}
				case "text":
					text, ok := item.(string)
					if !ok || utf8.RuneCountInString(text) > 4000 {
						return nil, false
					}
					clean[field] = text
				default:
					return nil, false
				}
			}
			result[key] = clean
		}
	}
	return result, len(result) > 0
}

func sanitizeWordlistAction(changes map[string]any) (map[string]any, bool) {
	result := map[string]any{}
	for _, mode := range []string{"add", "remove"} {
		raw, exists := changes[mode]
		if !exists {
			continue
		}
		value, ok := asMap(raw)
		if !ok {
			return nil, false
		}
		cleanMode := map[string]any{}
		for key, item := range value {
			if key != "keyword_patterns" && key != "short_sensitive" && key != "fwd_probe_words" && key != "known_probe_words" {
				return nil, false
			}
			list, ok := normalizeWordlistValues(item)
			if !ok || len(list) > 50 {
				return nil, false
			}
			clean := make([]string, 0, len(list))
			seen := map[string]bool{}
			for _, entry := range list {
				text := strings.TrimSpace(entry)
				if text == "" || utf8.RuneCountInString(text) > 200 || seen[text] {
					return nil, false
				}
				seen[text] = true
				clean = append(clean, text)
			}
			cleanMode[key] = clean
		}
		if len(cleanMode) > 0 {
			result[mode] = cleanMode
		}
	}
	return result, len(result) > 0
}

func normalizeWordlistValues(value any) ([]string, bool) {
	switch typed := value.(type) {
	case []string:
		return append([]string(nil), typed...), true
	case []any:
		result := make([]string, 0, len(typed))
		for _, item := range typed {
			text, ok := item.(string)
			if !ok {
				return nil, false
			}
			result = append(result, text)
		}
		return result, true
	default:
		return nil, false
	}
}

func agentActionRisk(action AgentAction) string {
	if action.Tool == "wordlist_patch" {
		return "high"
	}
	if action.Tool == "group_policy_patch" {
		if section, ok := action.Changes["punishment"].(map[string]any); ok && section["cross_group_ban"] != nil {
			return "high"
		}
		if section, ok := action.Changes["moderation"].(map[string]any); ok && section["ai"] != nil {
			return "high"
		}
		return "medium"
	}
	if action.Tool == "group_controls_patch" {
		if captcha, ok := action.Changes["captcha"].(map[string]any); ok && captcha["enabled"] == false {
			return "high"
		}
	}
	return "low"
}

func maxAgentRisk(actions []AgentAction) string {
	result := "low"
	for _, action := range actions {
		if action.Risk == "high" {
			return "high"
		}
		if action.Risk == "medium" {
			result = "medium"
		}
	}
	return result
}

func previewAgentAction(action AgentAction, ctx map[string]any) (AgentActionPreview, bool) {
	group, _ := ctx["group"].(common.GroupEntry)
	target := fmt.Sprintf("%s (%d)", group.Name, action.ChatID)
	if action.Tool == "group_policy_patch" {
		policy, _ := asMap(ctx["policy"])
		before, _ := asMap(policy["effective"])
		after := mergeAnyMap(before, action.Changes)
		binding, _ := asMap(policy["binding"])
		template := action.Template
		if template == "" {
			template, _ = binding["template"].(string)
		}
		if template == "" {
			template = "standard"
		}
		return AgentActionPreview{Target: target, Module: "群组策略", Before: before, After: after, Publish: map[string]any{"template": template, "overrides": action.Changes}, Changes: action.Changes}, true
	}
	if action.Tool == "group_controls_patch" {
		before, _ := asMap(ctx["controls"])
		after := mergeAnyMap(before, action.Changes)
		return AgentActionPreview{Target: target, Module: "群管理控制", Before: before, After: after, Changes: action.Changes}, !sameAny(before, after)
	}
	if action.Tool == "group_messages_patch" {
		before, _ := asMap(ctx["messages"])
		after := mergeAnyMap(before, action.Changes)
		return AgentActionPreview{Target: target, Module: "欢迎与欢送", Before: before, After: after, Changes: action.Changes}, !sameAny(before, after)
	}
	if action.Tool == "wordlist_patch" {
		words, _ := asMap(ctx["wordlists"])
		before, _ := asMap(words["counts"])
		after := cloneAnyMap(before)
		data, _ := asMap(words["data"])
		for _, mode := range []string{"add", "remove"} {
			items, _ := asMap(action.Changes[mode])
			for key, raw := range items {
				list, _ := normalizeWordlistValues(raw)
				current := wordlistValues(data[key])
				set := make(map[string]bool, len(current))
				for _, value := range current {
					set[value] = true
				}
				delta := 0
				for _, value := range list {
					if mode == "add" && !set[value] {
						delta++
						set[value] = true
					} else if mode == "remove" && set[value] {
						delta++
						delete(set, value)
					}
				}
				count := numberAsInt64(after[key], 0)
				if mode == "add" {
					count += int64(delta)
				} else {
					count -= int64(delta)
					if count < 0 {
						count = 0
					}
				}
				after[key] = count
			}
		}
		return AgentActionPreview{Target: "全局词表", Module: "识别词表", Before: before, After: after, Changes: action.Changes}, !sameAny(before, after)
	}
	return AgentActionPreview{}, false
}

func wordlistValues(value any) []string {
	switch typed := value.(type) {
	case []string:
		return append([]string(nil), typed...)
	case []common.WordlistEntry:
		result := make([]string, 0, len(typed))
		for _, entry := range typed {
			if text := strings.TrimSpace(entry.Pattern); text != "" {
				result = append(result, text)
			}
		}
		return result
	case []any:
		result := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				result = append(result, text)
				continue
			}
			if object, ok := item.(map[string]any); ok {
				if text, ok := object["pattern"].(string); ok && strings.TrimSpace(text) != "" {
					result = append(result, strings.TrimSpace(text))
				}
			}
		}
		return result
	default:
		return nil
	}
}
