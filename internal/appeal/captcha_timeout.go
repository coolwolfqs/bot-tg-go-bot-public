package appeal

import "sync"

// R142：验证超时自助解封（"超时禁言，私聊机器人解封"）。
//
// 背景：入群验证超时后用户保持禁言；私聊 /start 应能一键解除。若沿用"违规申诉"的
// 累计上限（MaxSuccessCount，默认 3 次），重复进出群/重复超时的正常用户会被永久卡死。
// 超时不是违规，因此对"该群验证已超时"的用户免累计上限与冷却/每日次数限制。
//
// admission 属于另一个领域包（架构约束：appeal 不得依赖 admission），因此用钩子注入：
// composition root（cmd/bot）调用 SetCaptchaTimeoutLookup(admission.IsTimedOutForGroup)。

type CaptchaTimeoutLookup func(userID, chatID int64) bool

var (
	captchaTimeoutMu     sync.RWMutex
	captchaTimeoutLookup CaptchaTimeoutLookup
)

// SetCaptchaTimeoutLookup 注入"该用户在该群是否验证超时"的查询（nil = 关闭豁免）。
func SetCaptchaTimeoutLookup(lookup CaptchaTimeoutLookup) {
	captchaTimeoutMu.Lock()
	captchaTimeoutLookup = lookup
	captchaTimeoutMu.Unlock()
}

// isCaptchaTimeoutBypass 报告本次申诉是否属于"验证超时自助解封"（免限额）。
func isCaptchaTimeoutBypass(userID, chatID int64) bool {
	captchaTimeoutMu.RLock()
	lookup := captchaTimeoutLookup
	captchaTimeoutMu.RUnlock()
	if lookup == nil || userID == 0 || chatID == 0 {
		return false
	}
	defer func() {
		// 钩子实现异常不得影响申诉主流程。
		_ = recover()
	}()
	return lookup(userID, chatID)
}

// appealLimitReached 判断是否达到累计解封上限；验证超时自助解封不受该上限约束。
func appealLimitReached(userID, chatID int64, maxSuccess int) bool {
	if isCaptchaTimeoutBypass(userID, chatID) {
		return false
	}
	return GetAppealCount(userID) >= maxSuccess
}

// singleGroupAppealPrompt R178 (Sprint 3): 对入群验证超时用户展示明确自助解除提示，
// 降低正常新人困惑并区分误伤申诉。
func singleGroupAppealPrompt(userID, chatID int64, groupName, action string) string {
	if isCaptchaTimeoutBypass(userID, chatID) {
		return "🔒 你在【" + groupName + "】因入群验证超时被" + appealActionLabel(action) + "。\n\n点击下方按钮即可自助解除（不计入申诉次数）。"
	}
	return "🔒 你在【" + groupName + "】被" + appealActionLabel(action) + "。\n\n点击下方按钮即可申请解除。"
}
