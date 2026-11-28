package moderation

import (
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
	"tg-go-bot/internal/risk"
	"tg-go-bot/internal/telemetry"
	"tg-go-bot/internal/tgapi"
)

// ── 个人简介分析（08-07 R24：用户需求——简介过滤掉内容判断不了的垃圾号）──
//
// Telegram getChat(userID) 返回用户公开 bio（简介，公开信息）。垃圾号的真实意图
// 经常写在简介里（可约/上门/接码/卖号/加V），而聊天内容反而普通（在岗/稳定/好做）——
// 内容层无法判定时，简介就是决定性的证据（昵称×简介×内容 三源合一）。
//
// 缓存：内存 map，成功 24h、失败 5min（避免对同一用户反复 getChat；
// 失败短 TTL 防网络抖动时风暴重试，同时不让一次代理超时遮蔽账号信号一整小时）。
// 重启后自然重拉，无需持久化。
//
// 性能（08-07 评估后加固）：getChat 走 WAN 实测约 0.8-2s——拉取走原生 HTTP + 3s 总超时，
// 最多一次有限重试（tgapi.GetChatInfoDetailed，不占用无超时的共享 client，网络挂起不会卡死
// worker）。规则层在内容规则尚未作出结论时，使用同一份缓存/单飞结果做一次画像核验；成功缓存
// 24h、失败缓存 5min，避免每条消息重复访问，也避免把网络异常伪装成“无简介”。

type bioEntry struct {
	text      string
	ts        int64
	ok        bool
	status    bioStatus
	createdAt int64 // 账号创建时间（getChat date，08-09 5.1 机会性读取；官方 API 对用户不返回，多数为 0）
}

// bioStatus is deliberately separate from the bio text. An empty string can
// mean “the user has no public bio”, “Telegram rejected getChat”, or “the
// network timed out”; only the first one is a verified result.
type bioStatus uint8

const (
	bioStatusUnknown bioStatus = iota
	bioStatusResolved
	bioStatusNetworkUnavailable
	bioStatusRejected
)

func (s bioStatus) String() string {
	switch s {
	case bioStatusResolved:
		return "resolved"
	case bioStatusNetworkUnavailable:
		return "network_unavailable"
	case bioStatusRejected:
		return "rejected"
	default:
		return "unknown"
	}
}

func effectiveBioStatus(e bioEntry) bioStatus {
	if e.status != bioStatusUnknown {
		return e.status
	}
	if e.ok {
		return bioStatusResolved
	}
	// Entries written by the pre-status implementation used ok=false for all
	// failures. Treat them conservatively as unavailable instead of as empty.
	return bioStatusNetworkUnavailable
}

var (
	bioMu       sync.RWMutex
	bioCache    = map[int64]bioEntry{}
	bioInflight = map[int64]chan struct{}{}
)

const (
	bioTTLOk    = 24 * time.Hour
	bioTTLEmpty = 30 * time.Minute
	bioTTLFail  = 5 * time.Minute
)

func cachedBioEntry(userID int64) (entry bioEntry, found bool) {
	bioMu.RLock()
	defer bioMu.RUnlock()
	e, ok := bioCache[userID]
	if !ok {
		return bioEntry{}, false
	}
	ttl := bioTTLOk
	if effectiveBioStatus(e) != bioStatusResolved {
		ttl = bioTTLFail
	} else if strings.TrimSpace(e.text) == "" {
		ttl = bioTTLEmpty
	}
	if time.Now().Unix()-e.ts >= int64(ttl/time.Second) {
		return bioEntry{}, false
	}
	return e, true
}

// formatProfileBio 将 Telegram getChat 返回的 bio 与 personal_chat（个人主页关联频道）
// 合并为统一画像文本。不向关联频道追加 @ 或 t.me/，避免给正常技术/生活频道误加联系方式分。
func formatProfileBio(bio, personalChatTitle, personalChatUsername string) string {
	bio = strings.TrimSpace(bio)
	pcTitle := strings.TrimSpace(personalChatTitle)
	pcUser := strings.TrimSpace(personalChatUsername)
	pcLine := ""
	if pcTitle != "" && pcUser != "" {
		pcLine = "[关联频道] " + pcTitle + " (" + pcUser + ")"
	} else if pcTitle != "" {
		pcLine = "[关联频道] " + pcTitle
	} else if pcUser != "" {
		pcLine = "[关联频道] " + pcUser
	}
	if bio != "" && pcLine != "" {
		return bio + "\n" + pcLine
	}
	if pcLine != "" {
		return pcLine
	}
	return bio
}

