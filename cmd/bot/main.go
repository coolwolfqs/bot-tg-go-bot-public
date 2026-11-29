package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/admin"
	"tg-go-bot/internal/admission"
	"tg-go-bot/internal/agent"
	"tg-go-bot/internal/appeal"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/controlapi"
	"tg-go-bot/internal/lifecycle"
	"tg-go-bot/internal/model"
	"tg-go-bot/internal/moderation"
	"tg-go-bot/internal/platform"
	"tg-go-bot/internal/punish"
	"tg-go-bot/internal/registry"
	"tg-go-bot/internal/telemetry"
	"tg-go-bot/internal/tgapi"
	"tg-go-bot/internal/whitelist"
)

type moderationRuntimeAdapter struct{}

// pollingAllowedUpdates is explicit because Telegram does not include
// chat_member in the default update set. Keep this list aligned with the
// router's supported update types so the bot-member gate is not silently
// disabled after a restart or another client changes the previous setting.
func pollingAllowedUpdates() []string {
	return []string{"message", "edited_message", "callback_query", "my_chat_member", "chat_member"}
}

// newTelegramBotClient is installed before NewBotAPI calls getMe. Keeping
// startup, webhook cleanup, polling and ordinary sends on the same bounded
// transport prevents the first network call from bypassing the timeout,
// circuit and concurrency policy used by the rest of the bot.
func newTelegramBotClient() *http.Client {
	transport := &http.Transport{
		DisableKeepAlives:  true,
		DisableCompression: false,
		ForceAttemptHTTP2:  false,
		TLSNextProto:       map[string]func(string, *tls.Conn) http.RoundTripper{}, // 空 map 禁用 h2，强制 HTTP/1.1
	}
	return &http.Client{
		Transport: tgapi.InstrumentTransport(transport),
		Timeout:   30 * time.Second,
	}
}

// newBotAPIWithRetry keeps startup alive while the transparent Telegram
// proxy is recovering. NewBotAPIWithClient calls getMe synchronously; a
// transient EOF/timeout must not turn into a systemd restart loop that drops
// all private commands until the next successful boot.
func newBotAPIWithRetry(token, endpoint string, client *http.Client, sleep func(time.Duration)) *tgbotapi.BotAPI {
	bot, _ := newBotAPIWithRetryContext(context.Background(), token, endpoint, client, sleep)
	return bot
}

