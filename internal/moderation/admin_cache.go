package moderation

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/telemetry"
	"tg-go-bot/internal/tgapi"
	"tg-go-bot/internal/whitelist"
)

// ── 群管理员缓存（性能优化：消除每条消息同步 GetChatMember） ──
//
// 原实现：每条群消息都同步调 bot.GetChatMember 检查发送者是否管理员——
// Telegram API 网络往返（50-500ms），是消息处理链路最大的延迟源，
// 群消息量大时拖慢整个审核流水线。
//
// 方案：内存缓存 chatID → userID → isAdmin：
//   - 后台每 7 天对每个托管群调一次 GetChatAdministrators 全量刷新
//     （管理员基本固定；替代 N 调用/消息，避免网络抖动拖慢审核）；
//   - ChatMember 更新事件（晋升/降职/退群/入群）即时更新缓存，管理员变动秒级生效；
//   - 缓存命中 → O(1) 内存判断，零网络；缓存未命中不再逐条回退 GetChatMember，
//     群消息按普通成员继续审核（用户明确允许身份未确认时删除），投票回调仍不会把未知身份
//     当成管理员采纳；
//   - 缓存落盘，重启/Telegram 暂时不可用时仍能保护已知管理员。
//
// 误杀防护：管理员变动由事件即时同步；即使事件丢失，7 天全量刷新兜底；
// 刷新失败保留旧数据（宁可短暂陈旧，也不丢失已知管理员）。

const (
	adminCacheRefreshInterval = 7 * 24 * time.Hour
	adminCacheMaxNonAdmin     = 2000 // 每群非管理员缓存上限（防内存膨胀，管理员不受限）
	adminVoteRefreshCooldown  = 30 * time.Second
	adminVoteRefreshWait      = 5 * time.Second
)

type adminCache struct {
	mu              sync.RWMutex
	persistMu       sync.Mutex
	voteRefreshMu   sync.Mutex
	lastVoteRefresh map[int64]time.Time
	voteRefreshWait map[int64]chan struct{}
	byChat          map[int64]map[int64]bool // chatID -> userID -> isAdmin
	// generation/dirty make a failed atomic write retryable.  Without them a
	// prune can remove an entry from memory, fail to persist, and then look like
	// a no-op on the next reconciliation while stale disk state survives restart.
	generation uint64
	dirty      bool
}

var adminCacheInst = &adminCache{byChat: map[int64]map[int64]bool{}}

var adminCacheStats struct {
	lastSuccess atomic.Int64
	lastFailure atomic.Int64
	refreshes   atomic.Int64
	failures    atomic.Int64
}

type adminCacheSnapshot struct {
	Version     int                      `json:"version"`
	GeneratedAt string                   `json:"generated_at"`
	ByChat      map[int64]map[int64]bool `json:"by_chat"`
}

func adminCachePath() string {
	if p := os.Getenv("ADMIN_CACHE_PATH"); p != "" {
		return p
	}
	if p := os.Getenv("CONFIG_PATH"); p != "" {
		return filepath.Join(filepath.Dir(p), "admin_cache.json")
	}
	return "/opt/tg-unban-bot/admin_cache.json"
}

// loadPersisted 从本地快照恢复已知管理员。快照损坏/不存在时保持空缓存，
// 后台刷新成功后会重新生成，不影响机器人启动。
func (c *adminCache) loadPersisted() {
	raw, err := os.ReadFile(adminCachePath())
	if err != nil {
		return
	}
	var snapshot adminCacheSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot.ByChat == nil {
		log.Printf("[管理员缓存] 快照解析失败，等待下次全量刷新: %v", err)
		return
	}
	c.mu.Lock()
	c.byChat = snapshot.ByChat
	c.generation++
	c.dirty = false
	c.mu.Unlock()
	log.Printf("[管理员缓存] 已加载本地快照: %d 个群", len(snapshot.ByChat))
}

