// Package whitelist owns the global user bypass list.
//
// The list is deliberately independent from the moderation domain.  The
// registry asks this package one O(1) question before dispatching an update;
// therefore a whitelisted person's ordinary group updates are invisible to
// every moderation module. Private Agent text and appeal commands are
// deliberately allowed through so an administrator can still use the bot's
// conversational control plane.
package whitelist

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const (
	fileVersion  = 1
	maxEntries   = 10000
	maxNameRunes = 160
)

// Entry describes one globally exempt user.  Manual is the durable operator
// decision; AdminGroups records the managed groups in which Telegram currently
// reports the user as an administrator.  An entry remains while either source
// is present.  This means a manually-added administrator cannot be removed by a
// weekly refresh, while a demoted auto-only administrator is removed safely.
type Entry struct {
	UserID      int64   `json:"userId"`
	Name        string  `json:"name,omitempty"`
	Username    string  `json:"username,omitempty"`
	Manual      bool    `json:"manual,omitempty"`
	AdminGroups []int64 `json:"adminGroups,omitempty"`
	UpdatedAt   string  `json:"updatedAt"`
}

// AdminIdentity is the small identity projection needed by the cache refresh.
type AdminIdentity struct {
	UserID   int64
	Name     string
	Username string
}

// Patch is the system ChangeSet payload.  Add is intentionally explicit and
// auditable; Remove only removes the manual source and never revokes a live
// administrator's automatic protection.
type Patch struct {
	Add    []Entry `json:"add,omitempty"`
	Remove []int64 `json:"remove,omitempty"`
}

type snapshot struct {
	Version         int              `json:"version"`
	ResourceVersion int64            `json:"resourceVersion,omitempty"`
	GeneratedAt     string           `json:"generatedAt"`
	Entries         map[string]Entry `json:"entries"`
}

type store struct {
	mu              sync.RWMutex
	persistMu       sync.Mutex
	path            string
	entries         map[int64]Entry
	initialized     bool
	resourceVersion int64
	// dirty retains a failed write intent. Pruning removes automatic sources
	// from memory first; without this marker a later idempotent prune would see
	// no delta and never repair stale disk state after a transient write error.
	dirty bool
}

var global = &store{entries: map[int64]Entry{}, resourceVersion: 1}
var bypasses atomic.Int64

// Configure selects the durable file and enables automatic administrator
// synchronization.  It is called by the production composition root after
// CONFIG_PATH is known.  Tests and embedders may leave the store unconfigured;
// in that mode the in-memory API remains usable but refreshes do not write a
// host file unexpectedly.
func Configure(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("白名单路径为空")
	}
	global.mu.Lock()
	global.path = path
	global.initialized = true
	if global.entries == nil {
		global.entries = map[int64]Entry{}
	}
	global.mu.Unlock()
	return nil
}

// DefaultPath derives the production path from WHITELIST_PATH or the config
// directory.  The fallback is the deployed bot data directory.
func DefaultPath() string {
	if p := strings.TrimSpace(os.Getenv("WHITELIST_PATH")); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("CONFIG_PATH")); p != "" {
		return filepath.Join(filepath.Dir(p), "whitelist.json")
	}
	return "/opt/tg-unban-bot/whitelist.json"
}

// Load restores the configured snapshot.  A missing file is a valid first
// boot and leaves the current in-memory entries untouched.
func Load() error {
	global.mu.RLock()
	path, initialized := global.path, global.initialized
	global.mu.RUnlock()
	if !initialized || path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读取白名单失败: %w", err)
	}
	var snap snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return fmt.Errorf("解析白名单失败: %w", err)
	}
	if snap.Entries == nil {
		return fmt.Errorf("解析白名单失败: entries 为空")
	}
	next := make(map[int64]Entry, len(snap.Entries))
	for key, entry := range snap.Entries {
		id := entry.UserID
		if id == 0 {
			_, _ = fmt.Sscan(key, &id)
		}
		if err := validateEntry(entry, id); err != nil {
			return err
		}
		entry.UserID = id
		entry.AdminGroups = normalizeGroups(entry.AdminGroups)
		next[id] = entry
	}
	global.mu.Lock()
	global.entries = next
	if snap.ResourceVersion > 0 {
		global.resourceVersion = snap.ResourceVersion
	} else if global.resourceVersion <= 0 {
		global.resourceVersion = 1
	}
	global.dirty = false
	global.mu.Unlock()
	return nil
}