// newBotAPIWithRetryContext keeps startup retries cancellable. A shutdown
// signal must not leave the process sleeping through the full backoff or start
// a new Telegram client after the process owner has already stopped.
func newBotAPIWithRetryContext(ctx context.Context, token, endpoint string, client *http.Client, sleep func(time.Duration)) (*tgbotapi.BotAPI, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if sleep == nil {
		sleep = func(delay time.Duration) {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
			case <-timer.C:
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
	}
	backoff := time.Second
	for attempt := 1; ; attempt++ {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		bot, err := tgbotapi.NewBotAPIWithClient(token, endpoint, client)
		if err == nil {
			if attempt > 1 {
				log.Printf("[启动] Telegram API 已恢复，第 %d 次探活成功", attempt)
			}
			return bot, nil
		}
		log.Printf("[启动] 创建 Bot 失败，第 %d 次重试（%s 后）: %s", attempt, backoff, tgapi.SanitizeError(err))
		sleep(backoff)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}

func (moderationRuntimeAdapter) EngineRuntime() controlapi.EngineRuntime {
	m := moderation.RuntimeMetricsSnapshot()
	d := tgapi.DeleteQueueMetricsSnapshot()
	a := tgapi.ActionQueueMetricsSnapshot()
	return controlapi.EngineRuntime{
		AIWorkers: m.AIWorkers, AIQueueDepth: m.AIQueueDepth, AIQueueCapacity: m.AIQueueCapacity,
		FallbackDepth: m.FallbackDepth, AIDegraded: m.AIDegraded, PendingVotes: m.PendingVotes,
		MessageWorkers: m.MessageWorkers, CallbackWorkers: m.CallbackWorkers,
		VoteActionWorkers: m.VoteActionWorkers, VoteSendWorkers: m.VoteSendWorkers,
		VoteActionDepth: m.VoteActionDepth, VoteActionCapacity: m.VoteActionCapacity,
		VoteSendDepth: m.VoteSendDepth, VoteSendCapacity: m.VoteSendCapacity,
		DeletePending: d.Pending, DeleteInFlight: d.InFlight, DeleteSuccess: d.Success, DeleteFailures: d.Failures,
		ActionPending: a.Pending, ActionInFlight: a.InFlight, ActionSuccess: a.Success, ActionFailures: a.Failures,
		ActionReleasePending: a.ReleasePending, ActionEnforcementPending: a.EnforcementPending, ActionOldestPendingAgeSeconds: a.OldestPendingAgeSecs,
		Window:     controlapi.RuntimeWindow{Messages: m.Window.Messages, Warns: m.Window.Warns, Bans: m.Window.Bans, Votes: m.Window.Votes, AICalls: m.Window.AICalls, AIFailures: m.Window.AIFailures, AIFailRate: m.Window.AIFailRate, AIDeleted: m.Window.AIDeleted, QueueDepth: m.Window.QueueDepth, QueueFull: m.Window.QueueFull, OverloadDrop: m.Window.OverloadDrop, Degraded: m.Window.Degraded, CacheHits: m.Window.CacheHits, AdminUnknown: m.Window.AdminUnknown, ProfileUnavailable: m.Window.ProfileUnavailable, HandlerAvgMs: m.Window.HandlerAvgMs, HandlerMaxMs: m.Window.HandlerMaxMs},
		AdminCache: controlapi.AdminCacheRuntime{Groups: m.AdminCache.Groups, LastSuccessAt: m.AdminCache.LastSuccessAt, LastFailureAt: m.AdminCache.LastFailureAt, Refreshes: m.AdminCache.Refreshes, Failures: m.AdminCache.Failures, Stale: m.AdminCache.Stale},
	}
}

// buildInfoForControlAPI 把 `--version` 的同源取值映射为 Control API 的
// BuildInfo（R116）。两者共用 buildProvenance()，不存在第二份实现。
// SHA256 为空表示运行中的可执行文件无法哈希，此时 API 省略该子字段。
func buildInfoForControlAPI() controlapi.BuildInfo {
	prov := buildProvenance()
	return controlapi.BuildInfo{
		Version:   prov.Version,
		Revision:  prov.Revision,
		SHA256:    prov.SHA256,
		GoVersion: prov.GoVersion,
		Modified:  prov.Modified == "true",
		Module:    prov.Module,
	}
}

func telegramNetworkSnapshotForControlAPI() controlapi.TelegramNetworkSnapshot {
	snapshot := tgapi.TelegramNetworkSnapshot()
	methods := make(map[string]controlapi.TelegramNetworkMethodSnapshot, len(snapshot.Methods))
	for method, item := range snapshot.Methods {
		methods[method] = controlapi.TelegramNetworkMethodSnapshot{
			State: string(item.State), ConsecutiveFailures: item.ConsecutiveFailures,
			LastSuccessAt: item.LastSuccessAt, LastFailureAt: item.LastFailureAt, LastError: item.LastError,
		}
	}
	return controlapi.TelegramNetworkSnapshot{
		State: string(snapshot.State), ConsecutiveFailures: snapshot.ConsecutiveFailures,
		LastMethod: snapshot.LastMethod, LastFailureMethod: snapshot.LastFailureMethod,
		LastSuccessAt: snapshot.LastSuccessAt, LastFailureAt: snapshot.LastFailureAt,
		LastError: snapshot.LastError, Methods: methods,
	}
}

func (moderationRuntimeAdapter) LearningRuntime() controlapi.LearningRuntime {
	r := moderation.LearningSnapshot()
	return controlapi.LearningRuntime{SchemaVersion: r.SchemaVersion, GeneratedAt: r.GeneratedAt, EventCount: r.EventCount, SpamCount: r.SpamCount, NormalCount: r.NormalCount, Summary: r.Summary, Proposals: r.Proposals, Warnings: r.Warnings}
}

func (moderationRuntimeAdapter) ScoringRules() []controlapi.ScoringRule {
	rules := moderation.ScoringRuleCatalog()
	result := make([]controlapi.ScoringRule, 0, len(rules))
	for _, rule := range rules {
		result = append(result, controlapi.ScoringRule{ID: rule.ID, DefaultScore: rule.DefaultScore, Description: rule.Description})
	}
	return result
}

func main() {
	// Must run before anything else: --version/--help are self-describing and
	// must not load config, open state files or construct a Telegram client.
	// An unrecognised argument also exits here rather than falling through to
	// a full startup, which would create a second bot competing for updates.
	if code, done := handleProvenanceFlags(os.Args, os.Stdout, os.Stderr); done {
		os.Exit(code)
	}

	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	moderation.SetStrategyBuildRevision(buildRevision)
	startupCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()
	tasks := lifecycle.New(startupCtx)
	runCtx := tasks.Context()

	// 加载配置
	configPath := os.Getenv("CONFIG_PATH")
	if configPath == "" {
		configPath = "/opt/tg-unban-bot/config.json"
	}
	loadSetupCredentialsFile(filepath.Dir(configPath))

	cfg, err := common.LoadJSONConfig(configPath)
	if err != nil {
		log.Fatalf("加载配置失败: %v", err)
	}
	common.SetConfig(cfg)
	common.SetConfigPath(configPath)
	if err := telemetry.ConfigureStore(telemetry.DefaultStorePath()); err != nil {
		log.Printf("警告: 初始化业务事件存储失败，指标仅保留内存窗口: %v", err)
	}
	if err := model.Configure(model.DefaultRegistryPath(), model.DefaultSecretPath(), model.DefaultLegacyAgentPath()); err != nil {
		log.Fatalf("初始化模型中心失败: %v", err)
	}
	if err := model.Load(); err != nil {
		log.Fatalf("加载模型中心失败: %v", err)
	}
	stopModelDiscovery := model.StartAutoDiscovery(15 * time.Minute)
	defer stopModelDiscovery()
	if err := agent.Configure(agent.DefaultPath()); err != nil {
		log.Fatalf("初始化 Agent 配置失败: %v", err)
	}
	if err := agent.Load(); err != nil {
		log.Printf("警告: 加载 Agent 配置失败（使用默认环境服务）: %v", err)
	}
	if err := agent.ConfigureProfiles(agent.DefaultProfilesPath()); err != nil {
		log.Fatalf("初始化 Agent 场景配置失败: %v", err)
	}
	if err := agent.LoadProfiles(); err != nil {
		log.Fatalf("加载 Agent 场景配置失败: %v", err)
	}
	common.StartSettingsWatchContext(runCtx)
	if err := whitelist.Configure(whitelist.DefaultPath()); err != nil {
		log.Fatalf("初始化白名单失败: %v", err)
	}
	if err := whitelist.Load(); err != nil {
		log.Printf("警告: 加载白名单失败（将使用空名单，等待自动同步）: %v", err)
	}

	log.Println("============================================")
	log.Println("  Telegram 解封助手 + 群管机器人 (Go 版)")
	log.Println("============================================")
	log.Printf("  托管群组: %d 个", len(cfg.ManagedGroups))
	for _, g := range cfg.ManagedGroups {
		log.Printf("    • %s", g.Name)
	}
	log.Printf("  配置文件: %s", configPath)
	log.Printf("  用户私聊机器人 → 选群 → 自动解封/解禁")
	log.Printf("  AI 内容审核: 群内发 /modon 开启")

	// 对所有托管群开启审核（R38：开关归一到 common，/modoff 持久化，重启不重置）
	common.InitForAllGroups(cfg.ManagedGroups)

	// 加载管理功能数据
	dataPath := os.Getenv("DATA_PATH")
	if dataPath == "" {
		dataPath = "/opt/tg-unban-bot/data.json"
	}
	if err := admin.InitData(dataPath); err != nil {
		log.Printf("警告: 加载数据失败（不影响核心功能）: %v", err)
	}
	admin.StartDataWatchContext(runCtx)
	if err := admission.Configure(admission.DefaultStatePath()); err != nil {
		log.Fatalf("初始化入群审核状态失败: %v", err)
	}
	if err := admission.Load(); err != nil {
		log.Printf("警告: 加载入群审核状态失败（将从空状态启动）: %v", err)
	}
	admission.StartPersistLoopContext(runCtx)
	// All automatic ban actions consult the same admission state at enqueue
	// time and immediately before execution.  Explicit admin /ban and /kick
	// commands use the direct Telegram API and remain human overrides.
	tgapi.SetBanGuard(admission.AllowAutomaticBan)
	punish.SetAdmissionPolicy(punish.AdmissionPolicy{
		IsPending:         admission.IsPending,
		IsPendingForGroup: admission.IsPendingForGroup,
		QueuePendingMute:  admission.QueuePendingMute,
	})

	// 创建 bot。统一 transport 提前到 getMe 之前，避免启动探活绕过
	// 超时、熔断和全局 Telegram 并发闸门；网络抖动时由内部退避重试，
	// 不让 systemd 把机器人反复拉起又立即杀掉。
	bot, err := newBotAPIWithRetryContext(startupCtx, cfg.BotToken, tgbotapi.APIEndpoint, newTelegramBotClient(), nil)
	if err != nil {
		if startupCtx.Err() != nil {
			log.Printf("启动被取消: %v", startupCtx.Err())
			return
		}
		log.Fatalf("创建 Bot 失败: %v", err)
	}
	log.Printf("  机器人: @%s", bot.Self.UserName)
	controlapi.SetComponentHealth("telegram", "ready", fmt.Sprintf("@%s 已通过 getMe", bot.Self.UserName))
	controlapi.SetComponentHealth("bot", "ready", "进程已完成启动探活")

	// 停止旧 webhook，使用 polling
	// 08-06 修复重启丢消息：优先从上次断点（update_offset.txt）继续拉取，
	// 只有首次运行（无断点）才 DropPendingUpdates 丢弃 24h 积压，避免重放风暴。
	lastOffset := loadLastUpdateOffset()
	initializeUpdateOffset(lastOffset)
	dropPending := lastOffset <= 0
	if _, err := tgapi.RequestWithRetry(bot, tgbotapi.DeleteWebhookConfig{DropPendingUpdates: dropPending}); err != nil {
		log.Printf("警告: 删除 webhook 失败: %s", tgapi.SanitizeError(err))
	}
	if dropPending {
		log.Printf("更新断点: 首次运行，丢弃 24h 积压")
	} else {
		log.Printf("更新断点: 从 update_id=%d 继续拉取（重启不丢消息）", lastOffset)
	}

	// 删除任务在独立持久化队列中重放；启动时先加载历史 outbox，避免重启
	// 后残留消息只能等下一次业务触发才被发现。
	tgapi.SetDeleteFailureHook(admin.RecordDeleteFailure)
	tgapi.StartDeleteQueue(bot)
	tgapi.StartActionQueue(bot)
	tgapi.StartSendQueue()
	controlapi.SetComponentHealth("delete-queue", "ready", "删除 outbox worker 已启动")
	controlapi.SetComponentHealth("action-queue", "ready", "处罚 action worker 已启动")
	controlapi.SetComponentHealth("send-queue", "ready", "统一发送 worker 已启动")
	// R115：遗留登记表 msglog 已删除（删除由 delete_queue/outbox 单一执行）。
	// 这里只保留一行安全检查：若磁盘上仍有非空遗留文件，提示人工核对。
	warnLegacyRegistryFile()
	admin.StartSystemMessageCleanupMonitorContext(runCtx, bot)
	platform.StartOwnerGuardMonitorContext(runCtx, bot)

	// 设置 polling（从断点继续；首次为 0+1=1，配合 dropPending 丢弃积压）
	// 08-07 R16：自定义轮询替换库 GetUpdatesChan——失败指数退避 + 断连 >2 分钟私聊告警
	u := tgbotapi.NewUpdate(lastOffset + 1)
	u.Timeout = 10
	u.AllowedUpdates = pollingAllowedUpdates()
	shutdownCh := make(chan struct{})
	updates := pollUpdatesLoop(bot, u, shutdownCh)
	// ── 注册业务模块到路由平台 ──
	// 新模块 = 新建 internal/xxx 包 + 这里加一行 Register，平台零改动
	admin.Register(router)
	appeal.Register(router)
	moderation.Register(router)
	agent.Register(router)
	platform.Register(router)
	admin.RecoverPendingCaptchas(bot)

	// 机器人是配置与能力契约的权威来源；8099 仅通过本机 Control API 对接。
	controlapi.SetTelegramNetworkProvider(telegramNetworkSnapshotForControlAPI)
	controlapi.SetReconciliationProvider(func(ctx context.Context, req controlapi.ReconciliationRequest) (map[string]any, error) {
		return appeal.ReconcileAppeal(ctx, bot, appeal.ReconciliationRequest{
			UserID: req.UserID, ChatID: req.ChatID, Action: req.Action,
			FromUnix: req.FromUnix, ToUnix: req.ToUnix, Apply: req.Apply, Confirm: req.Confirm,
		})
	})
	controlapi.SetRuntimeProvider(moderationRuntimeAdapter{})
	controlapi.SetScoringProvider(moderationRuntimeAdapter{})
	controlapi.SetComponentHealth("model", "ready", "模型中心已加载")
	// R116：把与 `--version` 同源的构建自述注入 Control API（`/health` 的 data.build）。
	// 控制台因此无需再执行二进制即可读到运行中的版本/revision；未注入时该字段省略。
	controlapi.SetBuildInfo(buildInfoForControlAPI())
	controlAddr := os.Getenv("CONTROL_API_ADDR")
	if controlAddr == "" {
		controlAddr = "127.0.0.1:18081"
	}
	controlServer := controlapi.New(controlAddr, os.Getenv("CONTROL_API_TOKEN"))
	controlapi.SetComponentHealth("control-api", "starting", "Control API 正在启动")
	if err := controlServer.Start(); err != nil {
		log.Fatalf("启动 Control API 失败: %v", err)
	}
	controlapi.SetComponentHealth("control-api", "ready", controlAddr)

	// 管理员缓存后台刷新：启动预热，之后每周全量拉取各托管群管理员；
	// ChatMember 事件即时更新，群消息热路径不再同步访问 GetChatMember。
	moderation.BayesInitContext(runCtx)
	// R142：验证超时自助解封——申诉侧查询"该群验证是否已超时"，免累计上限。
	appeal.SetCaptchaTimeoutLookup(admission.IsTimedOutForGroup)
	appeal.SetStartHook(admin.ClearDMUnreachable)
	appeal.SetSuccessHook(func(userID, chatID int64, action string) {
		if action == "unban" {
			moderation.ReleaseUserAfterUnban(userID)
		}
		if action == "unmute" {
			admission.ReleaseByAppeal(userID, chatID)
		}
	})
	moderation.StartAdminCacheRefreshContext(runCtx, bot)
	// 管理员缓存和自动白名单均由 managed_groups 派生。配置发布后立即
	// 收敛；若进程在中间退出或磁盘短暂失败，启动及定时补偿会重放。
	// group_state 和手工白名单不是派生状态，刻意不参与此流程。
	moderation.StartManagedGroupDerivedStateReconcilerContext(runCtx)
	controlapi.SetComponentHealth("admin-cache", "starting", "管理员缓存正在预热")

	// 08-09 P5：AI 降级/恢复告警走 R29 断连告警同通道（ALERT_CHAT_ID）
	moderation.SetAIAlertHook(func(msg string) {
		if alertChatID := loadAlertChatID(); alertChatID != 0 {
			tgapi.SafeSend(bot, tgbotapi.NewMessage(alertChatID, msg))
		}
	})

	// 08-09：词表外置 + 热加载（wordlists.json，零重启加词）
	moderation.StartWordlistWatchContext(runCtx)

	// 08-09 P10：周期统计日志（5 分钟，处理/封禁/警告/AI 健康等）
	moderation.LogStatsLoopContext(runCtx)
	// 人工最终裁决每两小时由 AI 按分类规范聚合分析，仅生成待审核规则提案；
	// 正式词库仍必须通过 System ChangeSet，防止误判自动污染生产规则。
	moderation.StartLearningCycleContext(runCtx)

	// 兑底：未匹配任何模块的回调（对话过期提示）
	router.Register(&registry.Handler{
		Name:       "platform:callback-fallback",
		Stage:      registry.StageFallback,
		EventKinds: []registry.EventKind{registry.EventCallback},
		Match: func(u tgbotapi.Update) bool {
			return u.CallbackQuery != nil
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			cq := u.CallbackQuery
			tgapi.SafeAnswerCallback(bot, cq.ID, "")
			if cq.Message != nil {
				editMsg := tgbotapi.NewEditMessageText(cq.Message.Chat.ID, cq.Message.MessageID, "⏰ 对话已过期，请重新发送 /start")
				tgapi.Send(bot, editMsg)
			}
			return true
		},
	})

	// 启动定时任务：清理过期投票 + 统计数据落盘
	tasks.Go("vote-cleanup", func(ctx context.Context) {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				moderation.CleanExpiredVotes(bot)
				moderation.CleanExpiredHistory() // 08-09 P3：history 定时清扫（防无界增长）
				common.FlushGroupState()         // R38：群审核开关状态持久化（/modoff 重启不丢）
				admin.FlushData()
			}
		}
	})

	// ── 更新处理 worker 池 ──
	// 限制并发处理数，防止单条慢消息（如 AI 调用超时 30s）阻塞整个平台。
	// 任一 worker 内 panic 会被 handleUpdate 恢复，不影响其他 worker。
	const workerCount = 8
	workChs := make([]chan tgbotapi.Update, workerCount)
	const callbackWorkerCount = 4
	callbackCh := make(chan tgbotapi.Update, 128)
	var wg sync.WaitGroup
	for i := 0; i < workerCount; i++ {
		workChs[i] = make(chan tgbotapi.Update, 64)
		wg.Add(1)
		go func(ch <-chan tgbotapi.Update) {
			defer wg.Done()
			for u := range ch {
				processUpdateContext(runCtx, bot, u)
			}
		}(workChs[i])
	}
	for i := 0; i < callbackWorkerCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for u := range callbackCh {
				processUpdateContext(runCtx, bot, u)
			}
		}()
	}

	log.Println("  Application started")

	// 更新断点定时落盘（每 30 秒 + 退出时），重启后从断点继续拉取
	tasks.Go("offset-flusher", func(ctx context.Context) {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				flushUpdateOffset()
			}
		}
	})

	log.Printf("  开始接收更新... (worker=%d)", workerCount)

	// 主循环：只负责收更新入队，不处理业务逻辑
