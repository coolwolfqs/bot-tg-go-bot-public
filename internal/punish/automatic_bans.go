package punish

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

type automaticBanEntry struct {
	ChatID       int64  `json:"chat_id"`
	UserID       int64  `json:"user_id"`
	SourceChatID int64  `json:"source_chat_id"`
	Reason       string `json:"reason,omitempty"`
	CreatedAt    int64  `json:"created_at"`
}

type automaticBanTarget struct {
	Key   string
	Entry automaticBanEntry
}

// ── R132：落盘策略（内存/IO 治理）─────────────────────────────
//
// 背景（2026-10-29 实测）：每次跨群同步会为**每个目标群**调用一次
// RecordAutomaticBan，旧实现每次都 json.MarshalIndent 整份台账（当时 44MB /
// 18 万条）并原子写盘 → 一次同步 ≈ 10 次 × 44MB 临时分配，堆目标持续抬高、
// GC 抖动、磁盘 IO 放大。改为：
//
//	· **批量登记 + 去抖落盘**（变更后 2s 合并写一次；进程退出时强制 flush）；
//	· **保留期裁剪**（默认 30 天，`AUTOMATIC_BAN_RETENTION_DAYS` 可覆盖，0=关闭）：
//	  台账只用于"申诉成功时回收跨群扇出封禁"，超过保留期的条目已无回收价值。
const (
	automaticBanRetentionDefaultDays = 30
	automaticBanFlushDelay           = 2 * time.Second
)

var (
	automaticBanMu          sync.Mutex
	automaticBanPath        string
	automaticBanLoaded      bool
	automaticBans           = map[string]automaticBanEntry{}
	automaticBanDirty       bool
	automaticBanFlushTimer  *time.Timer
	automaticBanPersistRuns uint64 // 诊断/测试：实际落盘次数
)

// ResetAutomaticBansForTest 清空自动封禁台账并强制下次访问重新加载（测试防跨用例
// 污染；生产勿用）。等价于包内测试的 resetAutomaticBansForTest。
func ResetAutomaticBansForTest() {
	automaticBanMu.Lock()
	if automaticBanFlushTimer != nil {
		automaticBanFlushTimer.Stop()
		automaticBanFlushTimer = nil
	}
	automaticBanPath = ""
	automaticBanLoaded = false
	automaticBans = map[string]automaticBanEntry{}
	automaticBanDirty = false
	automaticBanPersistRuns = 0
	automaticBanMu.Unlock()
}

func automaticBanStatePath() string {
	if p := strings.TrimSpace(os.Getenv("AUTOMATIC_BAN_STATE_PATH")); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("CONFIG_PATH")); p != "" {
		return filepath.Join(filepath.Dir(p), "automatic_bans.json")
	}
	return "/opt/tg-unban-bot/automatic_bans.json"
}

func ensureAutomaticBansLocked() {
	path := automaticBanStatePath()
	if automaticBanLoaded && automaticBanPath == path {
		return
	}
	automaticBanPath = path
	automaticBanLoaded = true
	automaticBans = map[string]automaticBanEntry{}

	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		log.Printf("[跨群封禁] 加载自动封禁台账失败: %v", err)
		return
	}
	var records map[string]automaticBanEntry
	if err := json.Unmarshal(data, &records); err != nil {
		log.Printf("[跨群封禁] 自动封禁台账格式无效: %v", err)
		return
	}
	for key, entry := range records {
		if entry.ChatID != 0 && entry.UserID != 0 {
			automaticBans[key] = entry
		}
	}
	// R132：加载后立即按保留期裁剪，并把裁剪结果尽快落盘（缩短磁盘占用）。
	if removed := pruneAutomaticBansLocked(time.Now()); removed > 0 {
		log.Printf("[跨群封禁] 台账保留期裁剪：移除 %d 条过期记录，剩余 %d 条", removed, len(automaticBans))
		markAutomaticBanDirtyLocked()
	} else {
		log.Printf("[跨群封禁] 台账已加载 %d 条记录（保留期 %s）", len(automaticBans), automaticBanRetention())
	}
}

func persistAutomaticBansLocked() error {
	if automaticBanPath == "" {
		return errors.New("自动封禁台账路径为空")
	}
	data, err := json.MarshalIndent(automaticBans, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return common.AtomicWriteFile(automaticBanPath, data, 0o600)
}

// automaticBanRetention 返回台账保留期；0 表示关闭裁剪。
func automaticBanRetention() time.Duration {
	days := automaticBanRetentionDefaultDays
	if v := strings.TrimSpace(os.Getenv("AUTOMATIC_BAN_RETENTION_DAYS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			if n == 0 {
				return 0
			}
			if n > 0 {
				days = n
			}
		}
	}
	return time.Duration(days) * 24 * time.Hour
}

