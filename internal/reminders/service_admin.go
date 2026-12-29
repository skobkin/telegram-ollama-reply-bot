package reminders

import (
	"context"
	"slices"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/audit"
)

// ActionResult reports what an admin action did. A no-op (already paused,
// already active, already removed) wrote nothing and has Changed false.
type ActionResult struct {
	// Reminder is the item as it is after the action. A no-op on a removed or
	// completed item shows StateDone.
	Reminder Reminder
	// Changed reports whether the action changed the stored item.
	Changed bool
	// DeliversNow is set by Resume when the item was an overdue one-shot: the
	// scheduler delivers it at once instead of skipping it.
	DeliversNow bool
}

// ListAll returns the reminders of every chat that match filter, ordered by due
// time. Paused items are included; removed and completed ones only when the
// filter asks for StateDone.
func (s *Service) ListAll(ctx context.Context, filter ListFilter) ([]Reminder, error) {
	result, err := s.store.ListReminders(ctx, filter)
	if err != nil {
		return nil, err
	}

	slices.SortFunc(result, func(a, b Reminder) int {
		if cmp := a.NextDueAt.Compare(b.NextDueAt); cmp != 0 {
			return cmp
		}

		return strings.Compare(a.ID, b.ID)
	})

	return result, nil
}

// AdminGet returns a reminder of any chat and any state, so an admin page can
// tell a removed item (StateDone) from an unknown one (ErrReminderNotFound).
func (s *Service) AdminGet(ctx context.Context, reminderID string) (Reminder, error) {
	return s.storedReminder(ctx, reminderID)
}

// SetAuditRecorder installs the recorder the admin actions (AdminRemove, Pause,
// Resume) report to (#117); nil turns auditing off. It is set once at wiring
// time. An action is recorded only when it changed the item, after the store
// write succeeded and still under the write lock, so records follow commit
// order. Recording is best-effort: a failure is logged (action and reason
// only) and never undoes or fails the action. The interface comes from the
// context (audit.WithSource). Events carry the item ID and its chat, never the
// reminder text.
func (s *Service) SetAuditRecorder(recorder audit.Recorder) {
	s.auditor = recorder
}

// recordAudit reports one changed item. It runs under the write lock.
func (s *Service) recordAudit(ctx context.Context, actorID int64, action string, item Reminder) {
	audit.RecordBestEffort(ctx, s.auditor, s.logger, actorID, audit.Event{
		Action: action,
		Scope:  audit.ScopeChat,
		ChatID: item.Scope.ChatID,
		Target: item.ID,
	})
}

// AdminRemove removes a reminder of any chat. The admin who acts is passed for
// the audit trail and is deliberately not logged here.
func (s *Service) AdminRemove(ctx context.Context, reminderID string, actorID int64) (ActionResult, error) {
	if err := s.lockWrite(ctx); err != nil {
		return ActionResult{}, err
	}
	defer s.unlockWrite()

	stored, err := s.storedReminder(ctx, reminderID)
	if err != nil {
		return ActionResult{}, err
	}
	if !stored.State.Live() {
		// A one-shot task whose run is in flight is done already (its
		// occurrence was consumed at dispatch); removing it only has to keep
		// a failed or interrupted run from reopening it.
		if stored.Kind.OrDefault() == KindTask && s.markRemovedWhileRunning(reminderID) {
			s.recordAudit(ctx, actorID, audit.ActionScheduleRemove, stored)

			return ActionResult{Reminder: stored, Changed: true}, nil
		}

		return ActionResult{Reminder: stored}, nil
	}
	if err := s.store.CancelReminder(ctx, reminderID); err != nil {
		return ActionResult{}, err
	}

	s.mu.Lock()
	delete(s.reminders, reminderID)
	delete(s.nextAttempt, reminderID)
	delete(s.rejected, reminderID)
	s.mu.Unlock()
	s.signalWake()

	stored.State = StateDone
	s.recordAudit(ctx, actorID, audit.ActionScheduleRemove, stored)

	return ActionResult{Reminder: stored, Changed: true}, nil
}

// Pause stops an active reminder from being delivered or advanced until it is
// resumed. The due time is kept. Pausing a paused or removed item is a no-op,
// except that pausing a task the scheduler paused after repeated failures makes
// the pause the admin's own: the mark is cleared, so a later successful run
// does not resume it.
func (s *Service) Pause(ctx context.Context, reminderID string, actorID int64) (ActionResult, error) {
	if err := s.lockWrite(ctx); err != nil {
		return ActionResult{}, err
	}
	defer s.unlockWrite()

	stored, err := s.storedReminder(ctx, reminderID)
	if err != nil {
		return ActionResult{}, err
	}
	failurePause := stored.State == StatePaused && stored.PausedByFailures
	if stored.State != StateActive && !failurePause {
		return ActionResult{Reminder: stored}, nil
	}
	if err := s.store.SetReminderState(ctx, reminderID, StatePaused, stored.NextDueAt); err != nil {
		return ActionResult{}, err
	}

	stored.State = StatePaused
	stored.PausedByFailures = false
	s.mu.Lock()
	s.reminders[reminderID] = stored
	delete(s.nextAttempt, reminderID)
	s.mu.Unlock()
	s.signalWake()
	s.recordAudit(ctx, actorID, audit.ActionSchedulePause, stored)

	return ActionResult{Reminder: stored, Changed: true}, nil
}

// Resume makes a paused reminder deliverable again. A recurring one moves to
// its next occurrence after now, so the occurrences missed while it was paused
// are skipped, not delivered; an overdue one-shot keeps its due time and is
// delivered at once (DeliversNow). Resuming an active or removed item is a
// no-op.
func (s *Service) Resume(ctx context.Context, reminderID string, actorID int64, now time.Time) (ActionResult, error) {
	if err := s.lockWrite(ctx); err != nil {
		return ActionResult{}, err
	}
	defer s.unlockWrite()

	stored, err := s.storedReminder(ctx, reminderID)
	if err != nil {
		return ActionResult{}, err
	}
	if stored.State != StatePaused {
		return ActionResult{Reminder: stored}, nil
	}

	if now.IsZero() {
		now = s.now()
	}
	nextDue, err := resumeDue(stored, now)
	if err != nil {
		return ActionResult{}, err
	}
	if err := s.store.SetReminderState(ctx, reminderID, StateActive, nextDue); err != nil {
		return ActionResult{}, err
	}

	stored.State = StateActive
	stored.PausedByFailures = false
	stored.NextDueAt = nextDue
	s.mu.Lock()
	s.reminders[reminderID] = stored
	delete(s.nextAttempt, reminderID)
	s.mu.Unlock()
	s.signalWake()
	s.recordAudit(ctx, actorID, audit.ActionScheduleResume, stored)

	return ActionResult{
		Reminder:    stored,
		Changed:     true,
		DeliversNow: stored.Schedule.Type == ScheduleTypeOneShot && !nextDue.After(now),
	}, nil
}

// storedReminder reads a reminder of any state, reporting ErrReminderNotFound
// for an unknown ID. Callers that go on to change the item hold the write lock;
// AdminGet reads without it.
func (s *Service) storedReminder(ctx context.Context, reminderID string) (Reminder, error) {
	reminder, ok, err := s.store.GetReminder(ctx, reminderID)
	if err != nil {
		return Reminder{}, err
	}
	if !ok {
		return Reminder{}, ErrReminderNotFound
	}

	return reminder, nil
}
