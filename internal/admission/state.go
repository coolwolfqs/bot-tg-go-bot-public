// Package admission owns the cross-group entry-review state.
//
// A captcha is presented in one or more managed groups, but the user's
// admission decision is global to the bot.  Keeping that state here prevents
// the captcha handler, moderation engine and punishment domain from making
// conflicting decisions for the same user.
package admission

import (
	"context"
	"encoding/json"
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

const (
	stateVersion    = 1
	persistInterval = time.Minute
	maxUsers        = 10000
	staleUserAge    = 7 * 24 * time.Hour
	verificationTTL = 24 * time.Hour
)

// VerificationTrustWindow is the period during which a successful captcha
// in one managed group automatically admits the same user to other groups.
// A bounded window avoids turning a one-click challenge into permanent trust.
const VerificationTrustWindow = verificationTTL

type pendingGroup struct {
	ChatID    int64  `json:"chat_id"`
	UpdatedAt int64  `json:"updated_at"`
	ExpiresAt int64  `json:"expires_at,omitempty"`
	Answer    int    `json:"answer,omitempty"`
	UserName  string `json:"user_name,omitempty"`
	MessageID int    `json:"message_id,omitempty"`
	Challenge bool   `json:"challenge,omitempty"`
	// R135：验证卡片改走私聊。CardChatID 记录卡片实际所在会话（0=与目标群相同），
	// A/B 保存题面操作数，便于用户在私聊 /start 后补发同一道题（不重新生成）。
	CardChatID int64 `json:"card_chat_id,omitempty"`
	A          int   `json:"a,omitempty"`
	B          int   `json:"b,omitempty"`
	// R142：验证超时标记。用户超时后仍被禁言，私聊机器人 /start 可自助解除；
	// 这条路径不是"违规申诉"，因此不受累计解封次数上限限制。
	TimedOut bool `json:"timed_out,omitempty"`
}

type memberGroup struct {
	ChatID    int64 `json:"chat_id"`
	UpdatedAt int64 `json:"updated_at"`
}

type userState struct {
	PendingGroups  map[string]pendingGroup `json:"pending_groups,omitempty"`
	ReleasedGroups map[string]int64        `json:"released_groups,omitempty"`
	MemberGroups   map[string]memberGroup  `json:"member_groups,omitempty"`
	VerifiedUntil  int64                   `json:"verified_until,omitempty"`
	LastSeen       int64                   `json:"last_seen"`
}

type stateFile struct {
	Version int                  `json:"version"`
	Users   map[string]userState `json:"users"`
}

// PendingChallenge is the public recovery view used by admin to rehydrate a
// captcha after a process restart.  It intentionally contains only the
// challenge metadata needed to validate/delete the card; no bot token or chat
// content is persisted here.
type PendingChallenge struct {
	UserID     int64
	ChatID     int64
	Answer     int
	UserName   string
	MessageID  int
	ExpiresAt  time.Time
	CardChatID int64
	A          int
	B          int
}

var (
	stateMu     sync.RWMutex
	users       = map[int64]*userState{}
	statePath   string
	stateLoaded bool
	stateDirty  bool
)

// DefaultStatePath returns the bot-owned state path.  Tests and embedders can
// override it with CAPTCHA_STATE_PATH; production keeps it beside the other
// bot state files.
func DefaultStatePath() string {
	if p := strings.TrimSpace(os.Getenv("CAPTCHA_STATE_PATH")); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("CONFIG_PATH")); p != "" {
		return filepath.Join(filepath.Dir(p), "captcha_state.json")
	}
	return "/opt/tg-unban-bot/captcha_state.json"
}

// Configure selects the persistence path and resets only the package loading
// guard.  It is intended to be called once during startup; tests may call it
// between isolated cases.
func Configure(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("验证码状态持久化路径为空")
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	statePath = path
	stateLoaded = false
	stateDirty = false
	users = map[int64]*userState{}
	return nil
}

