package moderation

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
)

// ═══ R37/R38 行为副作用测试（08-09 复查：换角度验证） ═══
//
// 角度：不 mock 判定函数，而是用假 bot（fake token，网络调用优雅失败）驱动
// 真实 HandleGroupMessage 管线，断言**落下的内存状态**——验证「检测 → 处置」
// 链路在实际运行中的行为，而不是各函数的孤立逻辑。
// 判定基准：封禁 → punish.BanCooldownRemaining>0 + verdictCache=ad；
//           投票 → votes 表有记录 + 冷却=0；警告 → punish.WarnCount 递增。

const (
	beChat  = int64(-1009001) // 行为测试群
	beChat2 = int64(-1009002)
)

// TestMain 全局测试准备：把 Telegram API 指向本地不可达端口——
// 所有 tgapi 网络调用（RestrictUser/GetChatInfo/SyncBan）立即失败（connection refused），
// 测试快速、确定性、零外部依赖（验证的是优雅降级路径）。
func TestMain(m *testing.M) {
	os.Setenv("TGAPI_ENDPOINT", "http://127.0.0.1:1")
	tmpDir := ""
	if os.Getenv("CONFIG_PATH") == "" {
		if dir, err := os.MkdirTemp("", "tg-moderation-test-*"); err == nil {
			tmpDir = dir
			os.Setenv("CONFIG_PATH", filepath.Join(dir, "config.json"))
		}
	}
	code := m.Run()
	if tmpDir != "" {
		_ = os.RemoveAll(tmpDir)
	}
	os.Exit(code)
}

// fakeBotNoToken 直接构造 BotAPI（绕过 NewBotAPI 的 GetMe 校验）；
// Client 用即时失败实现——所有网络调用立即返回错误，测试快且确定性。
func fakeBotNoToken(t *testing.T) *tgbotapi.BotAPI {
	t.Helper()
	bot := &tgbotapi.BotAPI{
		Token:  "123456:test-fake-token-for-behavior",
		Buffer: 100,
	}
	bot.Client = errHTTPClient{}
	return bot
}

// errHTTPClient 所有请求立即失败（模拟网络不可用，验证优雅降级路径）。
// 注：apiEndpoint 未设置（不可导出）→ MakeRequest 的 URL 为空 → 立即报错，等效降级。
type errHTTPClient struct{}

func (errHTTPClient) Do(*http.Request) (*http.Response, error) {
	return nil, errors.New("simulated network failure")
}

func beMsg(chatID int64, userID int64, name, text string) *tgbotapi.Message {
	return &tgbotapi.Message{
		MessageID: 100 + int(userID%1000),
		Chat:      &tgbotapi.Chat{ID: chatID, Type: "supergroup", Title: "行为测试群"},
		From:      &tgbotapi.User{ID: userID, FirstName: name, IsBot: false},
		Text:      text,
	}
}

// resetBehaviorState 清理全部全局状态（保证每个场景独立）
func resetBehaviorState(t *testing.T) {
	t.Helper()
	historyMu.Lock()
	history = map[[2]int64]*histEntry{}
	historyMu.Unlock()

	crossDupMu.Lock()
	crossDupCount = map[int64]map[string]*crossDupEntry{}
	crossDupMu.Unlock()

	rotMu.Lock()
	rotStates = map[int64]*rotState{}
	rotMu.Unlock()

	crossGroupMu.Lock()
	crossGroupSeen = map[int64]map[int64]int64{}
	crossGroupMu.Unlock()

	probeMu.Lock()
	probeCounts = map[string]probeEntry{}
	firstSeen = map[string]int64{}
	probeMu.Unlock()

	punish.ResetWarnForTest()
	punish.ClearBanCooldownForTest(0) // 占位（下方按用户逐个清）

	bioMu.Lock()
	bioCache = map[int64]bioEntry{}
	bioMu.Unlock()

	votesMu.Lock()
	votes = map[string]*common.VoteState{}
	votesMu.Unlock()

	fpMu.Lock()
	fpStore.fps = nil // 原地清（保留指针：AI worker 可能异步 put，指针交换会竞态）
	fpMu.Unlock()

	// 原地清判定缓存（保留指针：AI worker 异步 put 同一实例，其内部有锁）
	verdictCacheInst.mu.Lock()
	verdictCacheInst.items = map[string]cachedVerdict{}
	verdictCacheInst.mu.Unlock()

	adminCacheInst = &adminCache{byChat: map[int64]map[int64]bool{}}
}