// Path returns the active persistence path, if configured.
func Path() string {
	global.mu.RLock()
	defer global.mu.RUnlock()
	return global.path
}

// Is answers the hot-path exemption question in O(1).
func Is(userID int64) bool {
	if userID == 0 {
		return false
	}
	global.mu.RLock()
	entry, ok := global.entries[userID]
	global.mu.RUnlock()
	return ok && (entry.Manual || len(entry.AdminGroups) > 0)
}

// ActorID extracts the human actor from every update type the Bot API can
// deliver.  The registry uses it before any module sees the update.
func ActorID(u tgbotapi.Update) (int64, bool) {
	switch {
	case u.Message != nil && u.Message.From != nil:
		return u.Message.From.ID, true
	case u.EditedMessage != nil && u.EditedMessage.From != nil:
		return u.EditedMessage.From.ID, true
	case u.ChannelPost != nil && u.ChannelPost.From != nil:
		return u.ChannelPost.From.ID, true
	case u.EditedChannelPost != nil && u.EditedChannelPost.From != nil:
		return u.EditedChannelPost.From.ID, true
	case u.CallbackQuery != nil && u.CallbackQuery.From != nil:
		return u.CallbackQuery.From.ID, true
	case u.InlineQuery != nil && u.InlineQuery.From != nil:
		return u.InlineQuery.From.ID, true
	case u.ChosenInlineResult != nil && u.ChosenInlineResult.From != nil:
		return u.ChosenInlineResult.From.ID, true
	case u.ShippingQuery != nil && u.ShippingQuery.From != nil:
		return u.ShippingQuery.From.ID, true
	case u.PreCheckoutQuery != nil && u.PreCheckoutQuery.From != nil:
		return u.PreCheckoutQuery.From.ID, true
	case u.MyChatMember != nil:
		return u.MyChatMember.From.ID, true
	case u.ChatMember != nil:
		return u.ChatMember.From.ID, true
	case u.ChatJoinRequest != nil:
		return u.ChatJoinRequest.From.ID, true
	case u.PollAnswer != nil:
		return u.PollAnswer.User.ID, true
	default:
		return 0, false
	}
}

// ShouldBypass is the registry-facing guard.  It also counts bypassed updates
// for the runtime view without logging message contents or user identifiers.
func ShouldBypass(u tgbotapi.Update) bool {
	// Inline button callbacks are control-plane events, not user content. A
	// whitelisted administrator must still be able to complete private appeals
	// and operate vote/captcha buttons; bypassing the callback would leave the
	// Telegram client spinning with no handler-visible feedback.
	if u.CallbackQuery != nil {
		return false
	}
	// Bot membership updates are state synchronization events, not user content;
	// skipping them when the actor is already whitelisted would leave the bot
	// admission guard stale. Bot-authored messages are also never globally
	// exempt: admin status is group-scoped and is checked by the bot-message
	// guard before normal moderation. Human membership updates retain the
	// existing global whitelist semantics. Join/leave service messages are
	// housekeeping events and must remain visible to the cleanup handler.
	if u.MyChatMember != nil ||
		(u.ChatMember != nil && u.ChatMember.NewChatMember.User != nil && u.ChatMember.NewChatMember.User.IsBot) ||
		(u.Message != nil && u.Message.From != nil && u.Message.From.IsBot) ||
		(u.EditedMessage != nil && u.EditedMessage.From != nil && u.EditedMessage.From.IsBot) {
		return false
	}
	if isJoinLeaveServiceMessage(u) {
		return false
	}
	// Private Agent text and appeal commands are control-plane entry points, not
	// group content. Keep them reachable for globally whitelisted
	// administrators; group moderation remains fully bypassed.
	if isPrivateAppealCommand(u) || isPrivateAgentText(u) {
		return false
	}
	userID, ok := ActorID(u)
	if !ok || !Is(userID) {
		return false
	}
	bypasses.Add(1)
	return true
}

