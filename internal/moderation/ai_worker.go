package moderation

import (
	"container/heap"
	"log"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/risk"
	"tg-go-bot/internal/safego"
	"tg-go-bot/internal/telemetry"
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
	// 账号级加强审核信号：新号 + Telegram username 以 bot 结尾 + 本群首条消息。
	// 该信号不单独定罪，但不能被本地明确正常或 AI 正常缓存绕过。
	newBotFirstMessage bool
	// 可疑即删标记（08-08 R34）：提交时已当场删除原消息，处置阶段避免重复删除
	calibrationAllowText string
	msgDeleted           bool
	// 经济/招募式协同文案：首条同文案也必须先删并交 AI，不能被本地"明确正常"放行。
	campaignRisk bool
	// R68 封禁状态记忆：该账号曾被判 ad/porn（前科），AI 提示词补充强先验。
	adJudged bool
	// R66：该消息是转发图片（有 caption 的转发图片，R66 一律先删）
	hasPhoto bool
	// Preserve an uncaptioned, non-forwarded photo until Qwen evaluates its image.
	// A normal result must not leave a legitimate user's photo deleted.
	preserveMessageUntilResult bool
	enqueuedAt                 time.Time
	// ready gates worker execution until queue admission and the existing
	// pre-review delete step have completed. This prevents a fast worker from
	// racing the message lifecycle transition.
	ready chan struct{}
	// 画像请求由 Telegram 网络层明确返回 unavailable/rejected；这不是内容
	// 分数，但在高价值场景下 AI 判 normal 也不能据此静默放行。
	profileUnavailable bool
	messageVersion     int
	observeOnly        bool
	editedReview       bool
	temporalHint       string
	semanticHint       string // auxiliary candidate views; never used by deterministic rules
}

const (
	aiWorkerCount = 6   // 08-05 性能优化：本地 newapi 网关承受得起，4→6 提升并发吞吐
	aiQueueSize   = 512 // 08-05 性能优化：128→512，容纳转发/试探风暴的突发积压，降低队列满降级
	// A queued moderation result older than this is no longer useful enough to
	// justify a model call. Expiry never creates a moderation decision.
	aiTaskTTL = 2 * time.Minute
	// Bound how many higher-tier jobs can pass a waiting lower tier.
	aiHighPriorityBurstLimit   = 4
	aiNormalPriorityBurstLimit = 8
)

func aiSemanticReviewText(task *aiTask) string {
	if task == nil || strings.TrimSpace(task.semanticHint) == "" {
		if task == nil {
			return ""
		}
		return task.text
	}
	return task.text + "\n\n辅助视觉字符候选（仅供语义复核，不是规则命中或处置依据）：\n" + task.semanticHint
}

var (
	aiTaskCh     *aiTaskPriorityQueue
	aiFallbackCh chan *aiTask
	aiOnce       sync.Once
)

type aiTaskPriority uint8

const (
	aiPriorityHigh aiTaskPriority = iota
	aiPriorityElevated
	aiPriorityNormal
)

type queuedAITask struct {
	task     *aiTask
	priority aiTaskPriority
	sequence uint64
}

type aiTaskHeap []*queuedAITask

func (h aiTaskHeap) Len() int { return len(h) }
func (h aiTaskHeap) Less(i, j int) bool {
	if h[i].priority != h[j].priority {
		return h[i].priority < h[j].priority
	}
	return h[i].sequence < h[j].sequence
}
func (h aiTaskHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *aiTaskHeap) Push(x any)   { *h = append(*h, x.(*queuedAITask)) }
func (h *aiTaskHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	return x
}

// aiTaskPriorityQueue keeps admission bounded at 512 pending tasks while
// scheduling deterministic local risk classes. sequence provides FIFO ties.
// The semaphore counts queued items only, just like a bounded channel.
type aiTaskPriorityQueue struct {
	mu                   sync.Mutex
	items                aiTaskHeap
	slots                chan struct{}
	wake                 chan struct{}
	sequence             uint64
	highSinceElevated    int
	nonNormalSinceNormal int
}

func newAITaskPriorityQueue(capacity int) *aiTaskPriorityQueue {
	return &aiTaskPriorityQueue{slots: make(chan struct{}, capacity), wake: make(chan struct{}, aiWorkerCount)}
}

func (q *aiTaskPriorityQueue) enqueue(task *aiTask) bool {
	select {
	case q.slots <- struct{}{}:
	default:
		return false
	}
	q.mu.Lock()
	q.sequence++
	heap.Push(&q.items, &queuedAITask{task: task, priority: classifyAITaskPriority(task), sequence: q.sequence})
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return true
}