// persist 将缓存原子写入本地，避免每周扫描期间重启丢失已知管理员。
func (c *adminCache) persist() error {
	c.persistMu.Lock()
	defer c.persistMu.Unlock()

	c.mu.RLock()
	generation := c.generation
	byChat := make(map[int64]map[int64]bool, len(c.byChat))
	for chatID, users := range c.byChat {
		copyUsers := make(map[int64]bool, len(users))
		for userID, isAdmin := range users {
			copyUsers[userID] = isAdmin
		}
		byChat[chatID] = copyUsers
	}
	c.mu.RUnlock()

	path := adminCachePath()
	var writeErr error
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		writeErr = err
	}
	raw, err := json.MarshalIndent(adminCacheSnapshot{
		Version:     1,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		ByChat:      byChat,
	}, "", "  ")
	if writeErr == nil && err != nil {
		writeErr = err
	}
	if writeErr == nil {
		tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp")
		if err := common.GuardedWriteFile(tmp, raw, 0o600); err != nil {
			writeErr = err
		} else if err := os.Rename(tmp, path); err != nil {
			_ = os.Remove(tmp)
			writeErr = err
		}
	}

	c.mu.Lock()
	if writeErr != nil {
		c.dirty = true
	} else if c.generation == generation {
		c.dirty = false
	}
	c.mu.Unlock()
	return writeErr
}

// isAdmin 查询缓存：(known=false) 表示本地没有该用户的身份记录。
func (c *adminCache) isAdmin(chatID, userID int64) (known, isAdmin bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	users, ok := c.byChat[chatID]
	if !ok {
		return false, false
	}
	v, ok := users[userID]
	return ok, v
}

// isChatAdmin 判断用户是否为群管理员（缓存优先 O(1)）。
// 返回 (isAdmin, ok)；ok=false 表示本地没有身份记录。普通消息调用方应按普通成员继续
// 审核；投票路径仍按非管理员处理，不冒险采纳无法确认身份的点击。这里刻意不做逐条
// GetChatMember 网络回退，避免新垃圾账号突发时把审核 worker 堵在 Telegram API 上。
func isChatAdmin(bot *tgbotapi.BotAPI, chatID, userID int64) (isAdmin, ok bool) {
	if known, isAdmin := adminCacheInst.isAdmin(chatID, userID); known {
		return isAdmin, true
	}
	_ = bot // 保留调用契约；身份未知不再发起逐消息网络查询。
	return false, false
}

// IsChatAdminCached exposes the same non-blocking identity lookup to modules
// that need a hot-path policy decision (for example the bot admission guard).
// It never performs a Telegram request; callers must treat ok=false as
// unknown and apply their own fail-closed policy.
func IsChatAdminCached(chatID, userID int64) (isAdmin, ok bool) {
	return adminCacheInst.isAdmin(chatID, userID)
}

// isChatAdminForVote performs one coalesced on-demand group refresh when a
// voter is not in the local cache. This preserves the fast cache-only path for
// ordinary messages while allowing a newly promoted administrator's first
// vote to take effect immediately. Unknown ordinary voters remain ordinary;
// a chat is refreshed at most once per cooldown window.
func isChatAdminForVote(bot *tgbotapi.BotAPI, chatID, userID int64) (isAdmin, ok bool) {
	if isAdmin, ok = isChatAdmin(bot, chatID, userID); ok || bot == nil {
		return isAdmin, ok
	}
	adminCacheInst.refreshForVote(bot, chatID)
	return isChatAdmin(bot, chatID, userID)
}

func (c *adminCache) refreshForVote(bot *tgbotapi.BotAPI, chatID int64) {
	if bot == nil || chatID == 0 {
		return
	}
	now := time.Now()
	c.voteRefreshMu.Lock()
	if c.lastVoteRefresh == nil {
		c.lastVoteRefresh = map[int64]time.Time{}
	}
	if c.voteRefreshWait == nil {
		c.voteRefreshWait = map[int64]chan struct{}{}
	}
	if wait := c.voteRefreshWait[chatID]; wait != nil {
		c.voteRefreshMu.Unlock()
		timer := time.NewTimer(adminVoteRefreshWait)
		select {
		case <-wait:
			timer.Stop()
		case <-timer.C:
		}
		return
	}
	if last := c.lastVoteRefresh[chatID]; !last.IsZero() && now.Sub(last) < adminVoteRefreshCooldown {
		c.voteRefreshMu.Unlock()
		return
	}
	c.lastVoteRefresh[chatID] = now
	wait := make(chan struct{})
	c.voteRefreshWait[chatID] = wait
	c.voteRefreshMu.Unlock()
	func() {
		defer func() {
			c.voteRefreshMu.Lock()
			delete(c.voteRefreshWait, chatID)
			close(wait)
			c.voteRefreshMu.Unlock()
		}()
		c.refreshChat(bot, chatID)
	}()
}