func isPrivateAppealCommand(u tgbotapi.Update) bool {
	msg := u.Message
	if msg == nil || msg.Chat == nil {
		return false
	}
	parts := strings.Fields(strings.TrimSpace(msg.Text))
	if len(parts) == 0 {
		return false
	}
	command := strings.ToLower(strings.Split(parts[0], "@")[0])
	if msg.Chat.IsPrivate() {
		switch command {
		case "/start", "/help", "/cancel", "/chat", "/ask", "/agent", "/new":
			return true
		}
	}
	if msg.Chat.IsGroup() || msg.Chat.IsSuperGroup() {
		switch command {
		case "/chat", "/ask", "/agent", "/new":
			return true
		}
	}
	return false
}

func isPrivateAgentText(u tgbotapi.Update) bool {
	msg := u.Message
	if msg == nil || msg.Chat == nil || msg.From == nil || msg.From.IsBot || !msg.Chat.IsPrivate() {
		return false
	}
	text := strings.TrimSpace(msg.Text)
	return text != "" && !strings.HasPrefix(text, "/")
}

func isJoinLeaveServiceMessage(u tgbotapi.Update) bool {
	msg := u.Message
	return msg != nil && msg.Chat != nil && (len(msg.NewChatMembers) > 0 || msg.LeftChatMember != nil)
}

// BypassCount returns the process-local count since startup.
func BypassCount() int64 { return bypasses.Load() }

// ResetForTest clears process state without touching any production file.
// It is intentionally small and only used by isolated unit/black-box tests.
func ResetForTest() {
	global.mu.Lock()
	global.path = ""
	global.initialized = false
	global.entries = map[int64]Entry{}
	global.resourceVersion = 1
	global.dirty = false
	global.mu.Unlock()
	bypasses.Store(0)
}

// Snapshot returns a deterministic copy for Control API and tests.
func Snapshot() []Entry {
	global.mu.RLock()
	out := make([]Entry, 0, len(global.entries))
	for _, entry := range global.entries {
		entry.AdminGroups = append([]int64(nil), entry.AdminGroups...)
		out = append(out, entry)
	}
	global.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].UserID < out[j].UserID })
	return out
}

// ResourceVersion is the durable whitelist snapshot version exposed to the
// control-plane resource catalog.
func ResourceVersion() int64 {
	global.mu.RLock()
	defer global.mu.RUnlock()
	if global.resourceVersion <= 0 {
		return 1
	}
	return global.resourceVersion
}

// Count returns active entries.
func Count() int { return len(Snapshot()) }

// AddManual adds or updates a manually managed entry.  It is used by the
// ChangeSet publisher; no caller writes the JSON file directly.
func AddManual(entry Entry) error {
	entry.Manual = true
	if err := validateEntry(entry, entry.UserID); err != nil {
		return err
	}
	global.mu.Lock()
	current := global.entries[entry.UserID]
	entry.AdminGroups = normalizeGroups(current.AdminGroups)
	entry.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	global.entries[entry.UserID] = mergeIdentity(current, entry)
	global.mu.Unlock()
	return persist()
}

// RemoveManual removes only the manual source.  Live administrators remain
// protected until a successful administrator refresh removes their admin source.
func RemoveManual(userID int64) error {
	if userID <= 0 {
		return fmt.Errorf("用户 ID 无效: %d", userID)
	}
	global.mu.Lock()
	entry, ok := global.entries[userID]
	if !ok {
		global.mu.Unlock()
		return nil
	}
	entry.Manual = false
	entry.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if len(entry.AdminGroups) == 0 {
		delete(global.entries, userID)
	} else {
		global.entries[userID] = entry
	}
	global.mu.Unlock()
	return persist()
}

// ApplyPatch applies a ChangeSet atomically in memory and persists one
// snapshot.  If persistence fails, the prior snapshot is restored.
func ApplyPatch(p Patch) error {
	if err := ValidatePatch(p); err != nil {
		return err
	}
	global.mu.Lock()
	before := cloneEntries(global.entries)
	for _, entry := range p.Add {
		current := global.entries[entry.UserID]
		entry.Manual = true
		entry.AdminGroups = normalizeGroups(current.AdminGroups)
		entry.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		global.entries[entry.UserID] = mergeIdentity(current, entry)
	}
	for _, userID := range p.Remove {
		entry, ok := global.entries[userID]
		if !ok {
			continue
		}
		entry.Manual = false
		entry.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if len(entry.AdminGroups) == 0 {
			delete(global.entries, userID)
		} else {
			global.entries[userID] = entry
		}
	}
	global.mu.Unlock()
	if err := persist(); err != nil {
		global.mu.Lock()
		global.entries = before
		global.mu.Unlock()
		return err
	}
	return nil
}