func (q *aiTaskPriorityQueue) pop() *aiTask {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return nil
	}
	selected := -1
	hasElevated := false
	hasNormal := false
	for _, item := range q.items {
		if item.priority == aiPriorityElevated {
			hasElevated = true
		} else if item.priority == aiPriorityNormal {
			hasNormal = true
		}
	}
	if hasNormal && q.nonNormalSinceNormal >= aiNormalPriorityBurstLimit {
		selected = firstAITaskAtPriority(q.items, aiPriorityNormal)
	} else if q.items[0].priority == aiPriorityHigh {
		switch {
		case !hasElevated || q.highSinceElevated < aiHighPriorityBurstLimit:
			selected = 0
		case hasElevated:
			selected = firstAITaskAtPriority(q.items, aiPriorityElevated)
		case hasNormal:
			selected = firstAITaskAtPriority(q.items, aiPriorityNormal)
		}
	} else {
		selected = 0
	}
	if selected < 0 {
		selected = 0
	}
	item := heap.Remove(&q.items, selected).(*queuedAITask)
	if item.priority == aiPriorityHigh {
		q.highSinceElevated++
		q.nonNormalSinceNormal++
	} else if item.priority == aiPriorityElevated {
		q.highSinceElevated = 0
		q.nonNormalSinceNormal++
	} else {
		q.highSinceElevated = 0
		q.nonNormalSinceNormal = 0
	}
	<-q.slots
	return item.task
}

func firstAITaskAtPriority(items aiTaskHeap, priority aiTaskPriority) int {
	best := -1
	for i, item := range items {
		if item.priority != priority {
			continue
		}
		if best < 0 || item.sequence < items[best].sequence {
			best = i
		}
	}
	return best
}

func (q *aiTaskPriorityQueue) depth() int {
	return len(q.slots)
}

func (q *aiTaskPriorityQueue) capacity() int {
	return cap(q.slots)
}

func classifyAITaskPriority(task *aiTask) aiTaskPriority {
	if task == nil {
		return aiPriorityNormal
	}
	if task.campaignRisk || (task.kwHint != nil &&
		(task.kwHint.Category == "ad" || task.kwHint.Category == "porn") && task.kwHint.Confidence >= 0.85) {
		return aiPriorityHigh
	}
	if task.temporalHint != "" || task.newBotFirstMessage || task.rotationActive || task.crossGroup ||
		task.uScore+task.cScore >= 100 || task.cScore >= 70 {
		return aiPriorityElevated
	}
	return aiPriorityNormal
}

// initAIWorkers 启动 AI worker 池（懒加载，进程生命周期只启动一次）
func initAIWorkers() {
	aiOnce.Do(func() {
		aiTaskCh = newAITaskPriorityQueue(aiQueueSize)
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
		startModelObserver()
		log.Printf("[审核] AI worker 池已启动: %d 并发", aiWorkerCount)
	})
}

func aiFallbackLoop() {
	for task := range aiFallbackCh {
		aiFallbackConsume(task)
	}
}

// aiFallbackConsume 消费一条降级任务。降级 lane 与主 lane（processAITask 的
// defer RecoverGoroutine）口径必须一致：单次消费 panic 只丢这一条任务，绝不能
// 让整个进程退出（systemd 重启期间 13 个群失去审核），也不能让 lane 少一个消费者。
func aiFallbackConsume(task *aiTask) {
	safego.RunRecovered("aiFallback", nil, func() {
		telemetry.ObserveQueueDepth("moderation_fallback", len(aiFallbackCh), cap(aiFallbackCh))
		waitAITaskReady(task)
		applyResult(task, aiFallback(task.kwHint, task.text, task.isForward), task.repeatCount)
	})
}

func aiWorkerLoop(id int) {
	for {
		task := aiTaskCh.pop()
		if task == nil {
			<-aiTaskCh.wake
			continue
		}
		telemetry.ObserveQueueDepth("moderation_ai", aiTaskCh.depth(), aiTaskCh.capacity())
		waitAITaskReady(task)
		processAITask(task)
	}
}

func waitAITaskReady(task *aiTask) {
	if task != nil && task.ready != nil {
		<-task.ready
	}
}