loop:
	for {
		select {
		case <-startupCtx.Done():
			log.Println("收到退出信号，正在关闭...")
			tasks.Stop()
			close(shutdownCh) // 停止自定义轮询（避免退出后仍向 workCh 投递）
			break loop

		case update, ok := <-updates:
			if !ok {
				log.Println("更新通道已关闭")
				break loop
			}
			// 回调走独立 lane：投票的网络动作不能被普通群消息占满；同一
			// 回调自身通过 votesMu/幂等 claim 保证并发安全。
			if update.CallbackQuery != nil {
				if !dispatchUpdate(update, callbackCh, shutdownCh) {
					break loop
				}
				continue
			}
			// 普通消息按群分片，保持同一群的本地规则顺序，同时允许不同群并行。
			if !dispatchUpdate(update, workChs[updateShard(update, workerCount)], shutdownCh) {
				break loop
			}
		}
	}

	for _, ch := range workChs {
		close(ch)
	}
	close(callbackCh)
	wg.Wait()
	tasks.Stop()
	tasks.Wait()
	tgapi.StopSendQueue(context.Background())
	tgapi.StopActionQueue(context.Background())
	tgapi.StopDeleteQueue(context.Background())
	// 退出前落盘最终断点
	flushUpdateOffset()
	// 08-07 R11 修复：退出前落盘拦截样本（此前仅定时器保存，重启前 1 分钟内的学习丢失）
	moderation.PersistNow()
	if err := admission.PersistNow(); err != nil {
		log.Printf("退出前保存入群审核状态失败: %v", err)
	}
	// R38：退出前落盘群审核开关状态（/modoff 等显式选择重启不丢）
	common.FlushGroupState()
	// R132：自动封禁台账改为去抖落盘，退出前必须强制 flush，避免丢失最近 2 秒的同步记录。
	punish.FlushAutomaticBans()
	shutdownCtx, cancelControl := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelControl()
	if err := controlServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("关闭 Control API 失败: %v", err)
	}
	log.Println("所有 worker 已退出，进程结束")
}