// clearVerdictCache 原地清判定缓存（场景间隔离；同一指针下并发 put 安全）
func clearVerdictCache() {
	verdictCacheInst.mu.Lock()
	verdictCacheInst.items = map[string]cachedVerdict{}
	verdictCacheInst.mu.Unlock()
}

// waitAIDrain 等待 AI 队列排空（限时），降低异步 worker 与后续测试的交叉概率
func waitAIDrain() {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if aiTaskCh == nil || aiTaskCh.depth() == 0 {
			time.Sleep(20 * time.Millisecond)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// seedAdmin 预置管理员缓存（避免 GetChatMember 网络调用）
func seedAdmin(chatID, userID int64, isAdmin bool) {
	adminCacheInst.mu.Lock()
	if adminCacheInst.byChat[chatID] == nil {
		adminCacheInst.byChat[chatID] = map[int64]bool{}
	}
	adminCacheInst.byChat[chatID][userID] = isAdmin
	adminCacheInst.mu.Unlock()
}

// voteExists 该 (chat,user) 是否有进行中的投票
func voteExists(chatID, userID int64) bool {
	votesMu.Lock()
	defer votesMu.Unlock()
	_, ok := votes[voteKey(chatID, userID)]
	return ok
}

func banned(userID int64) bool {
	return punish.BanCooldownRemaining(userID) > 0
}

func TestBehaviorAdminHardBypassBeforeLearningAndSpecialWords(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)
	const adminID = int64(6999)
	seedAdmin(beChat, adminID, true)
	common.SetModeration(beChat, true)

	HandleGroupMessage(bot, beMsg(beChat, adminID, "owner", "签到"))
	HandleGroupMessage(bot, beMsg(beChat, adminID, "owner", "怎么解封"))

	if punish.WarnCount(adminID) != 0 || banned(adminID) || voteExists(beChat, adminID) {
		t.Fatal("管理员消息不得被删除链、警告、投票或处罚")
	}
	if got := len(getHistory(beChat, adminID)); got != 0 {
		t.Fatalf("管理员消息不得进入审核学习历史, got=%d", got)
	}
}

func TestBehaviorHelpQueryDoesNotPoisonLearning(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)
	const userID = int64(5716499394)
	seedAdmin(beChat, userID, false)
	common.SetModeration(beChat, true)

	HandleGroupMessage(bot, beMsg(beChat, userID, "hero", "怎么解封"))

	if punish.WarnCount(userID) != 0 || banned(userID) || voteExists(beChat, userID) {
		t.Fatal("正常解封求助不得警告、封禁或投票")
	}
	if _, _, ok := verdictCacheInst.get("怎么解封"); ok {
		t.Fatal("正常解封求助不得写入垃圾判定缓存")
	}
}

func TestTemporalStagesCapturedBeforeLocalFastPathReturns(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)
	const userID = int64(572000001)
	seedAdmin(beChat, userID, false)
	common.SetModeration(beChat, true)
	funnelTracker.mu.Lock()
	funnelTracker.entries = map[temporalKey]temporalEntry{}
	funnelTracker.mu.Unlock()

	// The first message is a strong local keyword hit and returns before the
	// previous, late temporal hook. Later stages must still be observed.
	HandleGroupMessage(bot, beMsg(beChat, userID, "member", "兼职刷单 日结 一单一结"))
	time.Sleep(temporalMinGap + 10*time.Millisecond)
	HandleGroupMessage(bot, beMsg(beChat, userID, "member", "私聊联系我"))
	time.Sleep(temporalMinGap + 10*time.Millisecond)
	HandleGroupMessage(bot, beMsg(beChat, userID, "member", "看主页链接"))

	funnelTracker.mu.Lock()
	entry, ok := funnelTracker.entries[temporalKey{chatID: beChat, userID: userID}]
	funnelTracker.mu.Unlock()
	if !ok || entry.stages&(1<<temporalStageOffer) == 0 || entry.stages&(1<<temporalStageContact) == 0 || entry.stages&(1<<temporalStageRedirect) == 0 {
		t.Fatalf("early local path lost cross-message funnel stages: %+v (exists=%v)", entry, ok)
	}
}