// submitAITask 提交 AI 审核任务（非阻塞；队列满时降级处理）
func submitAITask(task *aiTask) {
	initAIWorkers()
	if task.messageVersion == 0 && task.msg != nil && task.msg.MessageID > 0 {
		task.messageVersion = currentMessageVersion(task.chatID, task.msg.MessageID)
	}
	task.enqueuedAt = time.Now()
	task.ready = make(chan struct{})
	queueStage, queueCapacity, queueAdmitted := reserveAITask(task, aiTaskCh, aiFallbackCh)
	telemetry.ObserveQueue(queueStage, queueDepth(queueStage), queueCapacity, queueAdmitted)
	if !queueAdmitted {
		incStats(&statsQueueFull)
		incStats(&statsOverloadDrop)
		telemetry.RecordEvent(telemetry.Event{Type: "queue", Action: queueStage, Outcome: "rejected", Detail: "message_preserved_no_review"})
		log.Printf("[审核过载] AI与降级队列均满，保留原消息且不执行处罚 | %s", truncate(task.text, 40))
		return
	}
	// Text and forwarded-image reviews are removed before model analysis. An
	// ordinary uncaptioned photo is preserved until Qwen returns so a normal
	// result does not silently erase a legitimate user's content.
	if deleteBeforeAIResult(task) {
		task.msgDeleted = true
	}
	if deleteBeforeAIResult(task) && task.msg != nil && task.msg.MessageID > 0 {
		deleteMessageWithRetry(task.bot, task.chatID, task.msg.MessageID)
		incStats(&statsAIDeleted)
		log.Printf("[AI待判先删] %s(%d) in %s 已请求删除（AI 判定中） chat=%d msg=%d | %s",
			task.userName, task.userID, common.GetGroupName(task.chatID), task.chatID, task.msg.MessageID, truncate(task.text, 40))
	}
	if queueStage == "moderation_fallback" {
		incStats(&statsQueueFull)
		log.Printf("[审核] AI 队列已满，进入有界降级处理 | %s", truncate(task.text, 40))
	}
	close(task.ready)
}

func queueDepth(stage string) int {
	switch stage {
	case "moderation_fallback":
		return len(aiFallbackCh)
	default:
		return aiTaskCh.depth()
	}
}

func reserveAITask(task *aiTask, primary *aiTaskPriorityQueue, fallback chan *aiTask) (stage string, capacity int, admitted bool) {
	if primary.enqueue(task) {
		return "moderation_ai", primary.capacity(), true
	}
	select {
	case fallback <- task:
		return "moderation_fallback", cap(fallback), true
	default:
		return "moderation_fallback", cap(fallback), false
	}
}

func deleteBeforeAIResult(task *aiTask) bool {
	return task == nil || !task.preserveMessageUntilResult
}

// processAITask 执行 AI 分析并应用结果
func processAITask(task *aiTask) {
	defer common.RecoverGoroutine("aiWorker")
	correlationID := newModerationCorrelationID()
	analysisStarted := time.Now()
	queueWait := int64(0)
	if !task.enqueuedAt.IsZero() {
		queueWait = analysisStarted.Sub(task.enqueuedAt).Milliseconds()
	}
	if reason := aiTaskPreModelExpiryReason(task, analysisStarted); reason != "" {
		recordAITaskExpired(reason)
		if reason == "ttl_expired" && !task.editedReview {
			// This task may already have been deleted while waiting. Reuse the
			// existing unavailable-model path so it reaches human review instead of
			// disappearing without a verdict. Fallback evidence cannot auto-restrict.
			fallback := aiFallback(task.kwHint, task.text, task.isForward)
			if !deferUnavailablePhoto(task, fallback) {
				applyResultWithCorrelation(task, fallback, task.repeatCount, correlationID)
			}
		}
		return
	}
	// R94 多模态：带图任务先下载图片（worker 内，不阻塞消息处理）；
	// 下载失败/超限自动降级纯文本审核，不阻断判定链。
	visionStarted := time.Now()
	images := visionPhotoForTask(task)
	visionDownloadMs := time.Since(visionStarted).Milliseconds()
	// Photo retrieval can take seconds; recheck edited versions immediately
	// before model invocation so an obsolete caption does not consume Qwen work.
	if editedTaskExpired(task) {
		recordAITaskExpired("stale_message_version")
		return
	}
	modelUserName := modelReviewUserName(task)
	result := aiAnalyzeWithSignalsForChatUser(task.chatID, task.userID, aiSemanticReviewText(task), temporalReviewHistory(task.history, task.temporalHint), modelUserName, task.kwHint, task.uScore, task.cScore, task.uReasons, task.cReasons,
		task.repeatCount, task.rotationActive, task.rotationUsers, task.rotationTexts, task.shortCount, task.isForward,
		task.crossGroup, task.bioText, task.bioScore, task.bioReasons, task.isNewcomer, task.newBotFirstMessage, task.adJudged, images, correlationID)
	// R121 P4：补 chatId/userId——AI 判 normal 的事件此前不带身份，"漏放"（假阴性）
	// 指标恒为 0，无法做数据驱动的召回优化。仅新增遥测字段，不改变任何决策行为。
	primaryEvent := telemetry.Event{
		Type: "model_observation", Action: "primary", Outcome: "completed",
		ChatID: task.chatID, UserID: task.userID, MessageID: messageID(task.msg),
		CorrelationID: correlationID, StrategyFingerprint: StrategyFingerprint(),
		Duration: time.Since(analysisStarted).Milliseconds(), QueueWait: queueWait,
		Payload: map[string]any{
			"textExcerpt":      truncate(strings.TrimSpace(task.text), 240),
			"isForward":        task.isForward,
			"isEdited":         task.editedReview,
			"hasPhoto":         task.hasPhoto,
			"uncaptionedPhoto": task.hasPhoto && strings.TrimSpace(task.text) == "",
			"visionTriggered":  len(images) > 0,
			"visionImages":     len(images),
			"visionDownloadMs": visionDownloadMs,
			"historyLen":       len(task.history),
			"isNewcomer":       task.isNewcomer,
		},
	}
	if result == nil {
		primaryEvent.Outcome = "fallback"
	} else {
		primaryEvent.ModelCategory = result.Category
		primaryEvent.ModelConfidence = result.Confidence
	}
	telemetry.RecordEvent(primaryEvent)
	if deferUnavailablePhoto(task, result) {
		return
	}
	applyResultWithCorrelation(task, result, task.repeatCount, correlationID)
}

