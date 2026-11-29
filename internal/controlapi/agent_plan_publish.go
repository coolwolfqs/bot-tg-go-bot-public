package controlapi

import (
	"encoding/json"
	"fmt"
	"time"

	"tg-go-bot/internal/common"
)

func (s *Server) publishAgentActions(plan AgentPlan, confirm bool, actor string) ([]map[string]any, error) {
	results := make([]map[string]any, 0, 2)
	groupPatch := map[string]any{}
	for _, action := range plan.Actions {
		if action.Tool == "group_policy_patch" {
			groupPatch["policyBinding"] = action.Preview.Publish
		}
		if action.Tool == "group_controls_patch" {
			after := action.Preview.After
			protection := map[string]any{}
			if after["captcha"] != nil {
				protection["captcha"] = after["captcha"]
			}
			if after["antiflood"] != nil {
				protection["antiflood"] = after["antiflood"]
			}
			content := map[string]any{}
			if after["rules"] != nil {
				content["rules"] = after["rules"]
			}
			if after["filters"] != nil {
				content["filters"] = after["filters"]
			}
			if after["locks"] != nil {
				content["locks"] = after["locks"]
			}
			if len(protection) > 0 {
				groupPatch["protection"] = mergeAnyMap(asMapOrEmpty(groupPatch["protection"]), protection)
			}
			if len(content) > 0 {
				groupPatch["contentManagement"] = content
			}
		}
		if action.Tool == "group_messages_patch" {
			after := action.Preview.After
			protection := asMapOrEmpty(groupPatch["protection"])
			if after["welcome"] != nil {
				protection["welcome"] = after["welcome"]
			}
			if after["goodbye"] != nil {
				protection["goodbye"] = after["goodbye"]
			}
			groupPatch["protection"] = protection
		}
	}
	if len(groupPatch) > 0 {
		patch, _ := json.Marshal(groupPatch)
		request := ChangeSetRequest{Scope: "group", TargetID: plan.ChatID, Resource: "bot-settings", ExpectedVersion: plan.SettingsVersion, Patch: patch, Note: plan.Message, Actor: actor}
		_, version, err := s.publishInternalChangeSet(request, plan.Risk, confirm)
		if err != nil {
			return results, err
		}
		results = append(results, map[string]any{"ok": true, "module": "统一群组 ChangeSet", "version": version, "changeSet": true})
	}
	for _, action := range plan.Actions {
		if action.Tool != "wordlist_patch" {
			continue
		}
		wordlists, err := applyAgentWordlistDelta(action)
		if err != nil {
			return results, err
		}
		patch, _ := json.Marshal(map[string]any{"wordlists": wordlists})
		request := ChangeSetRequest{Scope: "system", Resource: "wordlists", ExpectedVersion: plan.ResourceVersions["wordlists"], Patch: patch, Note: action.Reason, Actor: actor}
		_, version, err := s.publishInternalChangeSet(request, "high", true)
		if err != nil {
			return results, err
		}
		results = append(results, map[string]any{"ok": true, "module": "识别词表", "version": version, "changeSet": true, "hotReload": "≤30s 生效"})
	}
	return results, nil
}

func asMapOrEmpty(value any) map[string]any {
	result, _ := asMap(value)
	if result == nil {
		return map[string]any{}
	}
	return result
}

func (s *Server) publishInternalChangeSet(request ChangeSetRequest, risk string, confirm bool) (ChangeSet, int64, error) {
	now := time.Now().UTC()
	plan := ChangeSet{ID: id(), Status: "pending", Request: request, Risk: risk, CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Format(time.RFC3339Nano), ExpiresAt: now.Add(agentPlanTTL).Format(time.RFC3339Nano)}
	s.plansMu.Lock()
	s.plans[plan.ID] = plan
	if err := s.persistPlansLocked(); err != nil {
		delete(s.plans, plan.ID)
		s.plansMu.Unlock()
		return ChangeSet{}, 0, fmt.Errorf("ChangeSet 持久化失败: %w", err)
	}
	s.plansMu.Unlock()
	claimed, err := s.claimChangeSet(plan.ID, confirm)
	if err != nil {
		return plan, 0, err
	}
	result, applyErr := s.applyChangeSet(claimed)
	if applyErr != nil {
		failure, ok := applyErr.(*changeSetApplyError)
		if !ok {
			failure = &changeSetApplyError{Status: resourceErrorStatus(applyErr), Err: applyErr}
		}
		final, persistErr := s.finishChangeSet(plan.ID, "failed", failure.Error())
		if persistErr != nil {
			return final, 0, fmt.Errorf("%s；ChangeSet 状态持久化失败: %w", failure.Error(), persistErr)
		}
		return final, 0, failure
	}
	final, persistErr := s.finishChangeSet(plan.ID, "published", "")
	if persistErr != nil {
		return final, result.Version, fmt.Errorf("资源已应用，但 ChangeSet 状态持久化失败: %w", persistErr)
	}
	return final, result.Version, nil
}

func applyAgentWordlistDelta(action AgentAction) (common.WordlistsFile, error) {
	current := common.LoadWordlistsFile()
	next := common.WordlistsFile{}
	if current != nil {
		next = *current
	}
	for _, mode := range []string{"add", "remove"} {
		items, _ := asMap(action.Changes[mode])
		for key, raw := range items {
			values := stringsFromAny(raw)
			switch key {
			case "keyword_patterns":
				next.KeywordPatterns = updateWordlistEntries(next.KeywordPatterns, values, mode)
			case "short_sensitive":
				next.ShortSensitive = updateStrings(next.ShortSensitive, values, mode)
			case "fwd_probe_words":
				next.FwdProbeWords = updateStrings(next.FwdProbeWords, values, mode)
			case "known_probe_words":
				next.KnownProbeWords = updateStrings(next.KnownProbeWords, values, mode)
			default:
				return next, fmt.Errorf("未知词表字段: %s", key)
			}
		}
	}
	return next, nil
}

func stringsFromAny(value any) []string {
	if values, ok := value.([]string); ok {
		return append([]string(nil), values...)
	}
	values, _ := value.([]any)
	result := make([]string, 0, len(values))
	for _, item := range values {
		if text, ok := item.(string); ok {
			result = append(result, text)
		}
	}
	return result
}

func updateWordlistEntries(current []common.WordlistEntry, values []string, mode string) []common.WordlistEntry {
	if mode == "remove" {
		result := current[:0]
		for _, entry := range current {
			remove := false
			for _, value := range values {
				if entry.Pattern == value {
					remove = true
					break
				}
			}
			if !remove {
				result = append(result, entry)
			}
		}
		return result
	}
	seen := map[string]bool{}
	for _, entry := range current {
		seen[entry.Pattern] = true
	}
	for _, value := range values {
		if !seen[value] {
			current = append(current, common.WordlistEntry{Pattern: value, Category: "agent", Confidence: .6})
			seen[value] = true
		}
	}
	return current
}

func updateStrings(current, values []string, mode string) []string {
	seen := map[string]bool{}
	for _, value := range current {
		seen[value] = true
	}
	if mode == "remove" {
		result := current[:0]
		for _, value := range current {
			remove := false
			for _, target := range values {
				if value == target {
					remove = true
					break
				}
			}
			if !remove {
				result = append(result, value)
			}
		}
		return result
	}
	for _, value := range values {
		if !seen[value] {
			current = append(current, value)
			seen[value] = true
		}
	}
	return current
}