// ═══ P2 跨用户重复：管线端到端（预置 2 用户 → 第 3 个不同用户触发封禁） ═══

func TestBehaviorCrossUserDupBan(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)
	text := "有人知道附近哪家修车好"

	// 预置前 2 个用户的记录（前 2 次发送已被管线放过，不会进缓存——跨群重复层在判定缓存之后）
	crossDupMu.Lock()
	crossDupCount[beChat] = map[string]*crossDupEntry{
		text: {users: map[int64]int64{9001: time.Now().Unix(), 9002: time.Now().Unix()}, lastTs: time.Now().Unix()},
	}
	crossDupMu.Unlock()

	// 第 3 个不同用户发送 → 应触发 handleSpam（封禁）
	seedAdmin(beChat, 9003, false)
	common.SetModeration(beChat, true)
	HandleGroupMessage(bot, beMsg(beChat, 9003, "user3", text))

	if !banned(9003) {
		t.Error("第 3 个不同用户应被封禁（P2 跨用户去重语义）")
	}
	if _, conf, ok := verdictCacheInst.get(text); !ok || conf < 0.9 {
		t.Error("封禁后同文案应写入高置信判定缓存")
	}
}

// ═══ 5.1 账号年龄：新号+试探=封禁 / 老号+试探首次=投票 ═══

func TestBehaviorNewcomerEscalation(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)
	probeText := "洗咪" // fwdProbeWords 已知试探词

	// 老用户（首次见到 30 天前）：试探词首次 = 弱证据（content.probe 50 分档）
	// R123 方案 A（用户批准）：弱证据不再发起投票 → 走删除+警告+计入升级，仍不封禁。
	probeMu.Lock()
	firstSeen["7001"] = time.Now().Add(-30 * 24 * time.Hour).Unix()
	probeMu.Unlock()
	seedAdmin(beChat, 7001, false)
	seedAdmin(beChat, 7002, false) // 新用户也要预置缓存（否则回退 GetChatMember 网络失败丢消息）
	common.SetModeration(beChat, true)
	punish.ClearWarnCount(7001)
	HandleGroupMessage(bot, beMsg(beChat, 7001, "old", probeText))
	if banned(7001) {
		t.Error("老账号试探词首次不应封禁")
	}
	if voteExists(beChat, 7001) {
		t.Error("R123：弱证据（试探词 50 分档）不应再发起投票")
	}
	if got := punish.WarnCount(7001); got == 0 {
		t.Error("R123：弱证据应改走删除+警告+计入升级（WarnCount 应 +1）")
	}

	// 新用户（首次见到 = 现在）：试探词 → 直接封禁
	HandleGroupMessage(bot, beMsg(beChat, 7002, "new", probeText)) // recordFirstSeen 在入口记录
	if !banned(7002) {
		t.Error("新账号 + 试探词应直接封禁（5.1 账号年龄信号）")
	}
	if voteExists(beChat, 7002) {
		t.Error("新账号试探应封禁而非投票")
	}
}

// A user's first message observed in this group is not evidence that the
// account is new or suspicious. A normal bare whitelist response from an old
// account must not be deleted/warned or sent to community review on that fact
// alone.
func TestBehaviorOldUserFirstWhitelistReplyPassesAlone(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)
	const userID int64 = 7003
	probeMu.Lock()
	firstSeen["7003"] = time.Now().Add(-30 * 24 * time.Hour).Unix()
	probeMu.Unlock()
	seedAdmin(beChat, userID, false)
	common.SetModeration(beChat, true)
	punish.ClearWarnCount(userID)

	HandleGroupMessage(bot, beMsg(beChat, userID, "old", "在呢"))
	waitAIDrain()
	if banned(userID) {
		t.Fatal("old user's first group observation must not ban them")
	}
	if voteExists(beChat, userID) {
		t.Fatal("old user's first group observation must not start a vote")
	}
	if got := punish.WarnCount(userID); got != 0 {
		t.Fatalf("isolated whitelist response alone must not warn/delete, WarnCount=%d", got)
	}
}

// ═══ 5.2 跨群聚合：同账号 2 个群发超短非白名单词 → 触发投票 ═══