func aiTaskExpired(task *aiTask, now time.Time) bool {
	return task != nil && !task.enqueuedAt.IsZero() && now.Sub(task.enqueuedAt) >= aiTaskTTL
}

func aiTaskPreModelExpiryReason(task *aiTask, now time.Time) string {
	if editedTaskExpired(task) {
		return "stale_message_version"
	}
	if task != nil && aiTaskExpired(task, now) {
		return "ttl_expired"
	}
	return ""
}

func editedTaskExpired(task *aiTask) bool {
	if task == nil || !task.editedReview {
		return false
	}
	if task.messageVersion <= 0 || task.msg == nil || task.msg.MessageID <= 0 {
		return true
	}
	return currentMessageVersion(task.chatID, task.msg.MessageID) != task.messageVersion
}

func recordAITaskExpired(detail string) {
	telemetry.RecordEvent(telemetry.Event{Type: "queue", Action: "moderation_ai", Outcome: "expired", Detail: detail})
}

func deferUnavailablePhoto(task *aiTask, result *common.AnalysisResult) bool {
	return task != nil && task.preserveMessageUntilResult && result != nil && result.Origin == "ai_unavailable"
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
	applyResultWithCorrelation(task, result, repeatCount, "")
}

func applyResultWithCorrelation(task *aiTask, result *common.AnalysisResult, repeatCount int, correlationID string) {
	withCurrentMessageVersion(task, func() {
		if !task.observeOnly {
			enqueueModelObservation(task.text, correlationID)
		}
		applyResultForCurrentVersion(task, result, repeatCount, correlationID)
	})
}

