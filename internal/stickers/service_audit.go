package stickers

import (
	"context"
	"fmt"
	"slices"

	"telegram-ollama-reply-bot/internal/audit"
)

// SetAuditRecorder installs the recorder the catalog writes (Import,
// SetEnabled, RemoveSet) report to (#250); nil turns auditing off. It is set
// once at wiring time. A write is recorded only when it changed the catalog,
// after the commit and publish and still under the operation lock, so records
// follow commit order. Recording is best-effort: a failure is logged and never
// undoes or fails the write. The interface comes from the context
// (audit.WithSource). Events carry the set name and counts, never file IDs,
// emoji or annotations.
func (s *Service) SetAuditRecorder(recorder audit.Recorder) {
	s.auditor = recorder
}

// recordAudit reports one change of a set. It runs under the operation lock.
func (s *Service) recordAudit(ctx context.Context, actorID int64, action, set, detail string) {
	audit.RecordBestEffort(ctx, s.auditor, s.logger, actorID, audit.Event{
		Action: action,
		Scope:  audit.ScopeGlobal,
		Target: set,
		Detail: detail,
	})
}

func importDetail(r Report) string {
	return fmt.Sprintf("added: %d, updated: %d, reset: %d, forgotten: %d, no longer in Telegram: %d",
		r.Added, r.Updated, r.Reset, r.Forgotten, r.NowUnavailable)
}

// importChanged reports whether committing plan over before changes the
// catalog: a new set, or an entry added, forgotten or changed in its
// annotations, enabled flag or availability. Refreshed file IDs, positions and
// sync times do not count.
func importChanged(before State, plan *ImportPlan) bool {
	if _, ok := before.Set(plan.Set.Name); !ok || len(plan.Forgotten) > 0 {
		return true
	}
	saved := map[string]Entry{}
	for _, e := range before.EntriesOf(plan.Set.Name) {
		saved[e.FileUniqueID] = e
	}

	return slices.ContainsFunc(plan.SetEntries, func(e Entry) bool {
		old, ok := saved[e.FileUniqueID]

		return !ok || old.SemanticID != e.SemanticID || old.Description != e.Description ||
			!slices.Equal(old.Tags, e.Tags) || old.Enabled != e.Enabled || old.Available != e.Available
	})
}