func TestBehaviorCrossGroupSignal(t *testing.T) {
	resetBehaviorState(t)
	// R123：跨群协同的"campaign"状态是进程级，-count≥2 时会跨迭代累积成 tier2（直接封禁），
	// 必须显式重置；警告计数同样清零，避免迭代间升级到封禁。
	// 用户 ID 取测试独占值 8901（8001 被 r66_forward_image_test.go 使用，会跨用例污染 ban 台账）。
	resetCrossGroupCampaign()
	punish.ClearWarnCount(8901)
	bot := fakeBotNoToken(t)
	seedAdmin(beChat, 8901, false)
	seedAdmin(beChat2, 8901, false)
	common.SetModeration(beChat, true)
	common.SetModeration(beChat2, true)

	// 老用户（非新人，避免 5.1 干扰），词：超短非白名单但非试探候选
	probeMu.Lock()
	firstSeen["8901"] = time.Now().Add(-30 * 24 * time.Hour).Unix()
	probeMu.Unlock()

	// 群1 首条：无任何信号 → 不投票（交 AI）
	HandleGroupMessage(bot, beMsg(beChat, 8901, "user", "山竹"))
	if voteExists(beChat, 8901) {
		t.Fatal("单群首条超短词不应触发投票")
	}
	// 清判定缓存：防止消息1 的 AI normal 缓存短路消息2 的跨群判定
	clearVerdictCache()

	// 群2 再发：跨群聚合信号（≥2 群）→ 处置升级；R123 起弱证据（50 分档）不再发起投票，
	// 改为删除+警告+计入升级（跨群聚合仍然生效，只是落点从投票变成警告）。
	punish.ClearWarnCount(8901)
	HandleGroupMessage(bot, beMsg(beChat2, 8901, "user", "山竹"))
	if voteExists(beChat2, 8901) {
		t.Error("R123：跨群弱证据不应再发起投票")
	}
	if banned(8901) {
		t.Error("跨群弱证据不应直接封禁")
	}
	if got := punish.WarnCount(8901); got == 0 {
		t.Error("R123：跨群聚合信号应走警告路径（WarnCount 应 +1）")
	}
	waitAIDrain()
}

// ═══ P4 管理员豁免：管理员裸发「在」不警告；普通用户警告 ═══

func TestBehaviorAdminSpecialWordExemption(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)

	// 管理员（缓存命中）发「在」→ 整条消息跳过，无警告
	seedAdmin(beChat, 6001, true)
	HandleGroupMessage(bot, beMsg(beChat, 6001, "admin", "在"))
	if punish.WarnCount(6001) != 0 {
		t.Error("管理员裸发「在」不应累计警告（P4 豁免）")
	}

	// 普通用户发「在」→ 删+警告（warn 计数 +1）
	seedAdmin(beChat, 6002, false)
	HandleGroupMessage(bot, beMsg(beChat, 6002, "user", "在"))
	if punish.WarnCount(6002) != 1 {
		t.Errorf("普通用户裸发「在」应警告一次, got %d", punish.WarnCount(6002))
	}
}

// ═══ P3 history TTL：惰性过期 + 定时清扫 ═══

func TestBehaviorHistoryTTL(t *testing.T) {
	resetBehaviorState(t)

	addToHistory(beChat, 5001, "第一条")
	if h := getHistory(beChat, 5001); len(h) != 1 {
		t.Fatalf("刚记录应可取到, got %d 条", len(h))
	}

	// 模拟 24h 后：惰性过期 → 视为无历史（不删）
	historyMu.Lock()
	history[[2]int64{beChat, 5001}].ts = time.Now().Add(-25 * time.Hour).Unix()
	historyMu.Unlock()
	if h := getHistory(beChat, 5001); h != nil {
		t.Error("超过惰性 TTL 应视为无历史")
	}
	// 未清扫前 key 仍占用（内存回收交给定时任务）
	historyMu.RLock()
	_, stillThere := history[[2]int64{beChat, 5001}]
	historyMu.RUnlock()
	if !stillThere {
		t.Fatal("惰性过期不应删 key（由清扫负责）")
	}

	// 定时清扫：48h 前 key 被移除
	historyMu.Lock()
	history[[2]int64{beChat, 5002}] = &histEntry{texts: []string{"x"}, ts: time.Now().Add(-49 * time.Hour).Unix()}
	historyMu.Unlock()
	CleanExpiredHistory()
	historyMu.RLock()
	_, ok := history[[2]int64{beChat, 5002}]
	historyMu.RUnlock()
	if ok {
		t.Error("48h 前 key 应被定时清扫移除（P3 防无界增长）")
	}
}