// updateShard 保证同一聊天的更新按 Telegram 顺序串行处理，同时让不同群并行。
func updateShard(update tgbotapi.Update, workers int) int {
	if workers <= 1 {
		return 0
	}
	var key int64
	switch {
	case update.Message != nil && update.Message.Chat != nil:
		key = update.Message.Chat.ID
	case update.EditedMessage != nil && update.EditedMessage.Chat != nil:
		key = update.EditedMessage.Chat.ID
	case update.ChannelPost != nil && update.ChannelPost.Chat != nil:
		key = update.ChannelPost.Chat.ID
	case update.EditedChannelPost != nil && update.EditedChannelPost.Chat != nil:
		key = update.EditedChannelPost.Chat.ID
	case update.CallbackQuery != nil && update.CallbackQuery.Message != nil && update.CallbackQuery.Message.Chat != nil:
		key = update.CallbackQuery.Message.Chat.ID
	case update.ChatMember != nil:
		key = update.ChatMember.Chat.ID
	case update.MyChatMember != nil:
		key = update.MyChatMember.Chat.ID
	case update.CallbackQuery != nil:
		key = update.CallbackQuery.From.ID
	default:
		key = int64(update.UpdateID)
	}
	return int(uint64(key) % uint64(workers))
}

// ── 更新断点持久化（08-06） ──
// 重启后从上次断点继续拉取 Telegram 更新，不再丢消息。
// 首次运行（无断点文件）才丢弃积压（避免 24h 重放风暴）。
const updateOffsetPath = "/opt/tg-unban-bot/update_offset.txt"

