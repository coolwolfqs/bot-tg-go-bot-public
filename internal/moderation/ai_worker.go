package moderation

import (
	"log"
	"strings"
	"sync"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

// ── AI 审核 worker 池 ────────────────────────────────────
//
// 目的：消息处理（本地关键词、历史记录）与 AI 识别解耦。
// 之前每条消息在 worker 内同步等 AI（最长 30s），群多消息多时，
// 4 个 worker 全被 AI 占用 → 消息积压。现在 AI 调用独立并发池，
// 消息处理瞬时完成，AI 慢不再阻塞收包。
//
// 并发度固定（不随消息量增长），避免打爆 AI 服务器。

// aiTask AI 审核任务
type aiTask struct {
	bot         *tgbotapi.BotAPI
	msg         *tgbotapi.Message
	chatID      int64
	userID      int64
	userName    string
	text        string
	history     []string
	kwHint      *common.AnalysisResult
	repeatCount int
	// 联合评分（本地算法输出，供 AI 参考）
	uScore   int
	cScore   int
	uReasons []string
	cReasons []string
	// 超短消息多账号轮换试探信号（08-03：Dv/Salma/Tukaram/Piyush 轮发洗咪/好做）
	rotationActive bool
	rotationUsers  int
	rotationTexts  int
	// 跨群轮换信号（08-09 5.2：同一账号 30 分钟内 ≥2 个不同群发超短非白名单词）
	crossGroup bool
	shortCount int  // 该用户历史中非白名单超短消息条数（换词累计）
	isForward  bool // 该消息是转发（广告号换账号转发其他群内容引流，转发动作本身是信号）
	nameInText bool // 消息包含发送者本人昵称/用户名（自我引流，08-05 新增）
	persona    bool // 人设式引流文案（卖惨/学生/颜值人设，08-05 由 handler 计算后传入）
	// 个人简介信号（08-07 R24：简介过滤内容判断不了的垃圾号）
	bioText    string
	bioScore   int
	bioReasons []string
	// 账号年龄信号（08-11 R57：机器人 7 天内首次见到=新号；垃圾号全是新注册号）
	isNewcomer bool
	// 可疑即删标记（08-08 R34）：提交时已当场删除原消息，处置阶段避免重复删除
	msgDeleted bool
	// 经济/招募式协同文案：首条同文案也必须先删并交 AI，不能被本地“明确正常”放行。
	campaignRisk bool
}

const (
	aiWorkerCount = 6   // 08-05 性能优化：本地 newapi 网关承受得起，4→6 提升并发吞吐
	aiQueueSize   = 512 // 08-05 性能优化：128→512，容纳转发/试探风暴的突发积压，降低队列满降级
)

var (
	aiTaskCh     chan *aiTask
	aiFallbackCh chan *aiTask
	aiOnce       sync.Once
)

// initAIWorkers 启动 AI worker 池（懒加载，进程生命周期只启动一次）
func initAIWorkers() {
	aiOnce.Do(func() {
		aiTaskCh = make(chan *aiTask, aiQueueSize)
		// Queue saturation must not execute Telegram API calls on the update
		// handling goroutine.  Keep a small bounded local-decision lane so an
		// AI burst degrades predictably without increasing update latency.
		aiFallbackCh = make(chan *aiTask, 64)
		for i := 0; i < aiWorkerCount; i++ {
			go aiWorkerLoop(i)
		}
		for i := 0; i < 2; i++ {
			go aiFallbackLoop()
		}
		log.Printf("[审核] AI worker 池已启动: %d 并发", aiWorkerCount)
	})
}

func aiFallbackLoop() {
	for task := range aiFallbackCh {
		applyResult(task, aiFallback(task.kwHint, task.text, task.isForward), task.repeatCount)
	}
}

func aiWorkerLoop(id int) {
	for task := range aiTaskCh {
		processAITask(task)
	}
}

// submitAITask 提交 AI 审核任务（非阻塞；队列满时降级处理）
func submitAITask(task *aiTask) {
	initAIWorkers()
	// 状态机约束：只有本地规则无法确定的消息才进入 AI；进入 AI 的原消息一律先删，
	// AI 只决定后续封禁、人工复核或不追加处罚，不能让待判内容在群里停留。
	task.msgDeleted = true
	if task.msg != nil && task.msg.MessageID > 0 {
		deleteMessageWithRetry(task.bot, task.chatID, task.msg.MessageID)
		incStats(&statsAIDeleted)
		log.Printf("[AI待判先删] %s(%d) in %s 消息已删除（AI 判定中） | %s",
			task.userName, task.userID, common.GetGroupName(task.chatID), truncate(task.text, 40))
	}
	select {
	case aiTaskCh <- task:
	default:
		// 队列满：降级。有关键词嫌疑 → 按不确定走投票；否则放行。
		// The fallback lane is bounded as well; the final goroutine fallback is
		// intentionally only a last resort and still keeps the update path free.
		incStats(&statsQueueFull) // 08-09 P10：周期统计
		log.Printf("[审核] AI 队列已满，降级处理 | %s", truncate(task.text, 40))
		select {
		case aiFallbackCh <- task:
		default:
			// 两级有界队列都满时，原消息已经删除；不再启动无上限 goroutine，避免 AI
			// 故障叠加流量高峰造成 goroutine/内存雪崩。记录丢弃供 8099 告警。
			incStats(&statsOverloadDrop)
			log.Printf("[审核过载] AI与人工降级队列均满，原消息已删除但未追加处罚 | %s", truncate(task.text, 40))
		}
	}
}

// processAITask 执行 AI 分析并应用结果
func processAITask(task *aiTask) {
	defer common.RecoverGoroutine("aiWorker")
	result := aiAnalyze(task.text, task.history, task.userName, task.kwHint, task.uScore, task.cScore, task.uReasons, task.cReasons,
		task.repeatCount, task.rotationActive, task.rotationUsers, task.rotationTexts, task.shortCount, task.isForward,
		task.crossGroup, task.bioText, task.bioScore, task.bioReasons, task.isNewcomer)
	applyResult(task, result, task.repeatCount)
}

// adBoostFromReasons 昵称广告特征加权分（0-100，只统计真实广告信号）：
// 引流词/色情词/零宽/bot 命中 → 计分；通用弱信号（长串随机字母、纯数字、数字+名词）
// 不计——正常英文/拼音昵称（如 wangxiaoming88）不得因 AI 误判 ad 被加权放大成封禁（误杀防护）。
// 返回 0-0.40 的置信度增量（/250 折算，与原 uScore/250 同量纲）。
func adBoostFromReasons(uReasons []string) float64 {
	strong := 0
	for _, r := range uReasons {
		switch {
		case strings.Contains(r, "色情/引流词"):
			strong += 30
		case strings.Contains(r, "引流词"):
			strong += 25
		case strings.Contains(r, "零宽"):
			strong += 50
		case strings.Contains(r, "机器人"):
			strong += 30
		}
	}
	if strong > 100 {
		strong = 100
	}
	return float64(strong) / 250.0
}

// applyResult 根据分析结果执行动作（放行/警告/投票/封禁）
func applyResult(task *aiTask, result *common.AnalysisResult, repeatCount int) {
	// ── 昵称广告特征 → 提升判定置信度（08-05 用户方向：姓名出现广告也是增加置信度）──
	// 用户名评分高（昵称自带引流词/零宽/bot）说明账号本身就是广告号：
	// 即使 AI 仅给出中等置信（0.55-0.70），也应加权到实锤档（0.70+ 封禁）。
	// boost = adSignal/250：上门(+25)→+0.10、自聊+女大(+60)→+0.24、零宽(+50)→+0.20（上限 0.95）
	// 08-05 避免误杀：仅对「真实广告信号」（引流词/色情词/零宽/bot）加权，
	// 通用弱信号（长串随机字母/纯数字/数字+名词）不参与——正常英文/拼音昵称 + AI 误判不会因此被放大封禁。
	if result != nil && (result.Category == "ad" || result.Category == "porn") {
		boost := adBoostFromReasons(task.uReasons)
		if boost > 0 {
			result.Confidence += boost
			if result.Confidence > 0.95 {
				result.Confidence = 0.95
			}
			log.Printf("[置信度提升] %s(%d) 昵称广告特征 -> %s %.0f%%(+%.0f%%) | %s",
				task.userName, task.userID, result.Category, result.Confidence*100, boost*100, truncate(task.text, 40))
		}
	}

	if result == nil || result.Category == "normal" {
		// 非正常内容/昵称但 AI 判 normal：不封禁（正常），但必须警告提醒（不能静默放行）
		if isSuspicious(task) {
			log.Printf("[可疑放行] %s(%d) in %s AI判normal但可疑 -> 删除+警告 | %s", task.userName, task.userID, common.GetGroupName(task.chatID), truncate(task.text, 40))
			handleWarn(task.bot, task.msg, task.chatID, task.userID, task.userName, task.text, "消息疑似敏感内容，已删除并提醒。请注意群规。")
			return
		}
		// 放行日志（便于复盘漏网消息）
		log.Printf("[审核] %s(%d) in %s -> 放行(%s %.2f) | %s",
			task.userName, task.userID, common.GetGroupName(task.chatID), result.Category, result.Confidence, truncate(task.text, 40))
		// AI normal 只表示本次不追加处罚。不能写“永久放行”缓存或自动训练 ham；
		// 只有人工确认的 normal 才能进入权威学习集，避免模型误判反向污染规则。
		return
	}

	// 不确定 → 临时禁言 + 投票（不封禁群 → 降级为删除+警告）
	settings := common.GetEffectiveSettings(task.chatID)
	if isUncertainWithAI(result, settings.AI) {
		if noBanGroup(task.chatID) {
			handleWarn(task.bot, task.msg, task.chatID, task.userID, task.userName, task.text, "消息疑似敏感内容，已删除并提醒。")
			return
		}
		tgapi.EnqueueRestrict(task.bot, task.chatID, task.userID, "ai_vote")
		StartVote(task.bot, task.chatID, task.userID, task.userName, task.msg.MessageID, task.text, bioHint(task.bioScore, task.bioReasons))
		return
	}

	// 确定违规 → 处理
	if isAdOrPornWithAI(result, repeatCount, settings.AI) {
		handleSpam(task.bot, task.msg, task.chatID, task.userID, task.userName, task.text, result.Category, repeatCount)
	}
}

// isSuspicious 判断消息/昵称是否有非正常特征（高分/人设/零宽）
// AI 判 normal 时用于决定是否仍需警告提醒。
// 08-05 性能优化：直接复用 task 携带的联合评分（handler 已算好 uScore/cScore/persona），
// 不再重复计算 usernameScore + contentScore（此前每条 AI normal 结果都白算两遍）。
func isSuspicious(task *aiTask) bool {
	u, c, persona := task.uScore, task.cScore, task.persona
	if u >= 35 || c >= 35 || persona {
		return true
	}
	// 消息包含本人昵称 + 任一可疑信号（昵称带广告词/内容有嫌疑）→ 自我引流兜底（08-05）
	if task.nameInText && (u >= 20 || c >= 20) {
		return true
	}
	if containsZeroWidth(task.userName) || containsZeroWidth(task.text) {
		return true
	}
	// 首条经济/招募式协同文案也不能因 AI 判 normal 而静默放行：提交 AI 时原消息已删除，
	// 这里保留删除+提醒，避免同一文案在不同群轮换时第一条漏在群里。
	if task.campaignRisk {
		return true
	}
	// 多账号轮换试探活跃期：非白名单超短消息 → 兜底删+警告（AI 判 normal 也不能静默放行）
	if task.rotationActive && isShortProbeText(task.text) {
		return true
	}
	// 08-09 5.2：跨群轮换活跃期：非白名单超短消息 → 同样兜底删+警告
	if task.crossGroup && isShortProbeText(task.text) {
		return true
	}
	// 08-09 R41 补漏：转发自频道 + 本群孤立首条（无历史）→ 删除。
	// 垃圾号典型签名：新号入群首动作即转发自家频道广告（R40 一天一丸 / R41 最新风口
	// 连续实锤，干净昵称+无本地信号时旧判定全 false → AI 判 normal 连删都不删）。
	// 与 R19 孤立首条同构（垃圾家族裸发短词 vs 转发频道广告）；R34 删除不惩罚（可重发），
	// 正常用户首条消息即转发频道的概率低。
	if task.isForward && fromChannel(task.msg) && len(task.history) <= 1 {
		return true
	}
	return false
}

// fromChannel 是否转发自频道（垃圾号转发自家频道广告引流，R25 核心场景）
func fromChannel(msg *tgbotapi.Message) bool {
	if msg == nil {
		return false
	}
	if msg.ForwardFromChat != nil {
		return msg.ForwardFromChat.Type == "channel"
	}
	return msg.ForwardOrigin != nil && msg.ForwardOrigin.Type == "channel"
}