// ═══ firstSeen 正确性：老用户事实必须永久保留 ═══

func TestBehaviorFirstSeenCleanup(t *testing.T) {
	resetBehaviorState(t)
	probeMu.Lock()
	firstSeen["1111"] = time.Now().Add(-31 * 24 * time.Hour).Unix() // 31 天前
	firstSeen["2222"] = time.Now().Add(-1 * time.Hour).Unix()       // 1 小时前
	probeDirty = true
	probeMu.Unlock()

	// 用临时文件跑一次保存，确认老用户事实不会被清理。
	tmp := t.TempDir() + "/probe_test.json"
	t.Setenv("PROBE_STATE_PATH", tmp)
	saveProbeState()

	probeMu.Lock()
	_, oldKept := firstSeen["1111"]
	_, recent := firstSeen["2222"]
	probeMu.Unlock()
	if !oldKept {
		t.Error("31 天前的 firstSeen 必须保留，否则下次发言会被误判为新人")
	}
	if !recent {
		t.Error("近期的 firstSeen 应保留")
	}
	probeDirty = false
}

// ═══ crossGroupSeen 防膨胀：全局上限清扫（仅清全部过期的用户） ═══

func TestBehaviorCrossGroupCap(t *testing.T) {
	resetBehaviorState(t)
	// 灌入超过上限的用户，全部置为过期（30 分钟前；注意 Add 参数是 Duration，须显式转秒）
	oldTs := time.Now().Add(-time.Duration(crossGroupWindowSec+1) * time.Second).Unix()
	crossGroupMu.Lock()
	for i := 0; i < crossGroupMaxUsers+50; i++ {
		crossGroupSeen[int64(200000+i)] = map[int64]int64{-100001: oldTs}
	}
	crossGroupMu.Unlock()

	// 触发一次记录（内部执行上限清扫：清掉全部过期用户）
	recordCrossGroupShort(99999, -100002)

	crossGroupMu.Lock()
	n := len(crossGroupSeen)
	fresh := crossGroupSeen[99999]
	crossGroupMu.Unlock()
	if n > 5 {
		t.Errorf("跨群表应清扫过期用户, 剩余 %d", n)
	}
	if len(fresh) != 1 {
		t.Error("活跃用户应保留")
	}
}

// ═══ R48 招嫖账号签名（08-09 用户规则：总结规律/提取共性——词汇会变，账号不会）═══
// 规律：招嫖号 = 新号(≤7天) + 简介含联系方式(bScore≥20) + 昵称含人设/服务/联系词
// + 无上下文孤立广播消息。四级判定：昵称实锤直封 / 简介实锤直封 / 人设+简介直封 /
// 仅简介信号投票。内容词汇（大一外出/无定不催/可任意姿势/风里雨里崽崽等你…）无限翻新，
// 账号签名才是稳定特征——本规则不依赖任何具体词汇即可拦截新话术。
func TestBehaviorAccountSignature(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)
	common.SetModeration(beChat, true)

	seedBio := func(userID int64, bio string) {
		bioMu.Lock()
		bioCache[userID] = bioEntry{text: bio, ts: time.Now().Unix(), ok: true}
		bioMu.Unlock()
	}
	send := func(userID int64, name, text string) {
		seedAdmin(beChat, userID, false)
		HandleGroupMessage(bot, beMsg(beChat, userID, name, text))
	}

	// 场景1：新号 + 昵称实锤（点简介联系=35+15=50）→ 直封，即使内容干净/简介干净
	send(7201, "小涵（点简介联系）", "你好呀")
	if !banned(7201) {
		t.Error("新号+昵称服务/联系组合(U≥50) 应直封")
	}
	if voteExists(beChat, 7201) {
		t.Error("昵称实锤应封禁而非投票")
	}

	// 场景2：新号 + 简介实锤（联系+t.me+@=35）→ 直封，即使昵称干净
	seedBio(7202, "联系 t.me/xxx @yy")
	send(7202, "蛋挞", "大一外出")
	if !banned(7202) {
		t.Error("新号+简介联系组合(B≥35) 应直封")
	}

	// 场景3：新号 + 昵称人设(单亲妈妈=25) + 简介引流(联系+@=20) → 直封
	seedBio(7203, "联系 @yy")
	send(7203, "果果（单亲妈妈）", "有服务")
	if !banned(7203) {
		t.Error("新号+昵称人设+简介引流(B≥20且U≥20) 应直封")
	}

	// 场景4：新号 + 仅简介信号（私聊+@=25，昵称干净 U=0）→ 直封（R50 升级：原投票）
	// 依据：简介引流投票路径日志实锤 100% 封禁（无一次判正常），投票只是走过场——
	// 简介含联系方式（B20-34）已是稳定引流信号，叠加新号+孤立广播上下文防误伤。
	seedBio(7204, "私聊 @yy")
	send(7204, "媛媛", "无定不催")
	if !banned(7204) {
		t.Error("新号+仅简介信号 应直封（R50 升级，原为投票）")
	}
	if voteExists(beChat, 7204) {
		t.Error("R50 后仅简介信号应直封而非投票")
	}

	// 防误伤：新号 + 干净昵称 + 干净简介 → 不触发 R48（可继续走后续链路）
	send(7205, "张三", "大家好，我是新来的")
	if banned(7205) || voteExists(beChat, 7205) {
		t.Error("新号+干净昵称+干净简介 不应被账号签名规则处置")
	}
}

