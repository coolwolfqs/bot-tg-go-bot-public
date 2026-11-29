package controlapi

// R113 B2：ChangeSet / AgentPlan 此前只增不删——终态计划永久驻留内存与磁盘，
// 且每次保存都要把全部历史重新序列化并原子写盘（O(n) 写放大）。
//
// 现在在加载与保存时各做一次淘汰：
//   - 终态计划（applied/failed/expired/rejected，或已过期的 pending）超过
//     保留期（30 天）即丢弃；
//   - 数量超过上限（500）时，从最旧的终态计划开始丢弃；
//   - 未终结计划（pending 未过期 / publishing / recovery_required）永不淘汰，
//     避免丢掉等待人工恢复的计划。

import (
	"sort"
	"time"
)

const (
	// planRetentionLimit 内存/磁盘上保留的计划条数上限。
	planRetentionLimit = 500
	// planRetentionWindow 终态计划的保留期。
	planRetentionWindow = 30 * 24 * time.Hour
)

// changeSetPrunable 判定一条 ChangeSet 是否已终结（可淘汰），并给出老化锚点。
func changeSetPrunable(p ChangeSet, now time.Time) (bool, time.Time) {
	switch p.Status {
	case "applied", "failed", "expired", "rejected":
		return true, parseChangeSetTime(p.UpdatedAt)
	case "pending":
		if expires, err := time.Parse(time.RFC3339Nano, p.ExpiresAt); err == nil && now.After(expires) {
			return true, expires
		}
	}
	return false, time.Time{}
}

func parseChangeSetTime(v string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
		return t
	}
	return time.Time{}
}

// agentPlanPrunable 判定一条 AgentPlan 是否已终结（可淘汰），并给出老化锚点。
func agentPlanPrunable(p AgentPlan, now time.Time) (bool, time.Time) {
	switch p.Status {
	case "applied", "failed", "expired", "rejected":
		return true, time.UnixMilli(p.CreatedAt)
	case "pending":
		if p.ExpiresAt > 0 && now.UnixMilli() > p.ExpiresAt {
			return true, time.UnixMilli(p.ExpiresAt)
		}
	}
	return false, time.Time{}
}

// pruneTerminalPlans 通用淘汰：先按保留期，再按数量上限（丢最旧的终态项）。
func pruneTerminalPlans[T any](items map[string]T, now time.Time, prunable func(T, time.Time) (bool, time.Time)) int {
	removed := 0
	type candidate struct {
		id string
		at time.Time
	}
	candidates := make([]candidate, 0, len(items))
	for id, item := range items {
		ok, at := prunable(item, now)
		if !ok {
			continue
		}
		if !at.IsZero() && now.Sub(at) > planRetentionWindow {
			delete(items, id)
			removed++
			continue
		}
		candidates = append(candidates, candidate{id: id, at: at})
	}
	if len(items) > planRetentionLimit {
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].at.Before(candidates[j].at) })
		for _, c := range candidates {
			if len(items) <= planRetentionLimit {
				break
			}
			delete(items, c.id)
			removed++
		}
	}
	return removed
}

func pruneChangeSets(plans map[string]ChangeSet, now time.Time) int {
	return pruneTerminalPlans(plans, now, changeSetPrunable)
}

func pruneAgentPlans(plans map[string]AgentPlan, now time.Time) int {
	return pruneTerminalPlans(plans, now, agentPlanPrunable)
}
