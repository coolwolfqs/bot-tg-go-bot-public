package telemetry

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
)

// DecisionAttribution captures privacy-safe rule attribution from a punitive
// moderation decision so later appeal/unban events can close the false-positive
// feedback loop without importing internal/moderation from internal/appeal.
type DecisionAttribution struct {
	ExecutionEventID string   `json:"executionEventId,omitempty"`
	DecisionEventID  string   `json:"decisionEventId,omitempty"`
	RuleID           string   `json:"ruleId,omitempty"`
	Label            string   `json:"label,omitempty"`
	Score            *int     `json:"score,omitempty"`
	EvidenceRefs     []string `json:"evidenceRefs,omitempty"`
	SourceChatID     int64    `json:"sourceChatId,omitempty"`
	DecisionAt       string   `json:"decisionAt,omitempty"`
	DecisionAction   string   `json:"decisionAction,omitempty"`
	CorrelationID    string   `json:"correlationId,omitempty"`
}

// ToPayload projects DecisionAttribution into a privacy-safe telemetry.Event.Payload.
func (a *DecisionAttribution) ToPayload() map[string]any {
	if a == nil || strings.TrimSpace(a.RuleID) == "" {
		return nil
	}
	payload := map[string]any{
		"ruleId": a.RuleID,
	}
	if a.Label != "" {
		payload["label"] = a.Label
	}
	if a.Score != nil {
		payload["score"] = *a.Score
	}
	if len(a.EvidenceRefs) > 0 {
		refs := make([]string, len(a.EvidenceRefs))
		copy(refs, a.EvidenceRefs)
		payload["evidenceRefs"] = refs
	}
	if a.SourceChatID != 0 {
		payload["sourceChatId"] = a.SourceChatID
	}
	if a.ExecutionEventID != "" {
		payload["executionEventId"] = a.ExecutionEventID
	}
	if a.DecisionEventID != "" {
		payload["decisionEventId"] = a.DecisionEventID
	}
	if a.DecisionAt != "" {
		payload["decisionAt"] = a.DecisionAt
	}
	if a.DecisionAction != "" {
		payload["decisionAction"] = a.DecisionAction
	}
	return payload
}

const attributionCacheLimit = 4096

var attributionState = struct {
	sync.RWMutex
	byUserChat map[string]DecisionAttribution
	byUser     map[int64]DecisionAttribution
}{
	byUserChat: map[string]DecisionAttribution{},
	byUser:     map[int64]DecisionAttribution{},
}

func resetAttributionForTest() {
	attributionState.Lock()
	attributionState.byUserChat = map[string]DecisionAttribution{}
	attributionState.byUser = map[int64]DecisionAttribution{}
	attributionState.Unlock()
}

func isPunitiveDecisionAction(action string) bool {
	switch strings.TrimSpace(action) {
	case "restrict", "restrict_until", "ban", "vote_spam":
		return true
	default:
		return false
	}
}

func attributionUserChatKey(userID, chatID int64) string {
	return fmt.Sprintf("%d:%d", userID, chatID)
}

// ParseDecisionAttribution extracts rule attribution from a punitive decision event.
// It prefers structured Payload fields (R151+) and falls back to parsing the
// semicolon-delimited Detail format ("rule;score=N;disposition=X;label").
func ParseDecisionAttribution(e Event) *DecisionAttribution {
	if e.Type != "decision" || !isPunitiveDecisionAction(e.Action) {
		return nil
	}
	attr := &DecisionAttribution{
		DecisionEventID: e.EventID,
		SourceChatID:    e.ChatID,
		DecisionAt:      e.At,
		DecisionAction:  e.Action,
		CorrelationID:   strings.TrimSpace(e.CorrelationID),
	}

	// 1. Parse Detail ("<rule>;score=<N>;disposition=<D>;<label>")
	detail := strings.TrimSpace(e.Detail)
	if detail != "" {
		parts := strings.Split(detail, ";")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		if len(parts) >= 3 && strings.HasPrefix(parts[1], "score=") && strings.HasPrefix(parts[2], "disposition=") {
			if parts[0] != "" {
				attr.RuleID = parts[0]
			}
			if n, err := strconv.Atoi(strings.TrimPrefix(parts[1], "score=")); err == nil {
				attr.Score = &n
			}
			if len(parts) >= 4 && parts[3] != "" {
				attr.Label = parts[3]
			}
		} else {
			// Unstructured decision detail (e.g. captcha_pending / vote_spam)
			if e.Action == "vote_spam" {
				attr.RuleID = "vote.spam"
				attr.Label = "社区投票"
			} else {
				attr.RuleID = detail
			}
		}
	}

	// 2. Overlay structured Payload fields if present (R151+)
	if e.Payload != nil {
		if v, ok := e.Payload["ruleId"].(string); ok && strings.TrimSpace(v) != "" {
			attr.RuleID = strings.TrimSpace(v)
		}
		if v, ok := e.Payload["label"].(string); ok && strings.TrimSpace(v) != "" {
			attr.Label = strings.TrimSpace(v)
		}
		if scoreVal, ok := payloadInt(e.Payload["score"]); ok {
			attr.Score = &scoreVal
		}
		if refs := payloadStringSlice(e.Payload["evidenceRefs"]); len(refs) > 0 {
			attr.EvidenceRefs = refs
		}
	}

	if attr.RuleID == "" {
		attr.RuleID = "unknown"
	}
	if len(attr.EvidenceRefs) == 0 && attr.RuleID != "unknown" {
		attr.EvidenceRefs = []string{attr.RuleID}
	}
	return attr
}

