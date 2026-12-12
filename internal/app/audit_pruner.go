package app

import (
	"context"
	"log/slog"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/audit"
)

// auditPruneInterval is how often the audit log is pruned after the start.
const auditPruneInterval = 24 * time.Hour

// auditPruneTimeout bounds one prune pass so a stuck database cannot hold the
// loop (and shutdown) indefinitely.
const auditPruneTimeout = time.Minute

// auditPruner is the part of audit.Service the pruner uses.
type auditPruner interface {
	Prune(ctx context.Context, now time.Time, retentionDays int) (int64, error)
}

// retentionSource reads the current audit_retention_days setting.
type retentionSource interface {
	ResolveRuntime(ctx context.Context) (adminconfig.RuntimeSettings, error)
}

var (
	_ auditPruner     = (*audit.Service)(nil)
	_ retentionSource = (*adminconfig.Service)(nil)
)

// runAuditPruner prunes the audit log once at start and then every interval,
// each time with the retention setting as it is then. It returns when ctx is
// cancelled. A failed pass is logged and retried at the next tick: audit
// pruning is housekeeping and must never stop the bot.
func runAuditPruner(ctx context.Context, pruner auditPruner, retention retentionSource, interval time.Duration, logger *slog.Logger) {
	pruneAudit(ctx, auditPruneTimeout, pruner, retention, logger)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pruneAudit(ctx, auditPruneTimeout, pruner, retention, logger)
		}
	}
}

// pruneAudit runs one pass bounded by timeout. A failure is logged unless the
// loop's own context (parent) ended: that is a shutdown, but a pass that hit its
// own timeout is reported.
func pruneAudit(parent context.Context, timeout time.Duration, pruner auditPruner, retention retentionSource, logger *slog.Logger) {
	if parent.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	runtime, err := retention.ResolveRuntime(ctx)
	if err != nil {
		if parent.Err() == nil {
			logger.Error("cannot read the audit retention setting, skipping audit log pruning", "error", err)
		}

		return
	}
	removed, err := pruner.Prune(ctx, time.Now(), runtime.AuditRetentionDays)
	if err != nil {
		if parent.Err() == nil {
			logger.Error("audit log pruning failed", "error", err)
		}

		return
	}
	if removed > 0 {
		logger.Info("pruned old audit log records", "removed", removed, "retention_days", runtime.AuditRetentionDays)
	}
}