// setUser 更新单用户（ChatMember 事件）。
func (c *adminCache) setUser(chatID, userID int64, isAdmin bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	users, ok := c.byChat[chatID]
	if !ok {
		users = map[int64]bool{}
		c.byChat[chatID] = users
	}
	if !isAdmin && len(users) >= adminCacheMaxNonAdmin && !users[userID] {
		return // 非管理员缓存达上限：跳过新增（管理员不受限）
	}
	if existing, ok := users[userID]; ok && existing == isAdmin {
		return
	}
	users[userID] = isAdmin
	c.generation++
	c.dirty = true
}

// refreshChat 全量刷新某群管理员（GetChatAdministrators，1 次网络调用/群/周期）。
// 失败时保留旧数据（宁可陈旧也不丢失——下个周期兜底）。
// 与 per-user 回退条目合并：管理员列表覆盖为 true，非管理员回退条目保留原值（上限内）。
func (c *adminCache) refreshChat(bot *tgbotapi.BotAPI, chatID int64) {
	adminCacheStats.refreshes.Add(1)
	members, err := tgapi.GetChatAdministrators(bot, tgbotapi.ChatAdministratorsConfig{
		ChatConfig: tgbotapi.ChatConfig{ChatID: chatID},
	})
	if err != nil {
		adminCacheStats.failures.Add(1)
		adminCacheStats.lastFailure.Store(time.Now().Unix())
		log.Printf("[管理员缓存] 刷新群 %d 失败(保留旧数据): %s", chatID, tgapi.SanitizeError(err))
		return
	}
	newSet := make(map[int64]bool, len(members))
	adminIdentities := make([]whitelist.AdminIdentity, 0, len(members))
	for _, m := range members {
		newSet[m.User.ID] = true
		adminIdentities = append(adminIdentities, whitelist.AdminIdentity{UserID: m.User.ID, Name: m.User.FirstName, Username: m.User.UserName})
	}
	c.mu.Lock()
	if old, ok := c.byChat[chatID]; ok {
		// Telegram 正常群至少存在创建者。成功返回空列表通常意味着权限/网关
		// 异常；保留已知管理员，避免一次异常响应把保护名单清空。
		if len(members) == 0 {
			for uid, isAdm := range old {
				if isAdm {
					newSet[uid] = true
				}
			}
		}
		for uid, isAdm := range old {
			if !isAdm && len(newSet) < adminCacheMaxNonAdmin {
				newSet[uid] = false
			}
		}
	}
	c.byChat[chatID] = newSet
	c.generation++
	c.dirty = true
	c.mu.Unlock()
	if err := c.persist(); err != nil {
		log.Printf("[管理员缓存] 快照保存失败: %v", err)
	}
	if len(members) > 0 {
		if err := whitelist.SyncAdminGroup(chatID, adminIdentities); err != nil {
			log.Printf("[白名单] 同步群 %d 管理员失败: %v", chatID, err)
		}
	} else {
		// 与管理员缓存相同：Telegram 返回空列表时视为异常响应，保留
		// 已知管理员保护，避免一次网关抖动把白名单来源清空。
		log.Printf("[白名单] 群 %d 返回空管理员列表，保留既有自动来源", chatID)
	}
	adminCacheStats.lastSuccess.Store(time.Now().Unix())
	if len(members) == 0 {
		log.Printf("[管理员缓存] 群 %d(%s) 返回空管理员列表，已保留旧管理员", chatID, common.GetGroupName(chatID))
	}
}

// pruneGroups removes cache entries for groups that are no longer managed.
// A failed Telegram refresh retains the current group's cache; this method
// only removes groups excluded by the authoritative local config snapshot.
func (c *adminCache) pruneGroups(keep map[int64]struct{}) error {
	c.mu.Lock()
	removed := false
	for chatID := range c.byChat {
		if _, ok := keep[chatID]; ok {
			continue
		}
		delete(c.byChat, chatID)
		removed = true
	}
	if removed {
		c.generation++
		c.dirty = true
	}
	needsPersist := c.dirty
	c.mu.Unlock()
	if !needsPersist {
		return nil
	}
	return c.persist()
}