// ValidatePatch rejects malformed or unbounded operator input before a
// ChangeSet can be published.
func ValidatePatch(p Patch) error {
	if len(p.Add)+len(p.Remove) == 0 {
		return errors.New("白名单变更为空")
	}
	if len(p.Add) > maxEntries || len(p.Remove) > maxEntries {
		return errors.New("白名单单次变更过大")
	}
	seen := map[int64]bool{}
	for _, entry := range p.Add {
		entry.Manual = true // Add always creates the manual source.
		if err := validateEntry(entry, entry.UserID); err != nil {
			return err
		}
		if seen[entry.UserID] {
			return fmt.Errorf("白名单用户重复: %d", entry.UserID)
		}
		seen[entry.UserID] = true
	}
	for _, userID := range p.Remove {
		if userID <= 0 {
			return fmt.Errorf("白名单用户 ID 无效: %d", userID)
		}
		if seen[userID] {
			return fmt.Errorf("白名单用户同时新增和移除: %d", userID)
		}
		seen[userID] = true
	}
	return nil
}

// SyncAdminGroup records the successful administrator list for one managed
// group.  The operation is idempotent and only that group's automatic source
// is changed; failed scans therefore cannot accidentally clear protection.
func SyncAdminGroup(chatID int64, admins []AdminIdentity) error {
	if chatID == 0 {
		return errors.New("群 ID 无效")
	}
	global.mu.Lock()
	if !global.initialized {
		global.mu.Unlock()
		return nil
	}
	adminIDs := make(map[int64]AdminIdentity, len(admins))
	for _, admin := range admins {
		if admin.UserID > 0 {
			adminIDs[admin.UserID] = admin
		}
	}
	for id, entry := range global.entries {
		if !containsGroup(entry.AdminGroups, chatID) {
			continue
		}
		if _, ok := adminIDs[id]; !ok {
			entry.AdminGroups = removeGroup(entry.AdminGroups, chatID)
			entry.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
			if !entry.Manual && len(entry.AdminGroups) == 0 {
				delete(global.entries, id)
			} else {
				global.entries[id] = entry
			}
		}
	}
	for id, admin := range adminIDs {
		entry := global.entries[id]
		entry.UserID = id
		entry.AdminGroups = addGroup(entry.AdminGroups, chatID)
		entry.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if entry.Name == "" {
			entry.Name = admin.Name
		}
		if entry.Username == "" {
			entry.Username = admin.Username
		}
		global.entries[id] = entry
	}
	global.mu.Unlock()
	// Avoid holding the store lock while doing disk I/O.
	return persist()
}

// PruneAdminGroups removes automatic administrator sources for groups that are
// no longer in the managed-group snapshot. Manual whitelist entries remain
// untouched. This is deliberately separate from SyncAdminGroup: an empty
// Telegram administrator response is treated as an uncertain scan result, but
// a group removed from the authoritative config is a definitive state change.
func PruneAdminGroups(keep map[int64]struct{}) error {
	global.mu.Lock()
	if !global.initialized {
		global.mu.Unlock()
		return nil
	}
	changed := false
	for id, entry := range global.entries {
		filtered := make([]int64, 0, len(entry.AdminGroups))
		for _, chatID := range entry.AdminGroups {
			if _, ok := keep[chatID]; ok {
				filtered = append(filtered, chatID)
			}
		}
		filtered = normalizeGroups(filtered)
		if len(filtered) == len(entry.AdminGroups) {
			continue
		}
		changed = true
		entry.AdminGroups = filtered
		entry.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if !entry.Manual && len(entry.AdminGroups) == 0 {
			delete(global.entries, id)
		} else {
			global.entries[id] = entry
		}
	}
	needsPersist := changed || global.dirty
	global.mu.Unlock()
	if !needsPersist {
		return nil
	}
	return persist()
}

