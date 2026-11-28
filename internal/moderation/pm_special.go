package moderation

import (
	"log"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

// ── 私聊特殊词处理（08-08） ──────────────────────────────
//
// 用户实测「导航/签到」私聊发给机器人零响应——此前私聊文本被 appeal 处理器
// （priority 1，Match 全部私聊）无条件吞掉，普通文本直接忽略。
// 现在私聊命中特殊词同样响应：
//   - 导航 → 回复 https://t.me/example_search_index，精确关键词 20 秒后清理
//   - 签到 → 告知本群没有签到功能（私聊无群上下文，不做删除/封禁，仅回复+记录）
//
// 只处理精确/短查询，防止陌生人骚扰性触发；转发消息保持原「转发即删」流程（跳过）。

// HandlePrivateSpecialWord 处理私聊消息中的特殊词，返回是否已消费（true 则不再分发）。
func HandlePrivateSpecialWord(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) bool {
	// 转发消息：原消息来自群/频道（ForwardFromChat != nil，可定位删除）→ 让位给
	// appeal 的「转发即删」（删除被转发的残留消息）。
	// 原消息来自用户私聊时 ForwardFromChat == nil，appeal 无法转发即删 → 旧实现整条
	// 消息被静默丢弃（08-09 用户实测：转发「导航」给机器人零响应）。此情形降级走
	// 特殊词处理（导航→回复导航链接 / 签到→说明），不再静默。
	if msg.ForwardFromMessageID > 0 && msg.ForwardFromChat != nil {
		return false
	}
	// 服务消息/无发送者（如入群通知）→ 不处理
	if msg.From == nil {
		return false
	}
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return false
	}
	text = normalizeForDetection(text)
	if text == "" {
		return false
	}

	userName := msg.From.FirstName
	if msg.From.UserName != "" {
		userName = userName + " (@" + msg.From.UserName + ")"
	}

	// 导航问句（精确或含「导航」的短问句）→ 回复导航链接
	if text == "导航" || isNavQuery(text) {
		sourceMessageID := 0
		if text == "导航" {
			sourceMessageID = msg.MessageID
		}
		replyNav(bot, msg.Chat.ID, userName, msg.From.ID, "私聊", sourceMessageID)
		return true
	}
	// 签到 → 告知没有签到（私聊无群上下文，不删除不封禁；简介违规仅记录）
	if text == "签到" {
		_, bScore, _ := resolveBioForUncertain(bot, msg.From.ID, text, 0, 0, 0, false)
		txt := "ℹ️ 本群没有签到功能，请勿发送签到等试探内容。"
		if bScore >= probeBioBanScore {
			txt = "ℹ️ 本群没有签到功能。\n⚠️ 检测到你的账号简介含明显招嫖/广告内容，相关群组将按规则处理。"
			log.Printf("[私聊签到] %s(%d) 简介违规(评分%d) | %s", userName, msg.From.ID, bScore, text)
		}
		reply := tgbotapi.NewMessage(msg.Chat.ID, txt)
		tgapi.SendWithAutoDelete(bot, reply, common.DeleteDelay)
		log.Printf("[私聊特殊词] %s(%d) 回复签到说明", userName, msg.From.ID)
		return true
	}
	return false
}
