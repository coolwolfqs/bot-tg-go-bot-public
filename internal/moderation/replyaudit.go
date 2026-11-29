package moderation

import (
	"log"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

// ── 转发消息回复者监测（08-08 用户规则） ──────────────────
//
// 垃圾号常对群里转发过来的广告/试探消息进行回复（评论短词顶帖、转发内容回帖引流），
// 回复动作把转发内容顶到群最前。用户规则：对这类人重点监测昵称和个人简介，
// 发现问题（昵称≥60 或 简介≥75，与 R30 试探词同一实锤线）→ 直接封禁。
// 无违规 → 不打断，继续走正常审核链（零误伤）。

// isReplyToForward 判断消息是否为「转发相关回复」：
//   - 回复对象本身是转发消息（垃圾号回帖转发广告顶帖）；
//   - 或回复内容本身是转发（垃圾号把广告转发进回复位置）。
func isReplyToForward(msg *tgbotapi.Message) bool {
	return msg != nil && msg.ReplyToMessage != nil &&
		(isForwarded(msg) || isForwarded(msg.ReplyToMessage))
}

// auditReplyToForward 监测「转发消息回复者」的昵称/简介，违规即封禁。
// 返回 true 表示已处置（消费消息）。管理员豁免（封禁属惩罚性动作，且 TG 无法封禁管理员）。
func auditReplyToForward(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID, userID int64, userName, text string) bool {
	if !isReplyToForward(msg) {
		return false
	}
	_, bScore, _ := resolveBioForUncertain(bot, userID, text, 0, 0, 0, false)
	uScore, _ := usernameScore(userName)
	if !probeViolation(uScore, bScore) {
		return false
	}
	if bioActionCooldownActive(userID) {
		return false
	}
	markBioAction(userID)
	log.Printf("[转发回复监测] %s(%d) in %s 回复转发消息+昵称/简介违规(昵称%d/简介%d) -> 封禁 | %s",
		userName, userID, common.GetGroupName(chatID), uScore, bScore, truncate(text, 30))
	if noBanGroup(chatID) {
		handleWarn(bot, msg, chatID, userID, userName, text, "账号昵称/简介含明显招嫖/广告内容，已删除并提醒。")
		return true
	}
	handleSpamWithEvidence(bot, msg, chatID, userID, userName, text, "ad", 0,
		ruleEvidence("转发回复账号规则", "回复转发消息且昵称/简介含明显广告特征"))
	return true
}