// pruneAutomaticBansLocked 移除超过保留期的条目，返回移除数量（调用方持锁）。
func pruneAutomaticBansLocked(now time.Time) int {
	keep := automaticBanRetention()
	if keep <= 0 {
		return 0
	}
	cutoff := now.Add(-keep).UnixNano()
	removed := 0
	for key, entry := range automaticBans {
		if entry.CreatedAt > 0 && entry.CreatedAt < cutoff {
			delete(automaticBans, key)
			removed++
		}
	}
	return removed
}

// markAutomaticBanDirtyLocked 标记待落盘并安排一次去抖 flush（调用方持锁）。
func markAutomaticBanDirtyLocked() {
	automaticBanDirty = true
	if automaticBanFlushTimer == nil {
		automaticBanFlushTimer = time.AfterFunc(automaticBanFlushDelay, FlushAutomaticBans)
	}
}

// FlushAutomaticBans 立即把台账落盘（去抖定时器到期、进程退出、测试均调用它）。
func FlushAutomaticBans() {
	automaticBanMu.Lock()
	defer automaticBanMu.Unlock()
	automaticBanFlushTimer = nil
	if !automaticBanDirty || !automaticBanLoaded || automaticBanPath == "" {
		return
	}
	if removed := pruneAutomaticBansLocked(time.Now()); removed > 0 {
		log.Printf("[跨群封禁] 落盘前保留期裁剪：移除 %d 条，剩余 %d 条", removed, len(automaticBans))
	}
	if err := persistAutomaticBansLocked(); err != nil {
		log.Printf("[跨群封禁] 保存自动封禁台账失败（将重试）: %v", err)
		markAutomaticBanDirtyLocked()
		return
	}
	automaticBanDirty = false
	automaticBanPersistRuns++
}

// flushAutomaticBansLocked 用于"必须立刻持久化"的路径（申诉回收/管理员释放）。
func flushAutomaticBansLocked() {
	if automaticBanFlushTimer != nil {
		automaticBanFlushTimer.Stop()
		automaticBanFlushTimer = nil
	}
	automaticBanDirty = true
	automaticBanFlushTimer = time.AfterFunc(0, func() { FlushAutomaticBans() })
}

// AutomaticBanPersistRuns 返回实际落盘次数（诊断/测试用）。
func AutomaticBanPersistRuns() uint64 {
	automaticBanMu.Lock()
	defer automaticBanMu.Unlock()
	return automaticBanPersistRuns
}

func automaticBanKey(chatID, userID int64) string {
	return fmt.Sprintf("%d:%d", chatID, userID)
}

// RecordAutomaticBan records a cross-group automatic ban before its Telegram
// action is dispatched.  The record gives a later verified appeal enough
// information to release the same user's fan-out bans; the action outbox
// remains the source of truth for the individual network operation.
func RecordAutomaticBan(chatID, userID, sourceChatID int64, reason string) {
	if chatID == 0 || userID == 0 {
		return
	}
	automaticBanMu.Lock()
	defer automaticBanMu.Unlock()
	ensureAutomaticBansLocked()
	automaticBans[automaticBanKey(chatID, userID)] = automaticBanEntry{
		ChatID:       chatID,
		UserID:       userID,
		SourceChatID: sourceChatID,
		Reason:       reason,
		CreatedAt:    time.Now().UnixNano(),
	}
	// R132：只置脏 + 去抖落盘，避免"每群一次全量 marshal"。
	markAutomaticBanDirtyLocked()
}

// RecordAutomaticBansBatch 为一次跨群扇出登记多个目标群，只在末尾安排一次落盘
// （R132：把"每群一次 44MB 全量写"降为"每次同步一次"）。
func RecordAutomaticBansBatch(chatIDs []int64, userID, sourceChatID int64, reason string) {
	if userID == 0 || len(chatIDs) == 0 {
		return
	}
	automaticBanMu.Lock()
	defer automaticBanMu.Unlock()
	ensureAutomaticBansLocked()
	now := time.Now().UnixNano()
	for _, chatID := range chatIDs {
		if chatID == 0 {
			continue
		}
		automaticBans[automaticBanKey(chatID, userID)] = automaticBanEntry{
			ChatID: chatID, UserID: userID, SourceChatID: sourceChatID,
			Reason: reason, CreatedAt: now,
		}
	}
	markAutomaticBanDirtyLocked()
}