// Load restores the durable admission state.  A missing file is a valid first
// run and is intentionally silent.
func Load() error {
	stateMu.Lock()
	defer stateMu.Unlock()
	if stateLoaded {
		return nil
	}
	if statePath == "" {
		// Unit tests that do not need persistence should not touch /opt.
		stateLoaded = true
		return nil
	}
	raw, err := os.ReadFile(statePath)
	if os.IsNotExist(err) {
		stateLoaded = true
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取验证码状态失败: %w", err)
	}
	var f stateFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return fmt.Errorf("解析验证码状态失败: %w", err)
	}
	for key, stored := range f.Users {
		uid, err := strconv.ParseInt(key, 10, 64)
		if err != nil || uid == 0 {
			continue
		}
		st := stored
		if st.PendingGroups == nil {
			st.PendingGroups = map[string]pendingGroup{}
		}
		if st.MemberGroups == nil {
			st.MemberGroups = map[string]memberGroup{}
		}
		if st.ReleasedGroups == nil {
			st.ReleasedGroups = map[string]int64{}
		}
		users[uid] = &st
	}
	pruneLocked(time.Now().Unix())
	stateLoaded = true
	log.Printf("[入群审核] 已加载 %d 个跨群状态", len(users))
	return nil
}

// StartPersistLoopContext periodically flushes state changes while allowing a
// graceful shutdown to stop the goroutine.
func StartPersistLoopContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[入群审核] 状态保存 goroutine panic 已恢复: %v", r)
			}
		}()
		ticker := time.NewTicker(persistInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := PersistNow(); err != nil {
					log.Printf("[入群审核] 状态保存失败: %v", err)
				}
			}
		}
	}()
}

// PersistNow atomically writes the state if it changed since the last flush.
func PersistNow() error {
	stateMu.Lock()
	defer stateMu.Unlock()
	return persistLocked()
}

func persistLocked() error {
	if !stateDirty || statePath == "" {
		return nil
	}
	now := time.Now().Unix()
	pruneLocked(now)
	file := stateFile{Version: stateVersion, Users: make(map[string]userState, len(users))}
	for uid, st := range users {
		if st == nil {
			continue
		}
		copyState := *st
		copyState.PendingGroups = clonePending(st.PendingGroups)
		copyState.ReleasedGroups = cloneReleases(st.ReleasedGroups)
		copyState.MemberGroups = cloneMembers(st.MemberGroups)
		file.Users[strconv.FormatInt(uid, 10)] = copyState
	}
	raw, err := json.Marshal(file)
	if err != nil {
		return err
	}
	if err := common.AtomicWriteFile(statePath, raw, 0o600); err != nil {
		return err
	}
	stateDirty = false
	return nil
}

func clonePending(src map[string]pendingGroup) map[string]pendingGroup {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]pendingGroup, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func cloneMembers(src map[string]memberGroup) map[string]memberGroup {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]memberGroup, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func cloneReleases(src map[string]int64) map[string]int64 {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]int64, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func userKey(userID int64) string  { return strconv.FormatInt(userID, 10) }
func groupKey(chatID int64) string { return strconv.FormatInt(chatID, 10) }

func ensureUserLocked(userID int64) *userState {
	st := users[userID]
	if st == nil {
		st = &userState{}
		users[userID] = st
	}
	if st.PendingGroups == nil {
		st.PendingGroups = map[string]pendingGroup{}
	}
	if st.MemberGroups == nil {
		st.MemberGroups = map[string]memberGroup{}
	}
	if st.ReleasedGroups == nil {
		st.ReleasedGroups = map[string]int64{}
	}
	return st
}

func verifiedLocked(st *userState, now int64) bool {
	return st != nil && st.VerifiedUntil > now
}

func pendingLocked(st *userState, now int64) bool {
	return st != nil && !verifiedLocked(st, now) && len(st.PendingGroups) > 0
}

// IsVerified reports whether the user has a recent successful captcha.
func IsVerified(userID int64) bool {
	if userID == 0 {
		return false
	}
	now := time.Now().Unix()
	stateMu.RLock()
	defer stateMu.RUnlock()
	return verifiedLocked(users[userID], now)
}

// IsPending reports whether automatic moderation must treat this user as
// entry-review protected in every managed group.
func IsPending(userID int64) bool {
	if userID == 0 {
		return false
	}
	now := time.Now().Unix()
	stateMu.RLock()
	defer stateMu.RUnlock()
	return pendingLocked(users[userID], now)
}

// IsPendingForGroup reports whether this user is still protected by the
// admission gate in the specified group.  A successful appeal may release only
// its target group while another group's captcha remains pending.
func IsPendingForGroup(userID, chatID int64) bool {
	if userID == 0 || chatID == 0 {
		return false
	}
	now := time.Now().Unix()
	stateMu.RLock()
	defer stateMu.RUnlock()
	st := users[userID]
	if !pendingLocked(st, now) {
		return false
	}
	if until := st.ReleasedGroups[groupKey(chatID)]; until > now {
		return false
	}
	// A global pending session applies to a newly observed managed group too.
	// The only exception is the group explicitly released by a successful
	// appeal; other groups and future joins remain behind the admission gate.
	return true
}

