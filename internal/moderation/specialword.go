package moderation

import (
	"fmt"
	"log"
	"os"
	"strings"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

// ── 特殊词策略表 ─────────────────────────────────────────
//
// 垃圾号常用短词试探/引流（导航/签到/在/箜闲 等），
// 本地精确匹配处理，避免误伤正常聊天（如"我在上海"中的"在"）。
//
// 策略：
//   - 导航 → 回复搜索索引链接（精确命中；带上下文的导航问句走 isNavQuery 宽匹配）
//   - 签到 → 删除 + 警告（明确告知本群没有签到）+ 昵称/简介审核，违规直接封禁
//   - 在/箜闲/空闲（谐音试探）→ 删除 + 警告 + 昵称/简介审核，违规直接封禁

type specialAction int

const (
	actWarn     specialAction = iota // 删除 + 警告
	actReplyNav                      // 回复导航链接
)

var specialWords = map[string]specialAction{
	"导航": actReplyNav,
	"签到": actWarn,
	"在":  actWarn,
	"箜闲": actWarn,
	"空闲": actWarn,
}

// ──「在」的三重身份（08-09 P9 约定固化，未来改动前必读） ──
// 同一字「在」同时存在于三张表，语义各自独立：
//  1. specialWords["在"]=actWarn —— 裸发单字「在」→ 删+警告（R30 试探族）
//  2. shortWhitelist["在"]=true  —— 「在」作为其他短词成分时不记入轮换/试探统计（豁免）
//  3. knownProbeWords 无「在」    —— 但 在嘟/在渡/在岗/在呢 等「在X」家族靠成员词覆盖
// 行为合成：裸「在」精确拦截（删+警告，管理员已豁免见 P4）；「在X」组合词走各自家族规则；
// 普通语境（如“我在上海”里的“在”）长度>2 不进短词分支，不受影响。
// 修改任何一张表时须同步考虑另外两张的相互作用。

// 试探词违规封禁线（08-08 用户规则：审核其昵称和简介，判断违规就做封禁）：
// 昵称评分 ≥60（双词组合实锤，如 制服30+丝袜35=65、极品甜妹30+可约35；单日常词不触发）、
// 简介评分 ≥75（与 applyBioTier 实锤线一致：私聊大号/课表/双向机器人 等）。
const (
	probeNickBanScore = 60
	probeBioBanScore  = 75
)

// navQueryMaxLen 导航问句宽匹配的最大长度（字）。含「导航」且 ≤20 字视为问导航；
// 更长的句子/广告由前面的垃圾检测链先处置，能走到宽匹配说明消息本身干净。
const navQueryMaxLen = 20

const defaultSearchIndexUsername = "example_search_index"

func searchIndexUsername() string {
	if value := strings.Trim(strings.TrimSpace(os.Getenv("SEARCH_INDEX_USERNAME")), "@"); value != "" {
		return value
	}
	return defaultSearchIndexUsername
}

// replyNav 回复搜索导航链接（08-08 抽成公共函数：群精确匹配 / 群宽匹配 / 私聊 三处共用）
func replyNav(bot *tgbotapi.BotAPI, chatID int64, userName string, userID int64, groupName string) {
	username := searchIndexUsername()
	reply := fmt.Sprintf("🔍 **搜索导航**\n\n点击跳转搜索索引：@%s\n\nt.me/%s", username, username)
	navMsg := tgbotapi.NewMessage(chatID, reply)
	navMsg.ParseMode = "Markdown"
	tgapi.SendWithAutoDelete(bot, navMsg, common.DeleteDelay)
	log.Printf("[导航] %s(%d) in %s 回复导航链接", userName, userID, groupName)
}

// isNavQuery 判断消息是否为「问导航」类查询（有问导航 → 机器人回复搜索索引）。
// 归一化文本含「导航」且满足其一：整体 ≤navQueryMaxLen 字（覆盖 有问导航/怎么导航/我要导航 等），
	// 或含「有问」意图短语（覆盖完整的导航请求）；
// 其余长句交 AI，垃圾广告若含「导航」已被上层检测链拦截，到不了这里。
func isNavQuery(text string) bool {
	if !strings.Contains(text, "导航") {
		return false
	}
	if strings.Contains(text, "有问") {
		return true
	}
	return utf8.RuneCountInString(text) <= navQueryMaxLen
}

// probeViolation 试探词违规判定：昵称或简介任一达实锤线 → 封禁（纯函数，供测试）
func probeViolation(uScore, bScore int) bool {
	return uScore >= probeNickBanScore || bScore >= probeBioBanScore
}

// probeWarnReason 试探词的警告文案（08-08：签到要明确告知本群没有签到功能）
func probeWarnReason(text string) string {
	if text == "签到" {
		return "本群没有签到功能，请勿发送签到等试探内容，已删除并提醒。"
	}
	return "消息疑似垃圾试探内容，已删除并提醒。"
}

// handleSpecialWord 处理特殊短词（精确匹配，防误伤）
// 返回 true 表示已处理
func handleSpecialWord(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID, userID int64, userName, text string) bool {
	action, ok := specialWords[text]
	if !ok {
		return false
	}

	switch action {
	case actReplyNav:
		replyNav(bot, chatID, userName, userID, common.GetGroupName(chatID))
		return true

	case actWarn:
		// 08-09 P4 修复：管理员豁免（裸发「在/签到/箜闲」不删不警告）。
		// handleSpecialWord 提前到管理员检查之前（R30：导航/签到对管理员可见），
		// 副作用是管理员裸发「在」也会被删+警告——TG 无法删除管理员消息（错误被静默吞掉），
		// 但警告通知仍会发出且累计 warnCount。导航（actReplyNav）保留管理员可见（自测用）；
		// actWarn 分支管理员直接跳过，由 handler 后续的管理员检查兜底 return。
		if adm, ok := isChatAdmin(bot, chatID, userID); ok && adm {
			return false
		}
		// 08-09 5.1：新账号 + 试探特殊词（签到/箜闲/空闲）→ 直接封禁（新号试探=实锤）。
		// 「在」排除：日常应答词，新号也可能正常回应「在」，保持删+警告不升级（防误伤）。
		if text != "在" && isNewcomerOrYoungInChat(bot, chatID, userID) {
			log.Printf("[特殊词·新号] %s(%d) in %s 新账号发试探词「%s」 -> 封禁 | 首次见到≤7天",
				userName, userID, common.GetGroupName(chatID), truncate(text, 20))
			handleSpam(bot, msg, chatID, userID, userName, text, "ad", 0)
			return true
		}
		// 08-07 R27：试探词只删+警告时简介完全不参与——广州「签到」家族垃圾号
		// 20+ 个号简介全是「私聊大号：@xxx 我的课表 @xxx 双向机器人点： @xxx」实锤。
		// 08-08 用户规则升级：发签到 → 删除并警告 + 告知没有签到 + 审核昵称和简介，
		// 违规（昵称≥60 或 简介≥75）→ 直接封禁（不再只是禁言+投票）。
		// （正常用户简介 0 分、昵称 0 分，行为与之前一致，零误伤）
		_, bScore, _ := resolveBioForUncertain(bot, userID, text, 0, 0, 0, false)
		uScore, _ := usernameScore(userName)
		if probeViolation(uScore, bScore) && !bioActionCooldownActive(userID) {
			markBioAction(userID)
			log.Printf("[试探实锤] %s(%d) in %s 试探词+昵称/简介违规(昵称%d/简介%d) -> 封禁 | %s",
				userName, userID, common.GetGroupName(chatID), uScore, bScore, truncate(text, 30))
			if noBanGroup(chatID) {
				handleWarn(bot, msg, chatID, userID, userName, text, probeWarnReason(text))
				return true
			}
			handleSpam(bot, msg, chatID, userID, userName, text, "ad", 0)
			return true
		}
		// 删除 + 警告（签到告知没有签到）
		handleWarn(bot, msg, chatID, userID, userName, text, probeWarnReason(text))
		return true
	}
	return false
}

// isSpecialWord 判断是否为特殊词（供测试）
func isSpecialWord(text string) bool {
	_, ok := specialWords[text]
	return ok
}

// isModerationHelpQuery 识别群管产品的正常求助意图。只对白名单核心动作词配合疑问、
// 申请或群名上下文生效，不把泛化的“解/封”单字加入词表，也不影响包含广告证据的长文。
func isModerationHelpQuery(text string) bool {
	t := strings.TrimSpace(text)
	if utf8.RuneCountInString(t) > 30 {
		return false
	}
	hasAction := strings.Contains(t, "解封") || strings.Contains(t, "解禁") ||
		strings.Contains(t, "解除禁言") || strings.Contains(t, "申诉")
	if !hasAction {
		return false
	}
	for _, marker := range []string{"怎么", "如何", "哪里", "在哪", "申请", "为什么", "被封", "北京", "上海", "广州", "深圳", "中国"} {
		if strings.Contains(t, marker) {
			return true
		}
	}
	return t == "解封" || t == "解禁" || t == "申诉"
}

var _ = strings.TrimSpace