// R51：数字混淆日入金额直封（08-10 实锤：壹日2oo0 北京 Basir×3/Kalvn AI normal 1.00 放行）
// 数字混淆（壹/兲/o代0）= 规避意图铁证 + 归一化后日入金额结构 → 本地直封，不依赖 AI；
// 看竹叶/看蒹介 关键词覆盖 充电宝 引流家族；无混淆的正常表述不触发。
func TestDailyIncomeNumeralEvasionBan(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)
	common.SetModeration(beChat, true)
	send := func(userID int64, name, text string) {
		seedAdmin(beChat, userID, false)
		HandleGroupMessage(bot, beMsg(beChat, userID, name, text))
	}

	// 实锤：壹日2oo0（财务大写壹 + 字母 o 代 0）→ 直封
	send(7301, "Basir", "壹日2oo0")
	if !banned(7301) {
		t.Error("数字混淆日入金额 壹日2oo0 应本地直封（不依赖 AI）")
	}

	// 实锤同族：1天壹OoO（壹 充当首位 1）→ 直封
	send(7302, "Kalvn", "1天壹OoO")
	if !banned(7302) {
		t.Error("1天壹OoO 应本地直封")
	}

	// 实锤同族：充电宝投放每日壹万看竹叶（竹叶=主页 同音）→ 看竹叶 关键词直封
	send(7303, "Stuart", "充电宝投放每日壹万看竹叶")
	if !banned(7303) {
		t.Error("充电宝投放每日壹万看竹叶 应直封（看竹叶 0.88）")
	}

	// 实锤同族：充电宝招人一兲壹萬看蒹介（兲=天/萬=万/蒹介=简介）→ 看蒹介 关键词直封
	send(7304, "Zora", "充电宝招人一兲壹萬看蒹介")
	if !banned(7304) {
		t.Error("充电宝招人一兲壹萬看蒹介 应直封（看蒹介 0.90）")
	}

	// 防误伤：无混淆的日入金额表述不触发 R51（数字混淆信号是必要条件，单元测试
	// TestHasNumeralEvasion/TestObfuscatedIncomeRe 已锁定正则+信号逻辑，此处验证管线不误伤）：
	// 注：无混淆文本如 "一天2000" 可能被既有 SimHash（同族指纹）拦截，属既有机制非本规则。
	send(7305, "李四", "今天天气不错，出去走了走")
	if banned(7305) {
		t.Error("正常闲聊不应被数字混淆规则封禁")
	}
	send(7306, "王五", "请问附近有什么好吃的")
	if banned(7306) {
		t.Error("正常提问不应被数字混淆规则封禁")
	}
	send(7307, "赵六", "窗外的竹叶很好看")
	if banned(7307) {
		t.Error("窗外竹叶 正常描述不应被 看竹叶 关键词误伤")
	}
}