// resolveUpdateOffsetPath R157：优先 UPDATE_OFFSET_PATH，其次跟随 CONFIG_PATH 同目录
// （修复 63 预发环境因默认写 /opt/tg-unban-bot 导致的 persist_failed 刷屏），默认回落生产路径。
func resolveUpdateOffsetPath() string {
	if p := strings.TrimSpace(os.Getenv("UPDATE_OFFSET_PATH")); p != "" {
		return p
	}
	if cfg := strings.TrimSpace(os.Getenv("CONFIG_PATH")); cfg != "" {
		return filepath.Join(filepath.Dir(cfg), "update_offset.txt")
	}
	return updateOffsetPath
}

var (
	offsetMu        sync.Mutex
	lastUpdateID    int
	offsetDirty     bool
	dispatchedOrder []int
	dispatched      = map[int]bool{}
	completed       = map[int]bool{}
)

// loadLastUpdateOffset 读取上次断点（0 = 无断点/文件损坏）
func loadLastUpdateOffset() int {
	data, err := os.ReadFile(resolveUpdateOffsetPath())
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// initializeUpdateOffset loads the durable baseline before the first update
// enters the ordered commit window.
func initializeUpdateOffset(id int) {
	offsetMu.Lock()
	lastUpdateID = id
	offsetDirty = false
	dispatchedOrder = nil
	dispatched = map[int]bool{}
	completed = map[int]bool{}
	offsetMu.Unlock()
}

// trackDispatchedUpdate adds an update to the commit window. A Telegram
// offset is only durable after every earlier dispatched update has completed;
// this prevents a crash between enqueue and handler completion from skipping
// a message on the next process start.
func trackDispatchedUpdate(id int) {
	if id <= 0 {
		return
	}
	offsetMu.Lock()
	defer offsetMu.Unlock()
	if id <= lastUpdateID || dispatched[id] {
		return
	}
	dispatched[id] = true
	dispatchedOrder = append(dispatchedOrder, id)
}

// markUpdateProcessed advances the durable commit window only through a
// contiguous prefix. Workers may finish out of order across shards, but an
// update can never make a later update durable by itself.
func markUpdateProcessed(id int) {
	if id <= 0 {
		return
	}
	offsetMu.Lock()
	defer offsetMu.Unlock()
	if !dispatched[id] {
		return
	}
	completed[id] = true
	commitCompletedLocked()
}

// forgetDispatchedUpdate removes an update that was read from the polling
// channel but could not be sent to a worker because shutdown started.
func forgetDispatchedUpdate(id int) {
	offsetMu.Lock()
	defer offsetMu.Unlock()
	if !dispatched[id] {
		return
	}
	delete(dispatched, id)
	delete(completed, id)
	for i, pendingID := range dispatchedOrder {
		if pendingID == id {
			dispatchedOrder = append(dispatchedOrder[:i], dispatchedOrder[i+1:]...)
			break
		}
	}
	commitCompletedLocked()
}

func commitCompletedLocked() {
	for len(dispatchedOrder) > 0 {
		id := dispatchedOrder[0]
		if !completed[id] {
			return
		}
		if id > lastUpdateID {
			lastUpdateID = id
			offsetDirty = true
		}
		delete(dispatched, id)
		delete(completed, id)
		dispatchedOrder = dispatchedOrder[1:]
	}
}

// dispatchUpdate applies backpressure without making shutdown wait forever on
// a full worker lane. It registers the update before the send so a very fast
// worker cannot complete it before it enters the commit window.
func dispatchUpdate(update tgbotapi.Update, dst chan<- tgbotapi.Update, shutdown <-chan struct{}) bool {
	trackDispatchedUpdate(update.UpdateID)
	select {
	case dst <- update:
		return true
	case <-shutdown:
		forgetDispatchedUpdate(update.UpdateID)
		return false
	}
}

// flushUpdateOffset 原子落盘断点（30 秒一次 + 退出时）
func flushUpdateOffset() {
	offsetMu.Lock()
	defer offsetMu.Unlock()
	if !offsetDirty {
		return
	}
	target := resolveUpdateOffsetPath()
	tmp := target + ".tmp"
	if err := common.GuardedWriteFile(tmp, []byte(strconv.Itoa(lastUpdateID)), 0o600); err != nil {
		reportUpdateOffsetPersistFailure(err)
		return
	}
	if err := os.Rename(tmp, target); err != nil {
		reportUpdateOffsetPersistFailure(err)
		return
	}
	offsetDirty = false
}

// updateOffsetFailLogAt 上次断点落盘告警时间（调用方持有 offsetMu，无需原子）。
var updateOffsetFailLogAt int64

// reportUpdateOffsetPersistFailure R113 B4：断点落盘失败此前完全静默——磁盘故障时
// offset 长期不推进（安全方向：宁可重放），但运维无从察觉"每次重启都在重放积压"。
func reportUpdateOffsetPersistFailure(err error) {
	now := time.Now().Unix()
	if now-updateOffsetFailLogAt >= 30 {
		updateOffsetFailLogAt = now
		log.Printf("[平台] 更新断点落盘失败：offset 不会推进，重启后将从更早的 offset 重放积压更新: %v", err)
	}
	telemetry.RecordEvent(telemetry.Event{Type: "update_offset", Outcome: "persist_failed", Error: tgapi.SanitizeError(err), Detail: fmt.Sprintf("update=%d", lastUpdateID)})
}

// router 是全局更新分发器，main 启动时注册各模块 handler
var router = registry.New()

// handleUpdate 路由更新到对应的模块（通过注册表分发）
func processUpdateContext(ctx context.Context, bot *tgbotapi.BotAPI, update tgbotapi.Update) {
	if ctx == nil {
		ctx = context.Background()
	}
	const maxAttempts = 3
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		err := handleUpdate(bot, update)
		if err == nil {
			markUpdateProcessed(update.UpdateID)
			return
		}
		if attempt == maxAttempts {
			appendUpdateDeadLetter(update, attempt, err)
			markUpdateProcessed(update.UpdateID)
			return
		}
		delay := time.Duration(attempt) * 250 * time.Millisecond
		log.Printf("[平台] 更新处理失败，%s 后重试 update=%d attempt=%d: %s", delay, update.UpdateID, attempt, tgapi.SanitizeError(err))
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			// Shutdown leaves this update uncommitted so the next process can
			// replay it from the durable Telegram offset.
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return
		case <-timer.C:
		}
	}
}

