package appeal

// R122：申诉生命周期遥测（**纯新增**；不改变任何申诉交互、判定或上限规则）。
//
// 背景：`events.jsonl` 此前没有 appeal 事件类型，"误伤率（假阳性）"只能从 journald 的
// `[申诉] ...` 行 + `appeal_data.json` 快照拼出来，口径脆弱且无法按时间窗切分。
// 本文件统一发出 `type="appeal"` 事件，与既有 `action`/`decision` 同源同格式
// （由 `internal/telemetry` 补齐 schemaVersion/eventId/at）。

import "tg-go-bot/internal/telemetry"

const (
	// appealOutcomeReceived 用户进入申诉流程（对应 journald 的 `[申诉] 收到 /start`）。
	appealOutcomeReceived = "received"
	// appealOutcomeGranted 申诉成功：已解封/解除禁言。
	appealOutcomeGranted = "granted"
	// appealOutcomeRejected 申诉被拒（未达累计上限：群关闭自动处理、封禁冷却、
	// 每日尝试上限、队列满、执行失败等）。
	appealOutcomeRejected = "rejected"
	// appealOutcomeLimitReached 达到累计上限被拒（MaxAppealCount / MaxSuccessCount）。
	appealOutcomeLimitReached = "limit_reached"

	// ── R124：申诉漏斗中间态（发起 → 未受限/进入确认 → 入队 → 终态）──
	// appealOutcomeNotRestricted 用户当前没有任何托管群限制：明确告知、不展示键盘。
	appealOutcomeNotRestricted = "not_restricted"
	// appealOutcomeGroupsListed 用户在 ≥2 个群受限：只列出受限群供选择。
	appealOutcomeGroupsListed = "groups_listed"
	// appealOutcomeActionAuto 用户恰好在 1 个群受限：动作与群自动判定，1 次点击即可确认。
	appealOutcomeActionAuto = "action_auto"

	// appealOutcomeThrottled R128：/start 受限扫描触发突发限频（60s 内已 3 次真实扫描），
	// 本次**未扫描、未改变申诉状态**，仅回复"操作过于频繁"。
	appealOutcomeThrottled = "throttled"
)

// emitAppealEvent 发出 `type="appeal"` 遥测事件。
//
// detail 只放**非隐私**的简短原因码（如 start/ok/auto_disabled/ban_cooldown/
// daily_attempts/max_appeal_count/max_success_count/queue_full/failed）；
// **不写**用户名、群名或消息内容。userID 为 0 时不发（无法归因的事件没有度量价值）。
func emitAppealEvent(chatID, userID int64, action, outcome, detail string) {
	if userID == 0 {
		return
	}
	telemetry.RecordEvent(telemetry.Event{
		Type: "appeal", ChatID: chatID, UserID: userID,
		Action: action, Outcome: outcome, Detail: detail,
	})
}
