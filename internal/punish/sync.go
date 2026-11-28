package punish

import (
	"log"
	"sync"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

// AdmissionPolicy is injected by the composition root so the punishment
// domain can honor a global entry-review gate without importing the admission
// implementation or owning its state.
type AdmissionPolicy struct {
	IsPending         func(userID int64) bool
	IsPendingForGroup func(userID, chatID int64) bool
	QueuePendingMute  func(bot *tgbotapi.BotAPI, userID, chatID int64, source string) bool
}

var (
	admissionMu     sync.RWMutex
	admissionPolicy AdmissionPolicy
)

// SetAdmissionPolicy wires the optional cross-domain review policy. A nil or
// empty policy preserves the historical punishment behavior for embedders and
// unit tests that do not install the full bot composition root.
func SetAdmissionPolicy(policy AdmissionPolicy) {
	admissionMu.Lock()
	admissionPolicy = policy
	admissionMu.Unlock()
}

func currentAdmissionPolicy() AdmissionPolicy {
	admissionMu.RLock()
	policy := admissionPolicy
	admissionMu.RUnlock()
	return policy
}

// ── 跨群同步封禁（R38：处罚域能力，供审核链与管理员命令共用） ──
//
// 单一数据源：本包唯一实现，moderation（自动封禁）与 admin（/ban /kick 手动封禁）
// 都调用此处，避免跨包重复实现。仅依赖 common（托管群配置）+ tgapi（传输层）。

// SyncBan 在除 sourceChatID 之外的所有管理群中同步封禁用户
// 08-09 黑盒评估修正：sourceChatID 非托管群（机器人在未托管群被加）时不传播——
// 未托管群的垃圾判定不应用来跨群封禁托管群成员（防污染；未托管群仍本地处置）。
func SyncBan(bot *tgbotapi.BotAPI, targetUserID int64, sourceChatID int64, reason string) {
	SyncBanWithTrace(bot, targetUserID, sourceChatID, reason, tgapi.ActionTrace{})
}

// SyncBanWithTrace preserves decision provenance across each per-group ban
// action. Legacy SyncBan callers retain their previous behavior with empty
// metadata.
func SyncBanWithTrace(bot *tgbotapi.BotAPI, targetUserID int64, sourceChatID int64, reason string, trace tgapi.ActionTrace) {
	defer common.RecoverGoroutine("SyncBan")

	if !common.IsManagedGroup(sourceChatID) {
		log.Printf("[同步封禁] 源群 %d 非托管群，不同步（仅本地处置）", sourceChatID)
		return
	}

	groups := common.GetManagedGroupIDs()
	if len(groups) == 0 {
		log.Println("[同步封禁] 无管理群配置")
		return
	}

	result := struct {
		Queued  []int64
		Skipped []int64
	}{}
	policy := currentAdmissionPolicy()
	pending := policy.IsPending != nil && policy.IsPending(targetUserID)

	for _, cid := range groups {
		if cid == sourceChatID {
			result.Skipped = append(result.Skipped, cid)
			continue
		}
		// 入群审核是全局门禁：审核期间跨群只保持禁言，不得把
		// 其他群的自动处罚升级为永久封禁。管理员手动封禁仍走直达 API。
		if pending {
			if policy.QueuePendingMute != nil && policy.QueuePendingMute(bot, targetUserID, cid, "captcha-pending-cross-group") {
				result.Queued = append(result.Queued, cid)
			} else {
				result.Skipped = append(result.Skipped, cid)
			}
			continue
		}
		// 跳过不封禁群（中国 China：不向其同步封禁）
		if common.IsNoBanGroup(cid) {
			result.Skipped = append(result.Skipped, cid)
			continue
		}

		// 每个目标群形成独立持久化动作，网络 EOF/超时会按群重试；
		// 同步流程本身不再串行等待 Telegram。先记入自动封禁台账，
		// 让申诉成功后可以准确回收这次跨群传播。
		tgapi.EnqueueBanWithTrace(bot, cid, targetUserID, "cross_group_sync", trace)
		result.Queued = append(result.Queued, cid)
	}

	// R132：一次同步只登记一次台账、只安排一次落盘（旧实现每群一次全量 marshal）。
	if len(result.Queued) > 0 {
		RecordAutomaticBansBatch(result.Queued, targetUserID, sourceChatID, reason)
	}

	actionName := "封禁"
	if pending {
		actionName = "禁言"
	}
	log.Printf(
		"[跨群同步%s] 用户 %d: 已入队%d个 / 跳过%d个（执行结果由动作队列记录）",
		actionName, targetUserID, len(result.Queued), len(result.Skipped),
	)

	// R131（用户要求）：跨群同步**不再在被同步的群里发通知**——那些群只是被动执行
	// 封禁/禁言，发通知会刷屏且打扰无关群成员。处理群（sourceChatID）本就已有通知：
	//   · 审核链路：处罚通知（buildModerationNotice，含原因与处置结果）
	//   · 管理员命令：/ban 的 "✅ 已被封禁" 回执
	// 因此这里不再发送任何群通知，只保留上面的服务端日志用于排查。
}