// TrackMember records a currently observed member only for users that already
// have an admission record.  This prevents ordinary group traffic from making
// the state file grow for every user in every managed group.
func TrackMember(userID, chatID int64) {
	if userID == 0 || chatID == 0 {
		return
	}
	now := time.Now().Unix()
	stateMu.Lock()
	defer stateMu.Unlock()
	st := users[userID]
	if st == nil || (!verifiedLocked(st, now) && len(st.PendingGroups) == 0) {
		return
	}
	if st.MemberGroups == nil {
		st.MemberGroups = map[string]memberGroup{}
	}
	st.MemberGroups[groupKey(chatID)] = memberGroup{ChatID: chatID, UpdatedAt: now}
	st.LastSeen = now
	stateDirty = true
}

// ForgetMember removes a group membership and its pending challenge.  A user
// who leaves all groups no longer needs a cross-group admission record.
func ForgetMember(userID, chatID int64) {
	if userID == 0 || chatID == 0 {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	st := users[userID]
	if st == nil {
		return
	}
	key := groupKey(chatID)
	delete(st.MemberGroups, key)
	delete(st.PendingGroups, key)
	delete(st.ReleasedGroups, key)
	st.LastSeen = time.Now().Unix()
	if len(st.MemberGroups) == 0 && len(st.PendingGroups) == 0 && len(st.ReleasedGroups) == 0 && !verifiedLocked(st, st.LastSeen) {
		delete(users, userID)
	}
	stateDirty = true
}

// BeginPending starts or joins the user's global review session.  It returns
// true when a prior successful review still admits the user automatically.
func BeginPending(userID, chatID int64, challengeExpiresAt time.Time, answer int, userName string) bool {
	return BeginPendingWithQuestion(userID, chatID, challengeExpiresAt, 0, 0, answer, userName)
}

// BeginPendingWithQuestion 同 BeginPending，同时记录题面操作数（R135：私聊验证）。
func BeginPendingWithQuestion(userID, chatID int64, challengeExpiresAt time.Time, a, b, answer int, userName string) bool {
	if userID == 0 || chatID == 0 {
		return false
	}
	now := time.Now().Unix()
	stateMu.Lock()
	defer stateMu.Unlock()
	st := ensureUserLocked(userID)
	key := groupKey(chatID)
	if verifiedLocked(st, now) {
		delete(st.ReleasedGroups, key)
		st.MemberGroups[key] = memberGroup{ChatID: chatID, UpdatedAt: now}
		st.LastSeen = now
		stateDirty = true
		return true
	}
	st.VerifiedUntil = 0
	delete(st.ReleasedGroups, key)
	st.PendingGroups[key] = pendingGroup{
		ChatID: chatID, UpdatedAt: now, ExpiresAt: challengeExpiresAt.Unix(),
		Answer: answer, UserName: userName, Challenge: answer > 0, A: a, B: b,
	}
	st.MemberGroups[key] = memberGroup{ChatID: chatID, UpdatedAt: now}
	st.LastSeen = now
	stateDirty = true
	// A user entering the review session must not retain an automatic ban that
	// was queued before the member update reached this process.
	tgapi.DropBanTasksForUser(userID)
	if err := persistLocked(); err != nil {
		log.Printf("[入群审核] 开始待审核状态保存失败: %v", err)
	}
	return false
}

// QueuePendingMute atomically registers a target group and queues a mute while
// the user is still pending.  The admission lock is held across enqueue so a
// concurrent successful callback cannot enqueue an unmute before this mute.
func QueuePendingMute(bot *tgbotapi.BotAPI, userID, chatID int64, source string) bool {
	if bot == nil || userID == 0 || chatID == 0 {
		return false
	}
	now := time.Now().Unix()
	stateMu.Lock()
	defer stateMu.Unlock()
	st := users[userID]
	key := groupKey(chatID)
	if !pendingLocked(st, now) {
		return false
	}
	if until := st.ReleasedGroups[key]; until > now {
		return false
	}
	if st.PendingGroups == nil {
		st.PendingGroups = map[string]pendingGroup{}
	}
	if st.MemberGroups == nil {
		st.MemberGroups = map[string]memberGroup{}
	}
	if st.ReleasedGroups == nil {
		st.ReleasedGroups = map[string]int64{}
	}
	pg := st.PendingGroups[key]
	pg.ChatID = chatID
	pg.UpdatedAt = now
	// Preserve the source challenge's answer/card metadata when a message or
	// moderation event reasserts the mute for the same group.
	st.PendingGroups[key] = pg
	st.MemberGroups[key] = memberGroup{ChatID: chatID, UpdatedAt: now}
	st.LastSeen = now
	stateDirty = true
	tgapi.EnqueueRestrict(bot, chatID, userID, source)
	if err := persistLocked(); err != nil {
		log.Printf("[入群审核] 同步禁言状态保存失败: %v", err)
	}
	return true
}

// RecordChallengeCard stores the Telegram message ID after the card has been
// sent.  This lets a restart rehydrate local captcha state and clean the card
// at the same deadline instead of leaving the user permanently pending.
func RecordChallengeCard(userID, chatID int64, messageID int) bool {
	return RecordChallengeCardIn(userID, chatID, chatID, messageID)
}

// RecordChallengeCardIn 记录验证卡片所在会话（R135：私聊卡片 cardChatID=userID）。
func RecordChallengeCardIn(userID, chatID, cardChatID int64, messageID int) bool {
	if userID == 0 || chatID == 0 || messageID <= 0 {
		return false
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	st := users[userID]
	if st == nil || !pendingLocked(st, time.Now().Unix()) {
		return false
	}
	key := groupKey(chatID)
	pg, ok := st.PendingGroups[key]
	if !ok || !pg.Challenge {
		return false
	}
	pg.MessageID = messageID
	if cardChatID != 0 {
		pg.CardChatID = cardChatID
	}
	pg.UpdatedAt = time.Now().Unix()
	st.PendingGroups[key] = pg
	st.LastSeen = pg.UpdatedAt
	stateDirty = true
	if err := persistLocked(); err != nil {
		log.Printf("[入群审核] 验证卡片状态保存失败: %v", err)
	}
	return true
}

// EndChallenge keeps the global mute but marks the local captcha challenge
// as timed out.  A timed-out user must use the existing appeal flow; a later
// restart must not resurrect an already expired answer/card.
func EndChallenge(userID, chatID int64) bool {
	if userID == 0 || chatID == 0 {
		return false
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	st := users[userID]
	if st == nil {
		return false
	}
	key := groupKey(chatID)
	pg, ok := st.PendingGroups[key]
	if !ok || !pg.Challenge {
		return false
	}
	pg.Answer = 0
	pg.UserName = ""
	pg.MessageID = 0
	pg.Challenge = false
	pg.UpdatedAt = time.Now().Unix()
	st.PendingGroups[key] = pg
	st.LastSeen = pg.UpdatedAt
	stateDirty = true
	if err := persistLocked(); err != nil {
		log.Printf("[入群审核] 验证挑战结束状态保存失败: %v", err)
	}
	return true
}

// ReleaseByAppeal releases only the appealed group from an expired admission
// session.  It deliberately does not mark the user globally verified: pending
// review in another managed group remains enforced there.
func ReleaseByAppeal(userID, chatID int64) bool {
	if userID == 0 || chatID == 0 {
		return false
	}
	now := time.Now().Unix()
	stateMu.Lock()
	defer stateMu.Unlock()
	st := users[userID]
	if st == nil {
		return false
	}
	key := groupKey(chatID)
	if _, ok := st.PendingGroups[key]; !ok {
		return false
	}
	delete(st.PendingGroups, key)
	if st.ReleasedGroups == nil {
		st.ReleasedGroups = map[string]int64{}
	}
	st.ReleasedGroups[key] = now + int64(verificationTTL/time.Second)
	st.LastSeen = now
	stateDirty = true
	// Remove a stale target-group mute that was queued before the appeal.
	tgapi.DropEnforcementTasksForUserInChat(chatID, userID)
	if err := persistLocked(); err != nil {
		log.Printf("[入群审核] 申诉释放状态保存失败: %v", err)
	}
	return true
}

// MarkChallengeTimedOut 标记某群验证已超时（用户仍禁言，可私聊自助解封）。
func MarkChallengeTimedOut(userID, chatID int64) bool {
	if userID == 0 || chatID == 0 {
		return false
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	st := users[userID]
	if st == nil {
		return false
	}
	key := groupKey(chatID)
	pg, ok := st.PendingGroups[key]
	if !ok {
		return false
	}
	pg.TimedOut = true
	pg.UpdatedAt = time.Now().Unix()
	st.PendingGroups[key] = pg
	st.LastSeen = pg.UpdatedAt
	stateDirty = true
	if err := persistLocked(); err != nil {
		log.Printf("[入群审核] 验证超时状态保存失败: %v", err)
	}
	return true
}

// IsTimedOutForGroup 报告该用户在该群的验证是否已超时（R142：申诉侧据此免限）。
func IsTimedOutForGroup(userID, chatID int64) bool {
	if userID == 0 || chatID == 0 {
		return false
	}
	stateMu.RLock()
	defer stateMu.RUnlock()
	st := users[userID]
	if st == nil {
		return false
	}
	pg, ok := st.PendingGroups[groupKey(chatID)]
	return ok && pg.TimedOut
}

// ValidateChallenge validates a callback against durable challenge metadata.
// It is the restart-safe fallback when the in-memory captcha map is empty.
func ValidateChallenge(userID, chatID int64, answer int) bool {
	if userID == 0 || chatID == 0 || answer <= 0 {
		return false
	}
	now := time.Now().Unix()
	stateMu.RLock()
	defer stateMu.RUnlock()
	st := users[userID]
	if !pendingLocked(st, now) {
		return false
	}
	pg, ok := st.PendingGroups[groupKey(chatID)]
	return ok && pg.Challenge && pg.Answer == answer && (pg.ExpiresAt == 0 || pg.ExpiresAt > now)
}

// PendingChallenges returns challenge records that can be rehydrated after a
// restart.  Expired records are included so admin can run the normal timeout
// path immediately and keep the user muted without accepting an old answer.
func PendingChallenges() []PendingChallenge {
	now := time.Now().Unix()
	stateMu.RLock()
	defer stateMu.RUnlock()
	var out []PendingChallenge
	for userID, st := range users {
		if !pendingLocked(st, now) {
			continue
		}
		for _, pg := range st.PendingGroups {
			if !pg.Challenge || pg.Answer <= 0 || pg.ChatID == 0 {
				continue
			}
			var expiresAt time.Time
			if pg.ExpiresAt > 0 {
				expiresAt = time.Unix(pg.ExpiresAt, 0)
			}
			cardChat := pg.CardChatID
			if cardChat == 0 {
				cardChat = pg.ChatID
			}
			out = append(out, PendingChallenge{
				UserID: userID, ChatID: pg.ChatID, Answer: pg.Answer,
				UserName: pg.UserName, MessageID: pg.MessageID, ExpiresAt: expiresAt,
				CardChatID: cardChat, A: pg.A, B: pg.B,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UserID != out[j].UserID {
			return out[i].UserID < out[j].UserID
		}
		return out[i].ChatID < out[j].ChatID
	})
	return out
}

// PendingChallengeForUser 返回该用户当前待验证挑战（取最早到期的一条），
// 供私聊 /start 后补发验证卡片（R135）。
func PendingChallengeForUser(userID int64) (PendingChallenge, bool) {
	if userID == 0 {
		return PendingChallenge{}, false
	}
	var best PendingChallenge
	found := false
	for _, c := range PendingChallenges() {
		if c.UserID != userID {
			continue
		}
		if !found || c.ExpiresAt.Before(best.ExpiresAt) {
			best, found = c, true
		}
	}
	return best, found
}

// ValidateChallengeAnyGroup 在私聊回调里按用户校验答案（不依赖回调所在会话），
// 返回命中的目标群。R135：验证卡片在私聊，回调 chat 是用户 ID 而非群 ID。
func ValidateChallengeAnyGroup(userID int64, answer int) (int64, bool) {
	if userID == 0 || answer <= 0 {
		return 0, false
	}
	for _, c := range PendingChallenges() {
		if c.UserID == userID && c.Answer == answer {
			return c.ChatID, true
		}
	}
	return 0, false
}

// MarkVerified atomically completes the global review session and queues
// unmute actions for every currently observed/pending managed group.  It
// returns the affected group IDs for captcha-card cleanup in the admin layer.
func MarkVerified(bot *tgbotapi.BotAPI, userID int64) []int64 {
	if bot == nil || userID == 0 {
		return nil
	}
	now := time.Now().Unix()
	stateMu.Lock()
	defer stateMu.Unlock()
	st := users[userID]
	if st == nil || (len(st.PendingGroups) == 0 && !verifiedLocked(st, now)) {
		return nil
	}
	groups := make(map[int64]struct{}, len(st.PendingGroups)+len(st.MemberGroups))
	for _, g := range st.PendingGroups {
		if g.ChatID != 0 {
			groups[g.ChatID] = struct{}{}
		}
	}
	for _, g := range st.MemberGroups {
		if g.ChatID != 0 {
			groups[g.ChatID] = struct{}{}
		}
	}
	st.PendingGroups = map[string]pendingGroup{}
	st.ReleasedGroups = map[string]int64{}
	st.VerifiedUntil = time.Now().Add(verificationTTL).Unix()
	st.LastSeen = now
	stateDirty = true
	// Remove any automatic bans queued before the callback.  Explicit admin
	// Ban/Kick commands use the direct Telegram API and remain an override.
	tgapi.DropBanTasksForUser(userID)
	ids := make([]int64, 0, len(groups))
	for cid := range groups {
		ids = append(ids, cid)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, cid := range ids {
		tgapi.EnqueueUnrestrict(bot, cid, userID, "captcha-synced")
	}
	if err := persistLocked(); err != nil {
		log.Printf("[入群审核] 验证通过状态保存失败: %v", err)
	}
	return ids
}

// AllowAutomaticBan is installed as the action-queue guard.  Manual admin
// commands use direct Telegram calls and are intentionally not routed here.
// The admission decision is group-scoped so a successfully appealed group can
// continue normal moderation while another pending group remains protected.
func AllowAutomaticBan(chatID, userID int64, source string) bool {
	pending := IsPending(userID)
	if chatID != 0 {
		pending = IsPendingForGroup(userID, chatID)
	}
	if !pending {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "admin", "manual", "admin_override":
		return true
	default:
		return false
	}
}

func pruneLocked(now int64) {
	cutoff := now - int64(staleUserAge/time.Second)
	for uid, st := range users {
		if st == nil {
			delete(users, uid)
			continue
		}
		if st.PendingGroups == nil {
			st.PendingGroups = map[string]pendingGroup{}
		}
		if st.MemberGroups == nil {
			st.MemberGroups = map[string]memberGroup{}
		}
		if st.VerifiedUntil <= now {
			st.VerifiedUntil = 0
		}
		for key, until := range st.ReleasedGroups {
			if until <= now {
				delete(st.ReleasedGroups, key)
			}
		}
		// R162：已完成且无待验证会话的 7 天以上成员缓存定期裁剪，防止 captcha_state.json 无界膨胀。
		if len(st.PendingGroups) == 0 && st.VerifiedUntil == 0 {
			for key, mg := range st.MemberGroups {
				if mg.UpdatedAt > 0 && mg.UpdatedAt < cutoff {
					delete(st.MemberGroups, key)
				}
			}
		}
		if len(st.PendingGroups) == 0 && len(st.MemberGroups) == 0 && len(st.ReleasedGroups) == 0 && st.LastSeen > 0 && st.LastSeen < cutoff {
			delete(users, uid)
		}
	}
	if len(users) <= maxUsers {
		return
	}
	// Never evict active pending sessions.  Prefer old completed records when
	// bounding the map under a burst of one-off joins.
	type candidate struct {
		uid int64
		ts  int64
	}
	var candidates []candidate
	for uid, st := range users {
		if st != nil && len(st.PendingGroups) == 0 {
			candidates = append(candidates, candidate{uid: uid, ts: st.LastSeen})
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ts < candidates[j].ts })
	for len(users) > maxUsers && len(candidates) > 0 {
		delete(users, candidates[0].uid)
		candidates = candidates[1:]
	}
}

// MarkVerifiedForTest 直接把用户标记为"已验证"（仅测试使用）。
// 与 MarkVerified 不同：不要求用户处于 pending/member 状态、不触发解禁动作，
// 便于测试夹具构造"已验证的老成员"。
func MarkVerifiedForTest(userID int64) {
	if userID == 0 {
		return
	}
	now := time.Now().Unix()
	stateMu.Lock()
	defer stateMu.Unlock()
	st := users[userID]
	if st == nil {
		st = &userState{}
		users[userID] = st
	}
	st.VerifiedUntil = time.Now().Add(verificationTTL).Unix()
	st.LastSeen = now
	stateDirty = true
}

// ResetForTest clears process state without affecting a production file.
func ResetForTest() {
	stateMu.Lock()
	users = map[int64]*userState{}
	stateLoaded = true
	stateDirty = false
	statePath = ""
	stateMu.Unlock()
}