func handleUpdate(bot *tgbotapi.BotAPI, update tgbotapi.Update) (err error) {
	// panic 恢复：单条更新异常进入有界重试/DLQ，不影响路由平台
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("update handler panic: %v", r)
			log.Printf("[平台] 处理更新 panic: %v\n%s", r, debug.Stack())
		}
	}()

	// R130：群内命令消息 5 秒后自动删除（纯卫生动作，不消费更新；对所有人生效，
	// 因此放在白名单旁路之前、与命令处理解耦）。写入失败不影响命令处理。
	platform.ScheduleCommandAutoDelete(bot, update)

	router.Dispatch(bot, update)
	return nil
}

// warnLegacyRegistryFile 是 R115 的安全网：遗留登记表文件已不再被读取或写入
// （删除行为由 delete_queue/delete_outbox.jsonl 单一执行）。若目标目录里仍存在
// **非空**的遗留文件（生产为 0 字节空文件），只打一行 WARN 提示人工核对，
// 不解析、不建表、不影响启动。
func warnLegacyRegistryFile() {
	dir := filepath.Dir(os.Getenv("CONFIG_PATH"))
	if dir == "" || dir == "." {
		dir = "/opt/tg-unban-bot"
	}
	path := filepath.Join(dir, "msglog.jsonl")
	if info, err := os.Stat(path); err == nil && info.Size() > 0 {
		log.Printf("[启动] 发现遗留登记表 %s（%d 字节）：R115 起已忽略该文件，请人工核对后删除", path, info.Size())
	}
}

