package adminui

import (
	"context"

	"telegram-ollama-reply-bot/internal/audit"
	"telegram-ollama-reply-bot/internal/statistics"
)

// StatsPersister makes a statistics reset durable. It is the admin-side view
// of statistics.Persister: the acknowledgement depends on the persisted
// generation, not on this call performing the write.
type StatsPersister interface {
	EnsureDurable(ctx context.Context, dataset string, generation uint64) statistics.DurableOutcome
}

// WithStatsPersistence wires the persister used to acknowledge resets of the
// persistent statistics datasets. Without it resets stay in-memory notices.
func WithStatsPersistence(p StatsPersister) ControllerOption {
	return func(o *ControllerOptions) {
		o.StatsPersistence = p
	}
}

// resetNotice completes a reset notice with the durability outcome of the
// reset generation. A temporary write failure promises a retry; disabled
// persistence promises none.
func (c *Controller) resetNotice(ctx context.Context, dataset string, generation uint64, base string) (NoticeKind, string) {
	if c.opts.StatsPersistence == nil {
		return NoticeSuccess, base
	}

	out := c.opts.StatsPersistence.EnsureDurable(ctx, dataset, generation)
	switch {
	case out.Durable:
		return NoticeSuccess, base + " Reset saved."
	case out.State.Disabled():
		return NoticeWarning, base + " Applied in memory only: persistence for this dataset is disabled (" +
			persistenceReason(out.State) + "). The reset will not be saved. Previously stored data remains unchanged."
	default:
		return NoticeWarning, base + " Applied, but saving it failed; it will be retried. If the bot stops abruptly " +
			"before it is saved, the previous statistics come back."
	}
}

func persistenceReason(state statistics.PersistState) string {
	switch state {
	case statistics.PersistDisabledNewerFormat:
		return "the stored data uses a newer format"
	case statistics.PersistDisabledQuarantineFailed:
		return "the stored data was unreadable and could not be set aside"
	default:
		return string(state)
	}
}

// recordStatsReset reports a confirmed statistics reset to the audit log
// (#117). The dataset names match the web UI's, so both interfaces produce the
// same records. Best-effort: a failure never undoes the reset.
func (c *Controller) recordStatsReset(ctx context.Context, adminID int64, dataset string) {
	audit.RecordBestEffort(ctx, c.opts.Audit, c.opts.Logger, adminID, audit.Event{
		Action: audit.ActionStatsReset,
		Scope:  audit.ScopeGlobal,
		Target: dataset,
	})
}