// cachedBio 仅查缓存（不触发网络请求）。found 用于区分“成功查询但无简介”和未命中。
func cachedBio(userID int64) (text string, found bool) {
	e, found := cachedBioEntry(userID)
	if !found {
		return "", false
	}
	return e.text, true
}

func cachedBioStatus(userID int64) bioStatus {
	e, found := cachedBioEntry(userID)
	if !found {
		return bioStatusUnknown
	}
	return effectiveBioStatus(e)
}

// cachedBioNeedsReview 只复用仍在 TTL 内的简介，不触发 getChat。
// 本地快放行前用它挡住两类已知风险：任何正向简介分数，以及热更新后命中的高置信词。
func cachedBioNeedsReview(userID int64) bool {
	bio, found := cachedBio(userID)
	if !found || strings.TrimSpace(bio) == "" {
		return false
	}
	score, _ := bioScore(bio)
	if score > 0 {
		return true
	}
	_, hotKeyword := profileKeywordHit(bio)
	return hotKeyword
}

// ensureProfileForScreening guarantees that the local fast-pass has a verified
// profile result or an explicit unavailable/rejected state. It is called only
// after content rules have not already made a decision, so each active user is
// fetched at most once per cache window rather than on every message.
func ensureProfileForScreening(bot *tgbotapi.BotAPI, userID int64) bioStatus {
	if status := cachedBioStatus(userID); status != bioStatusUnknown {
		return status
	}
	getUserBio(bot, userID)
	status := cachedBioStatus(userID)
	if status == bioStatusUnknown {
		return bioStatusNetworkUnavailable
	}
	return status
}