func adminCacheRuntimeSnapshot() AdminCacheRuntime {
	adminCacheInst.mu.RLock()
	groups := len(adminCacheInst.byChat)
	adminCacheInst.mu.RUnlock()
	success, failure := adminCacheStats.lastSuccess.Load(), adminCacheStats.lastFailure.Load()
	stale := success == 0 || time.Since(time.Unix(success, 0)) > adminCacheRefreshInterval
	snapshot := AdminCacheRuntime{Groups: groups, LastSuccessAt: formatAdminCacheTime(success), LastFailureAt: formatAdminCacheTime(failure), Refreshes: adminCacheStats.refreshes.Load(), Failures: adminCacheStats.failures.Load(), Stale: stale}
	telemetry.SetAdminCache(telemetry.CacheMetrics{Groups: snapshot.Groups, LastSuccessAt: snapshot.LastSuccessAt, LastFailureAt: snapshot.LastFailureAt, Refreshes: snapshot.Refreshes, Failures: snapshot.Failures, Stale: snapshot.Stale})
	return snapshot
}

func formatAdminCacheTime(unix int64) string {
	if unix <= 0 {
		return ""
	}
	return time.Unix(unix, 0).Format(time.RFC3339Nano)
}

// RefreshAdminCacheOnce 立即扫描所有托管群的管理员并持久化缓存。
// 除启动和每周定时任务外，管理端/测试也可显式触发一次，避免重复实现扫描逻辑。
func RefreshAdminCacheOnce(bot *tgbotapi.BotAPI) {
	if bot == nil {
		return
	}
	cfg := common.GetConfig()
	if cfg == nil {
		return
	}
	groups := cfg.ManagedGroups
	keep := make(map[int64]struct{}, len(groups))
	for _, group := range groups {
		keep[group.ID] = struct{}{}
	}
	if err := adminCacheInst.pruneGroups(keep); err != nil {
		log.Printf("[管理员缓存] 清理非托管群快照失败: %v", err)
	}
	if err := whitelist.PruneAdminGroups(keep); err != nil {
		log.Printf("[白名单] 清理非托管群自动来源失败: %v", err)
	}
	for _, g := range groups {
		adminCacheInst.refreshChat(bot, g.ID)
	}
	// A full scan can overlap a managed_groups publication. Reconcile once more
	// after network calls so an old snapshot cannot reintroduce cache or
	// automatic-whitelist state for a group removed during this scan.
	if err := ReconcileManagedGroupDerivedState(); err != nil {
		log.Printf("[管理员缓存] 扫描后托管群收敛失败: %v", err)
	}
	snapshot := adminCacheRuntimeSnapshot()
	log.Printf("[管理员缓存] 扫描完成: groups=%d refreshes=%d failures=%d stale=%v", len(groups), snapshot.Refreshes, snapshot.Failures, snapshot.Stale)
}

// StartAdminCacheRefresh 启动后台全量刷新（main 调用一次；启动即预热再定时）。
func StartAdminCacheRefresh(bot *tgbotapi.BotAPI) {
	StartAdminCacheRefreshContext(context.Background(), bot)
}

// StartAdminCacheRefreshContext binds the periodic cache refresh to the
// process lifecycle while preserving the legacy no-context entry point.
func StartAdminCacheRefreshContext(ctx context.Context, bot *tgbotapi.BotAPI) {
	if ctx == nil {
		ctx = context.Background()
	}
	adminCacheInst.loadPersisted()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[管理员缓存] 刷新循环 panic 已恢复: %v", r)
			}
		}()
		refreshAll := func() { RefreshAdminCacheOnce(bot) }
		refreshAll() // 启动即预热，避免首个周期内走回退路径
		t := time.NewTicker(adminCacheRefreshInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				refreshAll()
			}
		}
	}()
}

// handleChatMemberUpdate 群成员状态更新（晋升/降职/退群/入群）→ 即时更新管理员缓存。
// Telegram 对群内全部成员变更都会推送（机器人是管理员时）。
func handleChatMemberUpdate(m *tgbotapi.ChatMemberUpdated) {
	if m == nil || m.NewChatMember.User == nil {
		return
	}
	uid := m.NewChatMember.User.ID
	st := m.NewChatMember.Status
	isAdm := st == "creator" || st == "administrator"
	adminCacheInst.setUser(m.Chat.ID, uid, isAdm)
	if err := whitelist.SetAdminMembership(m.Chat.ID, whitelist.AdminIdentity{UserID: uid, Name: m.NewChatMember.User.FirstName, Username: m.NewChatMember.User.UserName}, isAdm); err != nil {
		log.Printf("[白名单] 同步管理员成员事件失败: %v", err)
	}
}
