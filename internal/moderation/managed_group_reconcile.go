package moderation

import (
	"context"
	"errors"
	"log"
	"time"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/whitelist"
)

// A managed-group publication is the authority for derived administrator
// state. The retry is deliberately local-only: it reads small in-memory maps
// and never adds Telegram API traffic to a configuration change.
const managedGroupDerivedStateRetryInterval = time.Minute

// ReconcileManagedGroupDerivedState removes state that is derived from a group
// no longer present in the authoritative managed_groups snapshot. It does not
// touch common's independent group_state resource or manual whitelist sources.
//
// Both operations are idempotent. Cache/whitelist stores retain a dirty marker
// after a failed atomic write, so a later reconciliation repairs disk state
// even when the in-memory pruning itself has already completed.
func ReconcileManagedGroupDerivedState() error {
	cfg := common.GetConfig()
	if cfg == nil {
		return errors.New("托管群配置尚未初始化")
	}
	keep := make(map[int64]struct{}, len(cfg.ManagedGroups))
	for _, group := range cfg.ManagedGroups {
		keep[group.ID] = struct{}{}
	}

	return errors.Join(
		adminCacheInst.pruneGroups(keep),
		whitelist.PruneAdminGroups(keep),
	)
}

// StartManagedGroupDerivedStateReconcilerContext bridges common's published
// configuration snapshot to moderation/whitelist-owned derived state. A
// startup pass covers a crash between config publication and notification; the
// periodic pass compensates transient persistence failures without coupling
// common back to either owner.
func StartManagedGroupDerivedStateReconcilerContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}

	trigger := make(chan struct{}, 1)
	unsubscribe := common.SubscribeManagedGroupChanges(func(*common.Config) {
		select {
		case trigger <- struct{}{}:
		default:
			// One queued pass always reconciles the latest authoritative snapshot.
		}
	})

	go func() {
		defer unsubscribe()
		defer func() {
			if recovered := recover(); recovered != nil {
				log.Printf("[托管群收敛] 后台循环 panic 已恢复: %v", recovered)
			}
		}()
		reconcile := func(reason string) {
			if err := ReconcileManagedGroupDerivedState(); err != nil {
				log.Printf("[托管群收敛] %s失败，保留补偿重试: %v", reason, err)
			}
		}

		reconcile("启动")
		ticker := time.NewTicker(managedGroupDerivedStateRetryInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-trigger:
				reconcile("配置变更后")
			case <-ticker.C:
				reconcile("定时补偿")
			}
		}
	}()
}