// handleProfileUnavailable is the moderation-side fallback for a network/API
// profile failure. It does not assign a spam score. The message is removed
// from the live chat and sent to the existing community-review path; no-ban
// groups receive a warning instead of a restriction/ban.
func handleProfileUnavailable(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID, userID int64, userName, text string, messageAlreadyDeleted bool) bool {
	incStats(&statsProfileUnavailable)
	reason := "账号公开资料暂时无法从 Telegram 核验，消息已删除并提交人工复核。"
	if noBanGroup(chatID) {
		handleProfileNetworkNotice(bot, msg, chatID, userID, userName, text, messageAlreadyDeleted)
		return true
	}
	// This is an operational safety hold rather than a content score; it still
	// uses the punishment facade so moderation has no direct restriction path.
	punish.HoldForReview(bot, chatID, userID, "profile_unavailable")
	log.Printf("[画像核验·网络降级] %s(%d) in %s 画像未核验 -> 删除+禁言+投票 | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 40))
	// StartVote 自己负责删除原消息；删除队列按 chat/message 去重，因此 AI
	// 先删后投票和直接进入复核两种路径都保持幂等。
	// R121 P2：投票发起点被冷却/突发上限抑制时改走网络降级提示路径（删除+提示，
	// 不计违规、不升级警告——网络失败不是内容违规）。
	if !StartVote(bot, chatID, userID, userName, msg.MessageID, text, reason, ruleEvidence("Telegram网络状态", reason)) {
		handleProfileNetworkNotice(bot, msg, chatID, userID, userName, text, messageAlreadyDeleted)
	}
	return true
}

// handleProfileNetworkNotice is intentionally not handleWarn: a network/API
// failure is not a content violation and must not consume the user's warning
// budget or eventually escalate to a ban after repeated outages.
func handleProfileNetworkNotice(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID, userID int64, userName, text string, messageAlreadyDeleted bool) {
	started := time.Now()
	if !messageAlreadyDeleted {
		deleteMessageWithRetry(bot, chatID, msg.MessageID)
	}
	tgapi.EnqueueText(bot, chatID, "⚠️ 账号公开资料暂时无法核验，消息已暂缓处理。网络恢复后会重新检查。", "", common.DeleteDelay, tgapi.DeleteReasonBotMessage)
	log.Printf("[画像核验·网络降级] %s(%d) in %s 网络/API不可用 -> 删除+提示（不计违规、不升级警告） | %s", userName, userID, common.GetGroupName(chatID), truncate(text, 40))
	telemetry.RecordEvent(telemetry.Event{Type: "decision", ChatID: chatID, UserID: userID, Action: "network_degraded", Outcome: "queued", Duration: time.Since(started).Milliseconds(), Detail: "profile_unavailable"})
}

// getUserBio 读取用户个人简介（缓存优先，未命中才拉取）。网络失败时保留
// 上一次有效文本，但把状态标为 unavailable；这样已知风险不会被空响应覆盖，
// 同时规则层仍能看到“本次未完成新鲜核验”。
func getUserBio(bot *tgbotapi.BotAPI, userID int64) string {
	if entry, found := cachedBioEntry(userID); found {
		return entry.text
	}
	// 同一用户的突发消息只允许一个 getChat 请求，其余等待并复用结果。
	bioMu.Lock()
	if done, running := bioInflight[userID]; running {
		bioMu.Unlock()
		<-done
		bio, _ := cachedBio(userID)
		return bio
	}
	done := make(chan struct{})
	bioInflight[userID] = done
	bioMu.Unlock()
	defer func() {
		bioMu.Lock()
		if cur, ok := bioInflight[userID]; ok && cur == done {
			delete(bioInflight, userID)
			close(done)
		}
		bioMu.Unlock()
	}()

	// 缓存无值（未拉取过/已过期/失败已超 TTL）→ 重新拉取
	previous, hadPrevious := bioCacheEntry(userID)
	result := tgapi.GetChatInfoDetailed(bot, userID)
	status := bioStatusRejected
	if result.Status == tgapi.ChatInfoResolved {
		status = bioStatusResolved
	} else if result.Status == tgapi.ChatInfoUnavailable {
		status = bioStatusNetworkUnavailable
	}
	nowUnix := time.Now().Unix()
	entry := bioEntry{
		text:      formatProfileBio(result.Bio, result.PersonalChatTitle, result.PersonalChatUsername),
		ts:        nowUnix,
		ok:        status == bioStatusResolved,
		status:    status,
		createdAt: result.CreatedAt,
	}
	if status != bioStatusResolved && hadPrevious && strings.TrimSpace(previous.text) != "" {
		entry.text = previous.text
		entry.createdAt = previous.createdAt
	}
	bioMu.Lock()
	if len(bioCache) >= 16384 {
		for uid, e := range bioCache {
			ttl := bioTTLOk
			if effectiveBioStatus(e) != bioStatusResolved {
				ttl = bioTTLFail
			} else if strings.TrimSpace(e.text) == "" {
				ttl = bioTTLEmpty
			}
			if nowUnix-e.ts >= int64(ttl/time.Second) {
				delete(bioCache, uid)
			}
		}
		if len(bioCache) >= 16384 {
			bioCache = map[int64]bioEntry{}
		}
	}
	bioCache[userID] = entry
	bioMu.Unlock()
	if status != bioStatusResolved {
		log.Printf("[简介] getChat(%d) 状态=%s，尝试%d次；网络/接口状态独立记录，缓存窗口后重试 | %s", userID, status.String(), result.Attempts, result.Error)
	}
	return entry.text
}

func bioCacheEntry(userID int64) (bioEntry, bool) {
	bioMu.RLock()
	entry, ok := bioCache[userID]
	bioMu.RUnlock()
	return entry, ok
}

// isYoungAccount 账号是否「年轻」（getChat 返回的创建时间 ≤7 天）。
// 08-09 5.1：机会性信号——官方 Bot API 的 getChat 对普通用户不返回 date 字段，
// 若未来版本/网关返回则直接可用；当前主要依赖 isNewcomer（本地首次见到时间）。
// 只查缓存不触发网络（避免为每个试探消息加一次 getChat）；未知 → false（保守不升级）。
func isYoungAccount(bot *tgbotapi.BotAPI, userID int64) bool {
	bioMu.Lock()
	defer bioMu.Unlock()
	e, ok := bioCache[userID]
	if !ok || e.createdAt <= 0 {
		return false
	}
	age := time.Now().Unix() - e.createdAt
	return age < int64(newcomerWindow()/time.Second) && age >= 0
}
func isYoungAccountForChat(bot *tgbotapi.BotAPI, userID, chatID int64) bool {
	bioMu.Lock()
	defer bioMu.Unlock()
	e, ok := bioCache[userID]
	if !ok || e.createdAt <= 0 {
		return false
	}
	age := time.Now().Unix() - e.createdAt
	return age < int64(newcomerWindowForChat(chatID)/time.Second) && age >= 0
}

// isNewcomerOrYoung 新账号联合判定（本地首次见到 + 机会性 getChat date，任一命中即算新号）。
// 供试探升级路径统一调用。
func isNewcomerOrYoung(bot *tgbotapi.BotAPI, userID int64) bool {
	return isNewcomer(userID) || isYoungAccount(bot, userID)
}
func isNewcomerOrYoungInChat(bot *tgbotapi.BotAPI, chatID, userID int64) bool {
	return isNewcomerForChat(userID, chatID) || isYoungAccountForChat(bot, userID, chatID)
}

// resolveBioForUncertain 在「无法直接判断」的路径上解析简介（缓存优先 + 门控拉取）。
// 08-07 用户规则：能直接判断的直接处理，简介只在 拿不准 的路径（AI 审核/发起投票）才拉取——
// 直接判定路径（关键词/乱码/敏感短词/贝叶斯/联合评分）不调用本函数；最终本地快放行前
// 另由 ensureProfileForScreening 做一次有界的画像状态核验。
func resolveBioForUncertain(bot *tgbotapi.BotAPI, userID int64, text string, histLen, uScore, repeatCount int, isForward bool) (string, int, []string) {
	bio, _ := cachedBio(userID)
	if bioFetchWorthIt(text, histLen, uScore, repeatCount, isForward) {
		bio = getUserBio(bot, userID)
	}
	bScore, bReasons := bioScore(bio)
	return bio, bScore, bReasons
}

// bioHint 投票消息的简介提示（评分 ≥50 才展示，帮助群友判断——群友可直接看到简介，
// 但机器人把「简介即广告」的证据亮出来能显著影响投票方向）。
func bioHint(bScore int, bReasons []string) string {
	if bScore < 50 || len(bReasons) == 0 {
		return ""
	}
	return fmt.Sprintf("📛 该用户简介含广告特征（%d分）：%s", bScore, strings.Join(bReasons, "；"))
}

// applyBioTier 在「拿不准」路径上应用简介分级（懒拉取 + 动作）。
// 返回 (bio, bScore, bReasons, handled)：handled=true 表示已由简介定案
// （禁言+投票 / 删除+警告），调用方直接 return；false 表示继续交 AI，bio 信息随 aiTask 携带。
func applyBioTier(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, chatID, userID int64, userName, text string, histLen, uScore, repeatCount int, isForward bool) (string, int, []string, bool) {
	bio, bScore, bReasons := resolveBioForUncertain(bot, userID, text, histLen, uScore, repeatCount, isForward)
	if bScore > 0 && len(bReasons) > 0 {
		log.Printf("[简介] %s(%d) 简介评分 %d | %v", userName, userID, bScore, bReasons)
		if bScore >= 50 && strings.Contains(bio, "[关联频道]") {
			telemetry.RecordEvent(telemetry.Event{
				Type:    "personal_chat_hit",
				ChatID:  chatID,
				UserID:  userID,
				Action:  "profile_scored",
				Outcome: "matched",
				Detail:  fmt.Sprintf("bScore=%d", bScore),
			})
		}
	}
	// 08-09 5.1：新账号 + 简介广告特征（≥50）→ 直接封禁（新号+简介广告=垃圾号实锤）。
	// 老账号维持原有分级（≥75 投票 / ≥50 警告），不受影响。
	if bScore >= 50 && isNewcomerOrYoungInChat(bot, chatID, userID) {
		markBioAction(userID)
		log.Printf("[简介·新号] %s(%d) in %s 新账号简介含广告(评分%d) -> 封禁 | %v",
			userName, userID, common.GetGroupName(chatID), bScore, bReasons)
		evidence := ruleEvidence("账号简介规则", fmt.Sprintf("新账号 + 个人简介广告特征（简介评分%d）", bScore))
		newAccountEvidence := moderationEvidence{RuleID: "context.new-account", Source: "新账号上下文", Reason: "新账号与简介风险组合"}
		submitScoredDecision(scoredDecisionRequest{
			bot: bot, msg: msg, chatID: chatID, userID: userID, userName: userName,
			text: text, category: "ad", evidence: evidence,
			signals: []risk.Signal{
				signalWithPoints(evidence, "ad", bScore),
				signalWithPoints(newAccountEvidence, "ad", 35),
			},
			noBan: noBanDeleteNotice,
		})
		return bio, bScore, bReasons, true
	}
	// 08-12 R59：简介 ≥90（双飞/性瘾/卖淫/做爱 等性服务实锤 + 联系方式）→ 直接封禁。
	// 此类简介不存在“正常职业”误伤空间（正常简介不会写性行为词），无需社区投票；
	// R50 日志亦实锤：简介投票路径 100% 封禁，投票只是走过场。
	if bScore >= 90 {
		markBioAction(userID)
		log.Printf("[简介·实锤] %s(%d) in %s 简介高置信招嫖/卖淫(评分%d) -> 直接封禁 | %v",
			userName, userID, common.GetGroupName(chatID), bScore, bReasons)
		if noBanGroup(chatID) {
			handleWarn(bot, msg, chatID, userID, userName, text, "账号简介为明确招嫖/卖淫内容，已删除并提醒。")
			return bio, bScore, bReasons, true
		}
		evidence := ruleEvidence("账号简介规则", fmt.Sprintf("个人简介含明确色情/招嫖特征，评分%d达到限制阈值", bScore))
		submitScoredDecision(scoredDecisionRequest{
			bot: bot, msg: msg, chatID: chatID, userID: userID, userName: userName,
			text: text, category: "porn", evidence: evidence,
			signal: signalWithPoints(evidence, "porn", bScore), noBan: noBanDeleteNotice,
		})
		return bio, bScore, bReasons, true
	}
	// 简介实锤招嫖/广告（≥75）→ 禁言+投票（社区裁决，群友可见简介+提示佐证）
	if bScore >= 75 && !bioActionCooldownActive(userID) {
		markBioAction(userID)
		if noBanGroup(chatID) {
			handleWarn(bot, msg, chatID, userID, userName, text, "账号简介含明显招嫖/广告内容，已删除并提醒。")
			return bio, bScore, bReasons, true
		}
		log.Printf("[简介] %s(%d) in %s 简介高置信招嫖/广告(评分%d) -> 禁言+投票 | %s", userName, userID, common.GetGroupName(chatID), bScore, truncate(text, 30))
		scorePoints := reviewBandPoints(bScore)
		evidence := ruleEvidence("账号简介规则", fmt.Sprintf("个人简介广告特征评分%d，映射为复核档风险分%d", bScore, scorePoints))
		submitScoredDecision(scoredDecisionRequest{
			bot: bot, msg: msg, chatID: chatID, userID: userID, userName: userName,
			text: text, category: "ad", evidence: evidence,
			signal: reviewBandSignal(evidence, "ad", bScore), voteText: text,
			historyLen: histLen, usernameRisk: uScore, repeatCount: repeatCount, isForward: isForward,
			tag: "账号简介", noBan: noBanWarn,
		})
		return bio, bScore, bReasons, true
	}
	// 中等简介信号 + 其他可疑 → 删除+警告（防误伤正常职业简介）
	if bScore >= 50 && (uScore >= 35 || repeatCount >= 2) {
		handleWarn(bot, msg, chatID, userID, userName, text, "账号简介含广告/引流内容，已删除并提醒。")
		return bio, bScore, bReasons, true
	}
	return bio, bScore, bReasons, false
}

var cnMobileRe = regexp.MustCompile(`1[3-9]\d{9}`)

// hasBioContactSignal 与 bioScore 的联系方式定义保持一致，供低档次条投票兜底复用。
func hasBioContactSignal(bio string) bool {
	bio = normalizeForDetection(bio)
	return strings.Contains(bio, "t.me/") || strings.Contains(bio, "@") || cnMobileRe.MatchString(bio)
}

// bioScore 简介广告特征评分（0-100）。分数即简介内容的垃圾强度：
// 招嫖/陪聊词（高权重，简介写这些 = 号的本职）> 引流/售卖 > 联系方式 > 结构异常。
func bioScore(bio string) (int, []string) {
	if bio == "" {
		return 0, nil
	}
	raw := bio
	bio = normalizeForDetection(bio)

	score := 0
	var reasons []string
	add := func(points int, why string) {
		score += points
		reasons = append(reasons, why)
	}

	// 招嫖/陪聊（高权重）
	pornBioWords := []struct {
		w string
		s int
	}{
		{"可约", 45}, {"约炮", 45}, {"约泡", 45}, {"约爱", 40}, {"裸聊", 45}, {"果聊", 45},
		{"一夜情", 45}, {"泡友", 40}, {"上门", 40}, {"空降", 40}, {"同城", 35}, {"面付", 40},
		{"外围", 35}, {"学生妹", 40}, {"女大", 30}, {"自聊", 35}, {"陪聊", 35},
		{"口暴", 45}, {"口交", 45}, {"主奴", 40}, {"调教", 35}, {"丝袜", 30}, {"黑丝", 30},
		{"制服", 25}, {"幼态", 35}, {"童颜", 35}, {"白幼瘦", 35}, {"出鱼", 30},
		{"秒回", 25}, {"24小时", 20}, {"全天", 20}, {"价位", 20}, {"价格表", 20},
		// 08-07 实锤：极品大蜜形 简介只打到 25 分（词表太窄）——补招嫖人设/话术词。
		// 权重已按「最长词去重」标定：福利姬45/极品甜妹40 去重后单看即实锤档。
		{"甜妹", 30}, {"极品甜妹", 40}, {"大蜜", 25}, {"看主页", 20}, {"惊喜", 15},
		{"写真", 15}, {"福利姬", 45}, {"真人", 10}, {"妹妹", 10},
		{"私聊", 15}, {"加我", 15}, {"联系", 10},
		// 08-07 R27 实锤：广州「签到」家族 20+ 号简介全同
		// 「私聊大号：@xxx 我的课表 @xxx 双向机器人点： @xxx」——卖淫运营号签名句式。
		// 私聊大号 为短语（覆盖 私聊，最长词去重）；课表 为陪聊价目表暗语。
		{"私聊大号", 40}, {"双向机器人", 30}, {"课表", 25},
		// R158 实锤：北京/广州/深圳 批量招嫖号将广告全部挂在 personal_chat（个人主页关联频道），
		// 标题集中为「个人兼职…」「新人兼职…」，或在 bio 写「后花园 + t.me + 双向」。
		{"个人兼职", 45}, {"新人兼职", 45}, {"后花园", 30},
		// 08-12 R59 实锤：@example_user（小果酱）简介「双飞女同姐妹😍 t.me/+Example1… 性瘾孕妇爱啪啪😻 t.me/+Example2…」
		// 旧表只命中 t.me 得 15 分放行（AI 也误判 normal 0.95）——补性行为/性癖词族：
		// 简介语境 = 账号本职，写这些词的号即招嫖本体，权重直接拉到实锤档。
		{"双飞", 45}, {"女同", 40}, {"性瘾", 40}, {"啪啪", 30},
		{"做爱", 45}, {"性爱", 40}, {"上床", 30}, {"炮友", 40},
		{"陪睡", 40}, {"卖淫", 45}, {"援交", 45},
		{"鸡巴", 45}, {"阴道", 45}, {"操逼", 45}, {"乳交", 45},
	}
	// 引流/售卖/灰产
	adBioWords := []struct {
		w string
		s int
	}{
		{"接码", 30}, {"卡商", 30}, {"卖号", 30}, {"成品号", 30}, {"TG号", 30}, {"号商", 25},
		{"出售", 25}, {"批发", 15}, {"低价", 15},
		{"免费资源", 25}, {"资源群", 25}, {"福利", 20}, {"福利群", 25},
		{"刷单", 25}, {"日结", 25}, {"佣金", 20}, {"代刷", 25}, {"兼职", 15},
		{"博彩", 25}, {"菠菜", 25}, {"带单", 20}, {"红单", 20}, {"收米", 20},
		{"加V", 20}, {"加v", 20}, {"加微信", 20}, {"微信", 10}, {"QQ", 10},
		// 08-11 R57 联系方式变体（A1 规避：薇信/加薇=微信谐音、企鹅号=QQ 号）
		{"薇信", 25}, {"加薇", 25}, {"企鹅号", 20},
		// 08-12 R60 实锤：@柠萌🍃 简介「个人朋友圈 + t.me 邀请链接」= 引流（邀请进私域频道）。
		// 单独 朋友圈 20 分不上动作档，叠加 t.me/手机号/@ 组合才实锤（防「加我朋友圈看照片」误伤）。
		{"朋友圈", 20},
	}
	// 两个词表合并匹配，最长词优先去重后计分（同层不重复计分：福利姬 覆盖 福利、
	// 极品甜妹 覆盖 甜妹——08-07 规则卫生）
	var matchedBio []scoredWord
	for _, aw := range pornBioWords {
		if strings.Contains(bio, aw.w) {
			matchedBio = append(matchedBio, scoredWord{aw.w, "简介含招嫖/陪聊词「" + aw.w + "」", aw.s})
		}
	}
	for _, aw := range adBioWords {
		if strings.Contains(bio, aw.w) {
			matchedBio = append(matchedBio, scoredWord{aw.w, "简介含引流/售卖词「" + aw.w + "」", aw.s})
		}
	}
	bioMatches := dedupLongestWords(matchedBio)
	for _, m := range bioMatches {
		add(m.s, m.label)
	}

	// 简介复用热更新 AC，但强词本身只计 15 分：单独命中不会跨过新号
	// 直接处置线；若同时存在 t.me/@/手机号等联系入口，才由既有联合规则升级。
	if points, reason := profileKeywordScore(bio, "简介", 15, bioMatches); points > 0 {
		add(points, reason)
	}

	// 联系方式信号（简介留联系方式 = 引流）
	if strings.Contains(bio, "t.me/") {
		add(15, "简介含 t.me 链接")
	}
	if strings.Contains(bio, "@") {
		add(10, "简介含 @用户名")
	}
	if cnMobileRe.MatchString(bio) {
		add(20, "简介含手机号")
	}

	// 结构异常
	if strings.Contains(raw, "[关联频道]") && score >= 15 {
		add(15, "个人主页关联频道含引流/广告特征")
	}
	if containsZeroWidth(raw) {
		add(50, "简介含零宽字符（规避检测）")
	}

	if score > 100 {
		score = 100
	}
	return score, reasons
}

// ── 简介动作冷却 ─────────────────────────────────────────
// 简介高置信已投票后 24h 内不再重复因简介发起投票（防「投票判正常→下条消息又投票」死循环；
// 垃圾号会被投票封禁/内容层兜住，正常职业简介用户不受反复打扰）。

var (
	bioActMu sync.Mutex
	bioActTs = map[int64]int64{} // userID -> 上次因简介发起动作的 ts
)

func markBioAction(userID int64) {
	bioActMu.Lock()
	defer bioActMu.Unlock()
	now := time.Now().Unix()
	bioActTs[userID] = now
	// 简单清理：超过 500 条时清掉 48h 前的
	if len(bioActTs) > 500 {
		for id, ts := range bioActTs {
			if now-ts > 48*3600 {
				delete(bioActTs, id)
			}
		}
	}
}

func bioActionCooldownActive(userID int64) bool {
	bioActMu.Lock()
	defer bioActMu.Unlock()
	ts, ok := bioActTs[userID]
	return ok && time.Now().Unix()-ts < 24*3600
}
