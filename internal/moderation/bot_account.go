package moderation

import "strings"

// hasBotUsernameSuffix 判断 Telegram 的原始 username 是否以 bot 结尾。
// username 通常不带 @，但兼容调用方传入的展示形式；不读取显示名，避免把
// 普通用户的姓名或 moderationUserName 拼接结果误当成账号 username。
func hasBotUsernameSuffix(username string) bool {
	username = strings.TrimSpace(username)
	username = strings.TrimPrefix(username, "@")
	return username != "" && strings.HasSuffix(strings.ToLower(username), "bot")
}

// newBotFirstMessageReview 是“新号 + username 以 bot 结尾 + 本次为首见消息”的
// 账号级加强审核信号。newcomer 的语义是机器人近期首次观察到/可确认较年轻，
// 不是 Telegram 返回的真实注册时间；firstSeenNow 由持久化首见状态返回，
// 不受短期消息历史过期影响。这个组合只负责升级审核，不单独证明违规。
func newBotFirstMessageReview(username string, newcomer, firstSeenNow bool) bool {
	return newcomer && firstSeenNow && hasBotUsernameSuffix(username)
}