func applyResultForCurrentVersion(task *aiTask, result *common.AnalysisResult, repeatCount int, correlationID string) {
	if task.observeOnly {
		return
	}
	// An edited message stays visible while Qwen reviews it. Only an explicit
	// primary-model ad/porn result may enter policy; unavailable/fallback and
	// normal results are non-punitive for this content-only review.
	if editedTask(task) && !editedResultMayEnterPolicy(task, result) {
		return
	}
	if editedTask(task) {
		// Edited content contributes only a review signal; never auto-restrict
		// from a content-only edit result.
		repeatCount = 0
		signal := reviewSignal(aiEvidence(result), result.Category)
		submitScoredDecision(scoredDecisionRequest{
			bot: task.bot, msg: task.msg, chatID: task.chatID, userID: task.userID,
			userName: task.userName, text: task.text, category: result.Category, tag: "编辑内容复核",
			evidence: aiEvidence(result), signal: signal, voteText: task.text,
			noBan: noBanWarn, skipProfileContext: true, correlationID: correlationID,
		})
		return
	}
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
		if task.profileUnavailable {
			// 网络/API 画像故障不是违规证据，因此不封禁；但原消息已经在
			// 提交 AI 前删除，必须保留人工复核出口，避免空画像造成漏判。
			handleProfileUnavailable(task.bot, task.msg, task.chatID, task.userID, task.userName, task.text, task.msgDeleted)
			return
		}
		// 非正常内容/昵称但 AI 判 normal：不封禁（正常），但必须警告提醒（不能静默放行）
		if warnAfterAINormal(task) {
			log.Printf("[可疑放行] %s(%d) in %s AI判normal但可疑 -> 删除+警告 | %s", task.userName, task.userID, common.GetGroupName(task.chatID), truncate(task.text, 40))
			handleWarn(task.bot, task.msg, task.chatID, task.userID, task.userName, task.text, "消息疑似敏感内容，已删除并提醒。请注意群规。")
			return
		}
		if result != nil {
			log.Printf("[审核] %s(%d) in %s -> 不追加处罚(%s %.2f) chat=%d msg=%d delete_requested=%t | %s",
				task.userName, task.userID, common.GetGroupName(task.chatID), result.Category, result.Confidence, task.chatID, messageID(task.msg), task.msgDeleted, truncate(task.text, 40))
		}
		if result != nil && !task.msgDeleted {
			recordCalibrationAllow(task.msg, task.calibrationAllowText, "ai_normal")
		}
		// AI normal 只表示本次不追加处罚。不能写“永久放行”缓存或自动训练 ham；
		// 只有人工确认的 normal 才能进入权威学习集，避免模型误判反向污染规则。
		return
	}

	// 不确定 → 临时禁言 + 投票（不封禁群 → 降级为删除+警告）
	settings := common.GetEffectivePolicy(task.chatID)
	// Only the configured primary model may reach automatic restriction.
	// A fallback can flag content, but requires a human review.
	if isUncertainWithAI(result, settings.AI) {
		evidence := aiEvidence(result)
		submitScoredDecision(scoredDecisionRequest{
			bot: task.bot, msg: task.msg, chatID: task.chatID, userID: task.userID, userName: task.userName,
			text: task.text, category: result.Category, repeatCount: repeatCount, evidence: evidence,
			signal: aiSignal(result, risk.Review), voteText: task.text, historyLen: len(task.history),
			usernameRisk: task.uScore, isForward: task.isForward, tag: "AI低置信", noBan: noBanWarn, correlationID: correlationID,
		})
		return
	}

	// 确定违规 → 处理
	if isAdOrPornWithAI(result, repeatCount, settings.AI) {
		evidence := aiEvidence(result)
		// 只有纯文本自证型高置信 AI 判定才允许写入全局文本缓存，避免依赖昵称/简介/转发/前科上下文的
		// AI 判定把普通短句写入全局缓存并误杀其他正常群友。
		allowCache := utf8.RuneCountInString(strings.TrimSpace(task.text)) >= 10 &&
			!task.isForward && !task.hasPhoto && !task.adJudged &&
			task.bioScore < 20 && adBoostFromReasons(task.uReasons) == 0
		submitScoredDecision(scoredDecisionRequest{
			bot: task.bot, msg: task.msg, chatID: task.chatID, userID: task.userID, userName: task.userName,
			text: task.text, category: result.Category, repeatCount: repeatCount, evidence: evidence,
			signal: aiSignal(result, risk.Restrict), noBan: noBanDeleteNotice, allowTextCache: allowCache, correlationID: correlationID,
		})
	}
}

func editedTask(task *aiTask) bool {
	return task != nil && task.editedReview && task.messageVersion > 0
}

func modelReviewUserName(task *aiTask) string {
	if task != nil && task.editedReview {
		return "group-member"
	}
	if task == nil {
		return ""
	}
	return task.userName
}

func editedResultMayEnterPolicy(task *aiTask, result *common.AnalysisResult) bool {
	return editedTask(task) && result != nil && result.Origin == "ai" &&
		(result.Category == "ad" || result.Category == "porn") && !isUncertainWithAI(result, common.GetEffectivePolicy(task.chatID).AI)
}

func warnAfterAINormal(task *aiTask) bool {
	if task == nil || task.preserveMessageUntilResult {
		return false
	}
	// A weak account score or a short greeting during a rotation is useful
	// for routing to AI, but repeating it must not accumulate punishments.
	return task.cScore >= 35 || task.campaignRisk ||
		(task.nameInText && task.cScore >= 20 && adBoostFromReasons(task.uReasons) > 0) ||
		(task.isForward && (task.hasPhoto || (fromChannel(task.msg) && len(task.history) <= 1)))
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
