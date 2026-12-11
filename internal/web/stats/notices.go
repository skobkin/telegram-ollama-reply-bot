package stats

import (
	"strings"

	"telegram-ollama-reply-bot/internal/statistics"
)

// SnapshotNotices are the warnings that belong to a whole selection: totals
// that overflow folding makes inexact, a selection that matches nothing
// tracked, overflow buckets in the data, and persistence trouble. They are
// the same facts the Telegram screen and the JSON export disclose.
func SnapshotNotices(snap statistics.InteractionSnapshot) []string {
	var notes []string

	if !snap.FilteredTotalsExact {
		notes = append(notes, "Filtered totals may be incomplete: overflow folding is active, and observations folded into overflow buckets cannot be attributed to a chat, profile or model.")
	}

	if snap.UntrackedSelection != "" {
		notes = append(notes, strings.ToUpper(snap.UntrackedSelection[:1])+snap.UntrackedSelection[1:]+".")
	}

	if overflowPresent(snap) {
		notes = append(notes, "Some observations were folded into overflow buckets (more chats, profiles or models than the collector tracks, or an identifier over the size bound). Per-chat, per-profile and per-model numbers are incomplete; overflow rows are marked.")
	}

	switch snap.Persistence.State {
	case statistics.PersistWriteFailing:
		notes = append(notes, "Saving statistics is failing; recent data is held in memory and retried.")
	case statistics.PersistDisabledNewerFormat:
		notes = append(notes, "Persistence is disabled (the stored data uses a newer format); statistics are memory-only.")
	case statistics.PersistDisabledQuarantineFailed:
		notes = append(notes, "Persistence is disabled (the stored data was unreadable and could not be set aside); statistics are memory-only.")
	case statistics.PersistEnabled, statistics.PersistNotConfigured:
	}

	return notes
}

func overflowPresent(snap statistics.InteractionSnapshot) bool {
	for _, b := range snap.Decision.Buckets {
		if b.ChatOverflow || b.ProfileOverflow || b.DecisionModelOverflow {
			return true
		}
	}

	for _, b := range snap.Execution.Buckets {
		if b.ChatOverflow || b.ProfileOverflow || b.DecisionModelOverflow || b.GenerationModelOverflow {
			return true
		}
	}

	return false
}

// HasData reports whether a snapshot holds any interaction observation. A
// narrowed selection without data must not claim the dataset is empty.
func HasData(snap statistics.InteractionSnapshot) bool {
	d, e := snap.Decision.Totals, snap.Execution.Totals

	return d.Outcomes.Sum() > 0 || d.EvaluatedAttempts > 0 || e.DispatchedReact+e.DispatchedReply > 0 ||
		(snap.Preflight != nil && snap.Preflight.Totals.Sum() > 0) ||
		(snap.Submission != nil && snap.Submission.Submitted > 0)
}

// emptyMessage explains a selection without observations.
func emptyMessage(q Query) string {
	if q.Narrowed() {
		return "No observations match this selection. Observations may exist outside it, or may have been folded into overflow buckets."
	}

	return "No interaction observations in this period yet. Proactive participation is recorded only for chats whose profile is not Non-interactive."
}
