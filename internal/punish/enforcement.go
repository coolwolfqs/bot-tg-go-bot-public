package punish

import (
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

// syncBanFanout 跟踪"跨群封禁扇出"goroutine。R113：扇出此前是游离 goroutine，
// 调用方（尤其是黑盒测试）无法等待它完成，迟到的入队会落到下一个用例的队列与
// mock 上（R111 基线 internal/blackbox 偶发假失败的根因）。生产侧行为不变，
// 仅把扇出变成可等待的。
var syncBanFanout sync.WaitGroup

// goSyncBan 启动一次跨群封禁扇出，panic 在 goroutine 内恢复。
func goSyncBan(bot *tgbotapi.BotAPI, userID, sourceChatID int64, reason string, trace tgapi.ActionTrace) {
	syncBanFanout.Add(1)
	go func() {
		defer syncBanFanout.Done()
		defer common.RecoverGoroutine("syncBanFanout")
		SyncBanWithTrace(bot, userID, sourceChatID, reason, trace)
	}()
}

// WaitSyncBanFanout 等待当前在飞的跨群封禁扇出结束（最多 timeout；timeout<=0
// 表示不限时）。用于测试/收尾隔离，生产正常路径不调用。
func WaitSyncBanFanout(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		syncBanFanout.Wait()
		close(done)
	}()
	if timeout <= 0 {
		<-done
		return true
	}
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// AutomaticEnforcement is the narrow hand-off from the scoring/execution
// layer to the punishment domain.  The caller has already applied group
// policy gates (for example NoBan and admission pending) and selected a
// high-confidence automatic disposition.
type AutomaticEnforcement struct {
	ChatID     int64
	UserID     int64
	Category   string
	Reason     string
	Tag        string
	CrossGroup bool
	Trace      tgapi.ActionTrace
}

// EnforceAutomatic performs the existing automatic high-confidence action:
// restrict in the source group, record the appeal cooldown, then optionally
// fan out an actual ban to eligible managed groups.  It contains no scoring or
// rule evaluation, so every caller shares one enforcement semantic.
func EnforceAutomatic(bot *tgbotapi.BotAPI, request AutomaticEnforcement) {
	if request.ChatID == 0 || request.UserID == 0 {
		return
	}
	tag := strings.TrimSpace(request.Tag)
	if tag == "" {
		tag = "automatic"
	}
	tgapi.EnqueueRestrictWithTrace(bot, request.ChatID, request.UserID, tag, request.Trace)
	RecordBan(request.UserID)
	if request.CrossGroup && (request.Category == "ad" || request.Category == "porn") {
		goSyncBan(bot, request.UserID, request.ChatID, request.Reason, request.Trace)
	}
}

// HoldForReview applies the temporary restriction used while community review
// is open.  It intentionally does not record an automatic-ban cooldown or
// fan out to other groups.
func HoldForReview(bot *tgbotapi.BotAPI, chatID, userID int64, tag string) {
	HoldForReviewWithTrace(bot, chatID, userID, tag, tgapi.ActionTrace{})
}

func HoldForReviewWithTrace(bot *tgbotapi.BotAPI, chatID, userID int64, tag string, trace tgapi.ActionTrace) {
	if chatID == 0 || userID == 0 {
		return
	}
	if strings.TrimSpace(tag) == "" {
		tag = "review"
	}
	tgapi.EnqueueRestrictWithTrace(bot, chatID, userID, tag, trace)
}

// HoldUntil extends a temporary review restriction without turning it into an
// automatic ban.  The moderation vote lifecycle remains the owner of timeout
// policy and state; punishment owns only the Telegram side effect.
func HoldUntil(bot *tgbotapi.BotAPI, chatID, userID, untilUnix int64, tag string) {
	HoldUntilWithTrace(bot, chatID, userID, untilUnix, tag, tgapi.ActionTrace{})
}

func HoldUntilWithTrace(bot *tgbotapi.BotAPI, chatID, userID, untilUnix int64, tag string, trace tgapi.ActionTrace) {
	if chatID == 0 || userID == 0 {
		return
	}
	if strings.TrimSpace(tag) == "" {
		tag = "review_timeout"
	}
	tgapi.EnqueueRestrictUntilWithTrace(bot, chatID, userID, untilUnix, tag, trace)
}

// VoteEnforcementResult reports whether a human spam verdict was converted to
// an admission hold.  A pending entry review is a safety gate, not a score, so
// it must suppress permanent bans even after a vote resolves.
type VoteEnforcementResult struct {
	Pending bool
	// CrossGroupSuppressed reports that the verdict was enforced in the source
	// group only (R114 §1 guardrail). Callers log it for operator tracing.
	CrossGroupSuppressed bool
}

// EnforceVoteSpam executes a human community/admin spam verdict.  Human
// verdicts intentionally bypass automatic risk scoring, but share the same
// punishment owner, cooldown bookkeeping, cross-group propagation, and
// admission gate as automatic enforcement.
func EnforceVoteSpam(bot *tgbotapi.BotAPI, chatID, userID int64, reason string) VoteEnforcementResult {
	return EnforceVoteSpamWithTrace(bot, chatID, userID, reason, tgapi.ActionTrace{})
}

// VoteEnforcementOptions carries the caller's cross-group decision. The vote
// path (R114 §1) computes it from the admin-confirmation / hard-evidence
// guardrail; other embedders keep the historical fan-out via CrossGroup=true.
type VoteEnforcementOptions struct {
	CrossGroup bool
}

// EnforceVoteSpamWithOptions is EnforceVoteSpamWithTrace plus an explicit
// cross-group decision. CrossGroup=false still bans in the source group and
// records the appeal cooldown; it only suppresses the cross-group fan-out.
func EnforceVoteSpamWithOptions(bot *tgbotapi.BotAPI, chatID, userID int64, reason string, trace tgapi.ActionTrace, options VoteEnforcementOptions) VoteEnforcementResult {
	return enforceVoteSpam(bot, chatID, userID, reason, trace, options.CrossGroup)
}

func EnforceVoteSpamWithTrace(bot *tgbotapi.BotAPI, chatID, userID int64, reason string, trace tgapi.ActionTrace) VoteEnforcementResult {
	return enforceVoteSpam(bot, chatID, userID, reason, trace, true)
}

func enforceVoteSpam(bot *tgbotapi.BotAPI, chatID, userID int64, reason string, trace tgapi.ActionTrace, crossGroup bool) VoteEnforcementResult {
	if chatID == 0 || userID == 0 {
		return VoteEnforcementResult{}
	}
	policy := currentAdmissionPolicy()
	pending := false
	if policy.IsPendingForGroup != nil {
		pending = policy.IsPendingForGroup(userID, chatID)
	} else if policy.IsPending != nil {
		// Compatibility for embedders that installed the pre-R89 global-only
		// policy.  The full bot supplies the group-aware gate below.
		pending = policy.IsPending(userID)
	}
	if pending {
		if policy.QueuePendingMute != nil {
			policy.QueuePendingMute(bot, userID, chatID, "captcha-pending-vote")
		}
		return VoteEnforcementResult{Pending: true}
	}
	tgapi.EnqueueBanWithTrace(bot, chatID, userID, "vote", trace)
	RecordBan(userID)
	if crossGroup {
		goSyncBan(bot, userID, chatID, reason, trace)
	}
	return VoteEnforcementResult{CrossGroupSuppressed: !crossGroup}
}

// MuteUser 是审核域执行临时禁言的统一门面（架构约束：moderation 不得直接
// 调用 tgapi 限权 API，必须经 punish）。当前用于「导航累计警告≥阈值」禁言。
func MuteUser(bot *tgbotapi.BotAPI, chatID, userID int64) {
	_ = tgapi.RestrictUser(bot, chatID, userID, tgapi.MutePermissions())
}
