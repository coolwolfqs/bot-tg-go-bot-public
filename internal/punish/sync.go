package punish

import (
	"fmt"
	"log"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/tgapi"
)

// ── 跨群同步封禁（R38：处罚域能力，供审核链与管理员命令共用） ──
//
// 单一数据源：本包唯一实现，moderation（自动封禁）与 admin（/ban /kick 手动封禁）
// 都调用此处，避免跨包重复实现。仅依赖 common（托管群配置）+ tgapi（传输层）。

// SyncBan 在除 sourceChatID 之外的所有管理群中同步封禁用户
// 08-09 黑盒评估修正：sourceChatID 非托管群（机器人在未托管群被加）时不传播——
// 未托管群的垃圾判定不应用来跨群封禁托管群成员（防污染；未托管群仍本地处置）。
func SyncBan(bot *tgbotapi.BotAPI, targetUserID int64, sourceChatID int64, reason string) {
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

	for _, cid := range groups {
		if cid == sourceChatID {
			result.Skipped = append(result.Skipped, cid)
			continue
		}
		// 跳过不封禁群（中国 China：不向其同步封禁）
		if common.NoBanGroups[cid] {
			result.Skipped = append(result.Skipped, cid)
			continue
		}

		// 每个目标群形成独立持久化动作，网络 EOF/超时会按群重试；
		// 同步流程本身不再串行等待 Telegram。
		tgapi.EnqueueBan(bot, cid, targetUserID, "cross_group_sync")
		result.Queued = append(result.Queued, cid)
	}

	log.Printf(
		"[跨群同步封禁] 用户 %d: 已入队%d个 / 跳过%d个（执行结果由动作队列记录）",
		targetUserID, len(result.Queued), len(result.Skipped),
	)

	// 在目标群发送通知
	if len(result.Queued) > 0 {
		// 获取源群名称
		sourceName := common.GetGroupName(sourceChatID)
		if sourceName == "未知群组" {
			sourceName = fmt.Sprintf("%d", sourceChatID)
		}

		notifyTxt := fmt.Sprintf(
			"🔄 **跨群同步封禁**\n\n"+
				"用户 %d 在 **%s** 发送违规内容（%s）\n"+
				"已在 %d 个关联群中同步封禁。",
			targetUserID, sourceName, reason, len(result.Queued),
		)

		for _, cid := range result.Queued {
			tgapi.EnqueueText(bot, cid, notifyTxt, "Markdown", common.DeleteDelay, tgapi.DeleteReasonBotMessage)
		}
	}
}