// SetAdminMembership applies an authoritative ChatMember event for one user.
// Full weekly scans remain the source of truth for the complete group; events
// keep promotions and demotions effective without waiting seven days.
func SetAdminMembership(chatID int64, admin AdminIdentity, isAdmin bool) error {
	if chatID == 0 || admin.UserID <= 0 {
		return errors.New("管理员身份无效")
	}
	global.mu.Lock()
	if !global.initialized {
		global.mu.Unlock()
		return nil
	}
	entry := global.entries[admin.UserID]
	entry.UserID = admin.UserID
	if admin.Name != "" {
		entry.Name = admin.Name
	}
	if admin.Username != "" {
		entry.Username = admin.Username
	}
	if isAdmin {
		entry.AdminGroups = addGroup(entry.AdminGroups, chatID)
	} else {
		entry.AdminGroups = removeGroup(entry.AdminGroups, chatID)
	}
	entry.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if !entry.Manual && len(entry.AdminGroups) == 0 {
		delete(global.entries, admin.UserID)
	} else {
		global.entries[admin.UserID] = entry
	}
	global.mu.Unlock()
	return persist()
}

// Replace restores a complete snapshot.  It is used by ChangeSet rollback and
// tests; it deliberately preserves source metadata.
func Replace(entries []Entry) error {
	next := make(map[int64]Entry, len(entries))
	for _, entry := range entries {
		if err := validateEntry(entry, entry.UserID); err != nil {
			return err
		}
		next[entry.UserID] = entry
	}
	global.mu.Lock()
	global.entries = next
	global.mu.Unlock()
	return persist()
}

func validateEntry(entry Entry, id int64) error {
	if id <= 0 {
		return fmt.Errorf("白名单用户 ID 无效: %d", id)
	}
	if !entry.Manual && len(entry.AdminGroups) == 0 {
		return fmt.Errorf("白名单用户 %d 没有有效来源", id)
	}
	if len([]rune(entry.Name)) > maxNameRunes || len([]rune(entry.Username)) > maxNameRunes {
		return fmt.Errorf("白名单用户 %d 名称过长", id)
	}
	return nil
}

func mergeIdentity(current, incoming Entry) Entry {
	if incoming.Name == "" {
		incoming.Name = current.Name
	}
	if incoming.Username == "" {
		incoming.Username = current.Username
	}
	return incoming
}

func cloneEntries(src map[int64]Entry) map[int64]Entry {
	out := make(map[int64]Entry, len(src))
	for id, entry := range src {
		entry.AdminGroups = append([]int64(nil), entry.AdminGroups...)
		out[id] = entry
	}
	return out
}

func normalizeGroups(groups []int64) []int64 {
	seen := map[int64]bool{}
	out := make([]int64, 0, len(groups))
	for _, group := range groups {
		if group != 0 && !seen[group] {
			seen[group] = true
			out = append(out, group)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func containsGroup(groups []int64, target int64) bool {
	for _, group := range groups {
		if group == target {
			return true
		}
	}
	return false
}

func addGroup(groups []int64, target int64) []int64 {
	if !containsGroup(groups, target) {
		groups = append(groups, target)
	}
	return normalizeGroups(groups)
}

func removeGroup(groups []int64, target int64) []int64 {
	out := groups[:0]
	for _, group := range groups {
		if group != target {
			out = append(out, group)
		}
	}
	return normalizeGroups(out)
}

func persist() error {
	global.mu.Lock()
	defer global.mu.Unlock()
	if !global.initialized || global.path == "" {
		return nil
	}
	version := global.resourceVersion
	if version <= 0 {
		version = 1
	}
	version++
	if err := persistSnapshot(global.path, global.initialized, global.entries, version); err != nil {
		global.dirty = true
		return err
	}
	global.resourceVersion = version
	global.dirty = false
	return nil
}

func persistSnapshot(path string, initialized bool, entries map[int64]Entry, resourceVersion int64) error {
	if !initialized || path == "" {
		return nil
	}
	global.persistMu.Lock()
	defer global.persistMu.Unlock()
	// R125：测试二进制禁止写生产数据目录（fail closed）。
	if err := guardProdWrite(path); err != nil {
		return err
	}
	copyEntries := cloneEntries(entries)
	encoded := make(map[string]Entry, len(copyEntries))
	for id, entry := range copyEntries {
		encoded[fmt.Sprintf("%d", id)] = entry
	}
	raw, err := json.MarshalIndent(snapshot{Version: fileVersion, ResourceVersion: resourceVersion, GeneratedAt: time.Now().UTC().Format(time.RFC3339Nano), Entries: encoded}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".whitelist-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