func payloadInt(raw any) (int, bool) {
	switch v := raw.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		return int(v), true
	default:
		return 0, false
	}
}

func payloadStringSlice(raw any) []string {
	switch v := raw.(type) {
	case []string:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	default:
		return nil
	}
}

func cloneAttribution(a DecisionAttribution) *DecisionAttribution {
	copied := a
	if a.Score != nil {
		s := *a.Score
		copied.Score = &s
	}
	if len(a.EvidenceRefs) > 0 {
		copied.EvidenceRefs = append([]string(nil), a.EvidenceRefs...)
	}
	return &copied
}

func indexDecisionAttribution(e Event) {
	if e.UserID <= 0 || e.Type != "decision" || !isPunitiveDecisionAction(e.Action) {
		return
	}
	attr := ParseDecisionAttribution(e)
	if attr == nil {
		return
	}
	attributionState.Lock()
	if len(attributionState.byUser) >= attributionCacheLimit {
		attributionState.byUser = map[int64]DecisionAttribution{}
	}
	if len(attributionState.byUserChat) >= attributionCacheLimit {
		attributionState.byUserChat = map[string]DecisionAttribution{}
	}
	attributionState.byUser[e.UserID] = *attr
	if e.ChatID != 0 {
		attributionState.byUserChat[attributionUserChatKey(e.UserID, e.ChatID)] = *attr
	}
	attributionState.Unlock()
}

// LookupDecisionAttribution returns the most recent punitive decision attribution
// for a user (preferring exact chatID, falling back to any chat for cross-group
// bans). On an in-memory cache miss (e.g. after a restart), it scans recent
// durable events so appeal unban attribution survives process restarts.
func LookupDecisionAttribution(userID, chatID int64) *DecisionAttribution {
	if userID <= 0 {
		return nil
	}
	attributionState.RLock()
	if chatID != 0 {
		if found, ok := attributionState.byUserChat[attributionUserChatKey(userID, chatID)]; ok {
			attributionState.RUnlock()
			return cloneAttribution(found)
		}
	}
	if found, ok := attributionState.byUser[userID]; ok {
		attributionState.RUnlock()
		return cloneAttribution(found)
	}
	attributionState.RUnlock()

	// Fallback: scan recent durable events in reverse (handles cold cache after restart).
	events, err := LoadEvents(10000)
	if err != nil || len(events) == 0 {
		return nil
	}
	var fallback *DecisionAttribution
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if ev.UserID != userID || ev.Type != "decision" || !isPunitiveDecisionAction(ev.Action) {
			continue
		}
		parsed := ParseDecisionAttribution(ev)
		if parsed == nil {
			continue
		}
		if chatID != 0 && ev.ChatID == chatID {
			indexDecisionAttribution(ev)
			return parsed
		}
		if fallback == nil {
			fallback = parsed
		}
	}
	if fallback != nil {
		attributionState.Lock()
		if len(attributionState.byUser) >= attributionCacheLimit {
			attributionState.byUser = map[int64]DecisionAttribution{}
		}
		attributionState.byUser[userID] = *fallback
		attributionState.Unlock()
	}
	return fallback
}

// LookupExecutedDecisionAttribution joins the latest successful target action to
// its source decision. Missing history and superseding releases give no match.
func LookupExecutedDecisionAttribution(userID, chatID int64, relief string, until int64) *DecisionAttribution {
	if userID <= 0 || chatID == 0 || (relief != "unban" && relief != "unmute") {
		return nil
	}
	events, err := LoadEvents(10000)
	if err != nil {
		return nil
	}
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e.ChatID != chatID || e.UserID != userID {
			continue
		}
		if e.Type == "appeal" && e.Outcome == "granted" && e.Action == relief {
			return nil
		}
		if e.Type != "action" || e.Outcome != "success" {
			continue
		}
		switch e.Action {
		case "ban", "unban", "restrict", "restrict_until", "unrestrict":
		default:
			continue
		}
		matches := relief == "unban" && e.Action == "ban" ||
			relief == "unmute" && (e.Action == "restrict" || e.Action == "restrict_until")
		if !matches || e.DecisionEventID == "" || e.EventID == "" || e.ActionUntil != until {
			return nil
		}
		for j := i - 1; j >= 0; j-- {
			d := events[j]
			if d.EventID != e.DecisionEventID || d.UserID != userID {
				continue
			}
			attr := ParseDecisionAttribution(d)
			if attr != nil {
				attr.ExecutionEventID = e.EventID
			}
			return attr
		}
		return nil
	}
	return nil
}