// ClearAutomaticBan removes one group's automatic-ban ledger entry after an
// explicit administrator release.  It does not call Telegram by itself.
func ClearAutomaticBan(chatID, userID int64) bool {
	if chatID == 0 || userID == 0 {
		return false
	}
	automaticBanMu.Lock()
	defer automaticBanMu.Unlock()
	ensureAutomaticBansLocked()
	key := automaticBanKey(chatID, userID)
	if _, ok := automaticBans[key]; !ok {
		return false
	}
	delete(automaticBans, key)
	// 释放路径必须立刻持久化（否则重启后可能重复解封告警），并清掉待落盘标记。
	automaticBanDirty = true
	if err := persistAutomaticBansLocked(); err != nil {
		log.Printf("[跨群封禁] 删除自动封禁台账失败: %v", err)
	} else {
		automaticBanDirty = false
		automaticBanPersistRuns++
	}
	return true
}

// AutomaticBanRecord is a read-only projection of the cross-group ban
// ledger. It is used by targeted reconciliation and never contains a token or
// provider credential.
type AutomaticBanRecord struct {
	ChatID       int64  `json:"chatId"`
	UserID       int64  `json:"userId"`
	SourceChatID int64  `json:"sourceChatId"`
	Reason       string `json:"reason,omitempty"`
	CreatedAt    int64  `json:"createdAt"`
}

// AutomaticBanRecords returns ledger entries for one user and optional group.
// The result is a snapshot; callers cannot mutate the ledger through it.
func AutomaticBanRecords(userID, chatID int64) []AutomaticBanRecord {
	if userID == 0 {
		return nil
	}
	automaticBanMu.Lock()
	ensureAutomaticBansLocked()
	result := make([]AutomaticBanRecord, 0)
	for _, entry := range automaticBans {
		if entry.UserID != userID || (chatID != 0 && entry.ChatID != chatID) {
			continue
		}
		result = append(result, AutomaticBanRecord{ChatID: entry.ChatID, UserID: entry.UserID, SourceChatID: entry.SourceChatID, Reason: entry.Reason, CreatedAt: entry.CreatedAt})
	}
	automaticBanMu.Unlock()
	sort.Slice(result, func(i, j int) bool {
		if result[i].CreatedAt != result[j].CreatedAt {
			return result[i].CreatedAt < result[j].CreatedAt
		}
		return result[i].ChatID < result[j].ChatID
	})
	return result
}

// SyncUnban releases the fan-out automatic bans recorded for a successful
// appeal.  The appealed group is already verified by the caller and is
// excluded from the redundant unban request.  Entries are removed only after
// all target actions have been handed to the durable action queue.
func SyncUnban(bot *tgbotapi.BotAPI, userID, excludeChatID int64) int {
	if userID == 0 {
		return 0
	}
	automaticBanMu.Lock()
	ensureAutomaticBansLocked()
	targets := make([]automaticBanTarget, 0)
	cleanup := make([]automaticBanTarget, 0)
	for key, entry := range automaticBans {
		if entry.UserID != userID {
			continue
		}
		item := automaticBanTarget{Key: key, Entry: entry}
		cleanup = append(cleanup, item)
		if entry.ChatID == excludeChatID || !common.IsManagedGroup(entry.ChatID) {
			continue
		}
		targets = append(targets, item)
	}
	automaticBanMu.Unlock()

	for _, target := range targets {
		tgapi.EnqueueUnban(bot, target.Entry.ChatID, userID, "appeal-cross-group")
	}

	// The appealed group is already converged, so remove its ledger entry too;
	// otherwise a later appeal would keep treating it as a stale fan-out target.
	// Match CreatedAt so a concurrent new ban is never deleted by this cleanup.
	if len(cleanup) > 0 {
		automaticBanMu.Lock()
		ensureAutomaticBansLocked()
		removed := 0
		for _, item := range cleanup {
			if current, ok := automaticBans[item.Key]; ok && current.UserID == userID && current.CreatedAt == item.Entry.CreatedAt {
				delete(automaticBans, item.Key)
				removed++
			}
		}
		if removed > 0 {
			automaticBanDirty = true
			if err := persistAutomaticBansLocked(); err != nil {
				log.Printf("[跨群封禁] 保存跨群解封台账失败: %v", err)
			} else {
				automaticBanDirty = false
				automaticBanPersistRuns++
			}
		}
		automaticBanMu.Unlock()
	}

	if len(targets) > 0 {
		log.Printf("[跨群解封] 用户 %d: 已入队%d个关联群", userID, len(targets))
	}
	return len(targets)
}