// R52：微胖乃大/奶大同音变体直封（08-11 实锤：亭亭（看主页）家族 北京「微胖乃大」首条被 AI 判
// normal 1.00 放行留群，用户转发「微 胖 乃 大」再报漏——乃大=奶大 同音（nai大 拼音早有覆盖、
// 中文 奶大 与 谐音 乃大 反而全漏）。关键词 0.85 直封不依赖 AI；空格混淆 微 胖 乃 大 归一化后
// 同命中；微胖 单独（正常身材描述）不误伤；看主页 昵称词族（R48 账号签名）补入——亭亭（看主页）
// uScore 15→30（与 看简介 同档）。
func TestWeiPangNaiDaSpamVariant(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)
	common.SetModeration(beChat, true)
	send := func(userID int64, name, text string) {
		seedAdmin(beChat, userID, false)
		HandleGroupMessage(bot, beMsg(beChat, userID, name, text))
	}

	// 实锤：微胖乃大（乃大=奶大 同音变体）→ 关键词 0.85 直封
	send(7401, "亭亭（看主页）", "微胖乃大")
	if !banned(7401) {
		t.Error("微胖乃大 应本地直封（乃大 0.85，不依赖 AI）")
	}

	// 实锤空格混淆变体：微 胖 乃 大 → 归一化 微胖乃大 同命中
	send(7402, "亭亭（看主页）", "微 胖 乃 大")
	if !banned(7402) {
		t.Error("微 胖 乃 大 应本地直封（归一化后命中 乃大）")
	}

	// 中文直写：奶大
	send(7403, "亭亭（看主页）", "微胖奶大")
	if !banned(7403) {
		t.Error("微胖奶大 应本地直封（奶大 0.85）")
	}

	// 防误伤：微胖 单独为正常身材描述（无 乃大/奶大 组合），不触发 R52
	send(7404, "李雷", "我微胖，最近在健身")
	if banned(7404) {
		t.Error("正常「我微胖」身材闲聊不应被 R52 封禁")
	}
	send(7405, "韩梅梅", "她有点微胖，很可爱")
	if banned(7405) {
		t.Error("正常「微胖」描述不应被 R52 封禁")
	}
}

// R54：露骨性器官词直封（08-11 实锤：小果酱(@gentle04104404)(8633977257) 北京「校服短裙掀开
// 屁眼也想被你干」首条 AI normal 1.00 放行留群——新号+干净昵称(U0)+简介仅t.me(B15) R48 签名
// 抓不到，mimo-v2.5 调用失败切备胎 deepseek 仍判 normal 1.00。屁眼/小穴 0.95 直封，不依赖 AI。
func TestXiaoGuoJiaExplicitPornBan(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)
	common.SetModeration(beChat, true)
	send := func(userID int64, name, text string) {
		seedAdmin(beChat, userID, false)
		HandleGroupMessage(bot, beMsg(beChat, userID, name, text))
	}

	// 实锤文案：校服短裙掀开屁眼也想被你干 → 本地直封（屁眼 0.95，不依赖 AI）
	send(7601, "小果酱", "校服短裙掀开屁眼也想被你干")
	if !banned(7601) {
		t.Error("实锤文案 校服短裙掀开屁眼也想被你干 应本地直封（屁眼 0.95）")
	}

	// 同族变体：换器官词 小穴
	send(7602, "小果酱", "校服短裙掀开小穴也想被你干")
	if !banned(7602) {
		t.Error("小穴 变体应本地直封（小穴 0.95）")
	}

	// 裸 屁眼 短词（2 字）→ AC 关键词同命中直封
	send(7603, "小果酱", "屁眼")
	if !banned(7603) {
		t.Error("裸 屁眼 短词应本地直封")
	}

	// 防误伤：正常闲聊不含器官词，不触发 R54
	send(7604, "李雷", "把锅盖掀开看看")
	if banned(7604) {
		t.Error("正常「把锅盖掀开看看」不应被 R54 封禁")
	}
	send(7605, "韩梅梅", "今天穿了条短裙")
	if banned(7605) {
		t.Error("正常「今天穿了条短裙」不应被 R54 封禁")
	}
}