func updateDeadLetterPath() string {
	if path := strings.TrimSpace(os.Getenv("UPDATE_DLQ_PATH")); path != "" {
		return path
	}
	if path := strings.TrimSpace(os.Getenv("CONFIG_PATH")); path != "" {
		return filepath.Join(filepath.Dir(path), "update-dlq.jsonl")
	}
	return "/opt/tg-unban-bot/update-dlq.jsonl"
}

// updateDLQMaxBytes DLQ 单文件上限（R113 B4：只增不减会在长期故障下写满磁盘）。
const updateDLQMaxBytes = 8 << 20

// rotateUpdateDeadLetterIfNeeded 按大小轮转 DLQ：超过上限时把当前文件改名为
// .1（POSIX rename 覆盖旧副本），保证最多保留两份、总占用有界。
func rotateUpdateDeadLetterIfNeeded(path string) {
	info, err := os.Stat(path)
	if err != nil || info.Size() < updateDLQMaxBytes {
		return
	}
	if err := os.Rename(path, path+".1"); err != nil {
		log.Printf("[平台] update DLQ 轮转失败 %s: %v", path, err)
		return
	}
	log.Printf("[平台] update DLQ 已轮转到 %s.1（超过 %d 字节）", path, updateDLQMaxBytes)
}

func appendUpdateDeadLetter(update tgbotapi.Update, attempts int, err error) {
	event := map[string]any{
		"at":       time.Now().UTC().Format(time.RFC3339Nano),
		"type":     "telegram_update",
		"updateId": update.UpdateID,
		"attempts": attempts,
		"error":    tgapi.SanitizeError(err),
	}
	if update.Message != nil && update.Message.Chat != nil {
		event["chatId"] = update.Message.Chat.ID
	}
	if update.CallbackQuery != nil && update.CallbackQuery.Message != nil && update.CallbackQuery.Message.Chat != nil {
		event["chatId"] = update.CallbackQuery.Message.Chat.ID
	}
	dlqPath := updateDeadLetterPath()
	rotateUpdateDeadLetterIfNeeded(dlqPath)
	if writeErr := common.AppendAudit(dlqPath, event); writeErr != nil {
		log.Printf("[平台] 写入 update DLQ 失败 update=%d: %v", update.UpdateID, writeErr)
		telemetry.RecordEvent(telemetry.Event{Type: "update_dlq", ChatID: numberFromUpdate(update), Outcome: "persist_failed", Error: tgapi.SanitizeError(writeErr), Detail: fmt.Sprintf("attempts=%d update=%d", attempts, update.UpdateID)})
	}
	telemetry.RecordEvent(telemetry.Event{Type: "update_dlq", ChatID: numberFromUpdate(update), Outcome: "dead_letter", Error: tgapi.SanitizeError(err), Detail: fmt.Sprintf("attempts=%d update=%d", attempts, update.UpdateID)})
}

func numberFromUpdate(update tgbotapi.Update) int64 {
	if update.Message != nil && update.Message.Chat != nil {
		return update.Message.Chat.ID
	}
	if update.CallbackQuery != nil && update.CallbackQuery.Message != nil && update.CallbackQuery.Message.Chat != nil {
		return update.CallbackQuery.Message.Chat.ID
	}
	return 0
}