// R55：新号+孤立首条+非白名单超短词 → 禁言+投票（08-11 实锤：Faijan(8144848194) 北京
// 新号首条「来人」全层漏 + AI normal 1.00 放行留群，11 分钟后发试探词「洗米」才被新号+试探
// 封禁——词汇会变（点点/相符交流/来人/洗米），账号签名稳定（新号+孤立广播首条），
// R48 昵称/简介干净时抓不到，补内容无关的账号级兜底：拿不准就投票，不静默交 AI）。
func TestNewAccountIsolatedShortWordVote(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)
	common.SetModeration(beChat, true)
	send := func(userID int64, name, text string) {
		seedAdmin(beChat, userID, false)
		HandleGroupMessage(bot, beMsg(beChat, userID, name, text))
	}

	// 1. 新号（首次见到=现在）裸发「来人」孤立首条 → 处置但**不直封**。
	// R123 方案 A（用户批准）：弱证据（试探 50 分档）不再发起投票 → 改为删除+警告+计入升级。
	punish.ClearWarnCount(7701)
	send(7701, "Faijan", "来人")
	if banned(7701) {
		t.Error("新号孤立首条未知短词首次不应直接封禁")
	}
	if voteExists(beChat, 7701) {
		t.Error("R123：弱证据不应再发起投票")
	}
	if got := punish.WarnCount(7701); got == 0 {
		t.Error("R123：弱证据应改走删除+警告+计入升级（WarnCount 应 +1）")
	}

	// 2. 防误伤：带回复上下文的 来人（正常应答）→ 不触发 R55
	m := beMsg(beChat, 7702, "Faijan", "来人")
	m.ReplyToMessage = &tgbotapi.Message{From: &tgbotapi.User{ID: 999, FirstName: "对方"}, Text: "谁在？"}
	seedAdmin(beChat, 7702, false)
	HandleGroupMessage(bot, m)
	if voteExists(beChat, 7702) || banned(7702) {
		t.Error("带回复上下文的 来人 不应触发 R55 投票")
	}

	// 3. 防误伤：老账号（30 天前首见）裸发 来人 → 不触发 R55（交 AI 判断）
	probeMu.Lock()
	firstSeen["7703"] = time.Now().Add(-30 * 24 * time.Hour).Unix()
	probeMu.Unlock()
	send(7703, "老用户", "来人")
	if voteExists(beChat, 7703) || banned(7703) {
		t.Error("老账号孤立短词不应触发 R55（仅新号）")
	}

	// 4. 防误伤：新号但有正常历史后（非首条）发 来人 → 不触发 R55
	send(7704, "新用户", "今天天气不错啊")
	send(7704, "新用户", "来人")
	if voteExists(beChat, 7704) || banned(7704) {
		t.Error("有历史后的短词不应触发 R55（仅孤立首条）")
	}
}

// R53：点点 试探词直封（08-11 实锤：饭饭 (@wepcvoisf)(7384042077) 北京裸发「点点」首条
// AI normal 1.00 放行，同账号换词再发「相符交流」又放行——新号+干净昵称+@简介(U0/B10)
// R48 账号签名抓不到，账号层兜不住走试探词层）。knownProbeWords 上下文守卫：
// 孤立首条+非回复+新号 → 直接封禁；带回复/有历史 → 正常用法交 AI，不误伤。
func TestDianDianProbeBan(t *testing.T) {
	resetBehaviorState(t)
	bot := fakeBotNoToken(t)
	common.SetModeration(beChat, true)
	send := func(userID int64, name, text string) {
		seedAdmin(beChat, userID, false)
		HandleGroupMessage(bot, beMsg(beChat, userID, name, text))
	}

	// 实锤：新号裸发 点点（孤立首条+非回复）→ 试探 → 新号直接封禁
	send(7501, "饭饭", "点点")
	if !banned(7501) {
		t.Error("新号裸发 点点 应直接封禁（knownProbeWords 试探 + 新号）")
	}

	// 防误伤：带回复上下文的 点点（正常回应）→ 守卫放行，不封禁
	m := beMsg(beChat, 7502, "小明", "点点")
	m.ReplyToMessage = &tgbotapi.Message{From: &tgbotapi.User{ID: 999, FirstName: "对方"}, Text: "帮我点点赞"}
	seedAdmin(beChat, 7502, false)
	HandleGroupMessage(bot, m)
	if banned(7502) {
		t.Error("带回复上下文的 点点 不应被 R53 封禁")
	}

	// 防误伤：有聊天历史后的 点点（正常口语：一点点）→ 守卫放行
	send(7503, "小红", "今天天气不错")
	send(7503, "小红", "点点")
	if banned(7503) {
		t.Error("有聊天历史的 点点 不应被 R53 封禁")
	}
}
