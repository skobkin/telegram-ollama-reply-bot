package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"telegram-ollama-reply-bot/internal/reminders"
)

// reminderColumns is the select list scanReminders reads. state is the source
// of truth; is_active is only the downgrade mirror (see isActiveMirror) and is
// never read.
const reminderColumns = `id, chat_id, topic_id, creator_user_id, text, schedule_type, timezone, next_due_at, last_delivered_at,
       interval_value, weekday_mask, day_of_month, time_of_day_minutes, state, created_at, updated_at,
       kind, title, prompt, last_run_at, consecutive_failures, delivered_count, silent_count, failed_count,
       skipped_access_count, skipped_disabled_count, last_outcome, last_outcome_at, paused_by_failures`

// isActiveMirror is the legacy is_active value for an item: 1 only for an
// active reminder, so an older binary (which selects WHERE is_active = 1)
// never delivers a paused one and never loads a scheduled task, whose prompt it
// would otherwise post as a message (D20c). The migration's reminders_legacy_done
// trigger leaves task rows alone for the same reason: they are never 1.
func isActiveMirror(kind reminders.Kind, state reminders.State) int {
	return boolToSQLite(kind.OrDefault() == reminders.KindReminder && state == reminders.StateActive)
}

// isActiveMirrorSQL is isActiveMirror for statements that change the state of
// rows whose kind is read from the row: its placeholder is the new state.
const isActiveMirrorSQL = `CASE WHEN kind = 'reminder' AND ? = 'active' THEN 1 ELSE 0 END`

func (s *Store) CreateReminder(ctx context.Context, reminder reminders.Reminder) error {
	if !reminder.State.Valid() {
		return fmt.Errorf("create reminder: invalid state %q", reminder.State)
	}
	if !reminder.Kind.Valid() {
		return fmt.Errorf("create reminder: invalid kind %q", reminder.Kind)
	}
	kind := reminder.Kind.OrDefault()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO reminders(
  id, chat_id, topic_id, creator_user_id, text, schedule_type, timezone, next_due_at, last_delivered_at,
  interval_value, weekday_mask, day_of_month, time_of_day_minutes, state, is_active, created_at, updated_at,
  kind, title, prompt, last_run_at, consecutive_failures, delivered_count, silent_count, failed_count,
  skipped_access_count, skipped_disabled_count, last_outcome, last_outcome_at, paused_by_failures
)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`,
		reminder.ID,
		reminder.Scope.ChatID,
		reminder.Scope.TopicID,
		reminder.CreatorUserID,
		reminder.Text,
		string(reminder.Schedule.Type),
		reminder.Schedule.Timezone,
		formatSQLiteTime(reminder.NextDueAt),
		formatSQLiteTime(reminder.LastDeliveredAt),
		reminder.Schedule.IntervalValue,
		int(reminder.Schedule.WeekdayMask),
		reminder.Schedule.DayOfMonth,
		reminder.Schedule.TimeOfDayMinutes,
		string(reminder.State),
		isActiveMirror(kind, reminder.State),
		formatSQLiteTime(reminder.CreatedAt),
		formatSQLiteTime(reminder.UpdatedAt),
		string(kind),
		reminder.Title,
		reminder.Prompt,
		nullableSQLiteTime(reminder.LastRunAt),
		reminder.ConsecutiveFailures,
		reminder.Counters.Delivered,
		reminder.Counters.Silent,
		reminder.Counters.Failed,
		reminder.Counters.SkippedAccess,
		reminder.Counters.SkippedDisabled,
		string(reminder.LastOutcome),
		nullableSQLiteTime(reminder.LastOutcomeAt),
		boolToSQLite(reminder.PausedByFailures),
	)
	if err != nil {
		return fmt.Errorf("create reminder: %w", err)
	}

	return nil
}

// ListReminders returns the reminders matching the filter, ordered by due time.
// An empty state list selects the live states (active and paused).
func (s *Store) ListReminders(ctx context.Context, filter reminders.ListFilter) ([]reminders.Reminder, error) {
	states := make([]string, 0, len(filter.StatesOrLive()))
	for _, state := range filter.StatesOrLive() {
		states = append(states, string(state))
	}
	statesJSON, err := json.Marshal(states)
	if err != nil {
		return nil, fmt.Errorf("list reminders: encode states: %w", err)
	}

	rows, err := s.db.QueryContext(ctx, `
SELECT `+reminderColumns+`
FROM reminders
WHERE state IN (SELECT value FROM json_each(?)) AND (? = 0 OR chat_id = ?)
ORDER BY next_due_at ASC, id ASC
`, string(statesJSON), filter.ChatID, filter.ChatID)
	if err != nil {
		return nil, fmt.Errorf("list reminders: %w", err)
	}
	defer func() { _ = rows.Close() }()

	return scanReminders(rows)
}

func (s *Store) GetReminder(ctx context.Context, reminderID string) (reminders.Reminder, bool, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT `+reminderColumns+`
FROM reminders
WHERE id = ?
`, reminderID)
	if err != nil {
		return reminders.Reminder{}, false, fmt.Errorf("get reminder: %w", err)
	}
	defer func() { _ = rows.Close() }()

	items, err := scanReminders(rows)
	if err != nil {
		return reminders.Reminder{}, false, err
	}
	if len(items) == 0 {
		return reminders.Reminder{}, false, nil
	}

	return items[0], true, nil
}

// UpdateReminderDelivery records a delivery. It never touches a done row: a
// reminder cancelled or removed while its delivery was in flight stays done
// instead of being moved back to active by the delivery's late write. A done
// or missing row matches nothing and is not an error.
func (s *Store) UpdateReminderDelivery(ctx context.Context, reminderID string, deliveredAt time.Time, nextDueAt time.Time, state reminders.State) error {
	if !state.Valid() {
		return fmt.Errorf("update reminder delivery: invalid state %q", state)
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE reminders
SET last_delivered_at = ?, next_due_at = ?, state = ?, is_active = `+isActiveMirrorSQL+`, updated_at = CURRENT_TIMESTAMP
WHERE id = ? AND state <> 'done'
`, formatSQLiteTime(deliveredAt), formatSQLiteTime(nextDueAt), string(state), string(state), reminderID)
	if err != nil {
		return fmt.Errorf("update reminder delivery: %w", err)
	}

	return nil
}

func (s *Store) CancelReminder(ctx context.Context, reminderID string) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE reminders
SET state = 'done', is_active = 0, updated_at = CURRENT_TIMESTAMP
WHERE id = ?
`, reminderID)
	if err != nil {
		return fmt.Errorf("cancel reminder: %w", err)
	}

	return nil
}

// SetReminderState moves a live reminder between the live states and sets its
// due time in one statement, with the is_active mirror in step (1 only for an
// active reminder, never for a task). A missing or done reminder matches no row
// and is reported as reminders.ErrReminderNotFound, so this can never revive a
// removed one. Every call clears the paused_by_failures marker: a task is only
// "paused by failures" through PauseTaskForFailures, and any other change of
// state (an admin's pause or resume, a resume after a successful run) takes the
// task out of that condition.
func (s *Store) SetReminderState(ctx context.Context, reminderID string, state reminders.State, nextDueAt time.Time) error {
	if !state.Live() {
		return fmt.Errorf("set reminder state: %q is not a live state", state)
	}

	return s.setReminderState(ctx, reminderID, state, nextDueAt, false)
}

// PauseTaskForFailures pauses an item and marks it as paused by failures in the
// same statement, keeping the due time and the is_active mirror in step (0 for
// a paused item). Like SetReminderState it never revives a done item.
func (s *Store) PauseTaskForFailures(ctx context.Context, reminderID string, nextDueAt time.Time) error {
	return s.setReminderState(ctx, reminderID, reminders.StatePaused, nextDueAt, true)
}

func (s *Store) setReminderState(ctx context.Context, reminderID string, state reminders.State, nextDueAt time.Time, pausedByFailures bool) error {
	result, err := s.db.ExecContext(ctx, `
UPDATE reminders
SET state = ?, is_active = `+isActiveMirrorSQL+`, next_due_at = ?, paused_by_failures = ?, updated_at = CURRENT_TIMESTAMP
WHERE id = ? AND state IN ('active', 'paused', 'failed')
`, string(state), string(state), formatSQLiteTime(nextDueAt), boolToSQLite(pausedByFailures), reminderID)
	if err != nil {
		return fmt.Errorf("set reminder state: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("set reminder state: rows affected: %w", err)
	}
	if affected == 0 {
		return reminders.ErrReminderNotFound
	}

	return nil
}

// ReopenOneShotTask moves a finished (done) one-shot scheduled task back to
// failed or active and returns the row. It is the only way out of done, and it
// is deliberately narrow: only kind task with a one-shot schedule and state
// done matches, so a removed reminder or a removed recurring task can never be
// revived. The due time is kept (the occurrence that ran), and is_active stays
// 0, as it does for every task.
func (s *Store) ReopenOneShotTask(ctx context.Context, taskID string, state reminders.State) (reminders.Reminder, error) {
	if state != reminders.StateFailed && state != reminders.StateActive {
		return reminders.Reminder{}, fmt.Errorf("reopen one-shot task: cannot reopen into state %q", state)
	}
	rows, err := s.db.QueryContext(ctx, `
UPDATE reminders
SET state = ?, is_active = 0, paused_by_failures = 0, updated_at = CURRENT_TIMESTAMP
WHERE id = ? AND kind = 'task' AND schedule_type = 'one_shot' AND state = 'done'
RETURNING `+reminderColumns+`
`, string(state), taskID)
	if err != nil {
		return reminders.Reminder{}, fmt.Errorf("reopen one-shot task: %w", err)
	}
	reopened, err := scanReminders(rows)
	_ = rows.Close()
	if err != nil {
		return reminders.Reminder{}, fmt.Errorf("reopen one-shot task: %w", err)
	}
	if len(reopened) > 0 {
		return reopened[0], nil
	}

	if _, found, err := s.GetReminder(ctx, taskID); err != nil {
		return reminders.Reminder{}, err
	} else if !found {
		return reminders.Reminder{}, reminders.ErrReminderNotFound
	}

	return reminders.Reminder{}, reminders.ErrNotReopenable
}

// UpdateReminder rewrites the editable fields of a live (active, paused or
// failed) item and keeps its state, with one exception: a failed item whose
// caller passes StateActive becomes active (an edit that gives a failed one-shot
// task a new schedule brings it back). is_active needs no change for that,
// since only tasks are ever failed and a task's mirror is always 0. A reminder that is missing or already done
// matches no row and is reported as reminders.ErrReminderNotFound, so a change
// can never revive or recreate it.
func (s *Store) UpdateReminder(ctx context.Context, reminder reminders.Reminder) error {
	result, err := s.db.ExecContext(ctx, `
UPDATE reminders
SET text = ?, title = ?, prompt = ?, schedule_type = ?, timezone = ?, next_due_at = ?, interval_value = ?,
    weekday_mask = ?, day_of_month = ?, time_of_day_minutes = ?,
    state = CASE WHEN state = 'failed' AND ? = 'active' THEN 'active' ELSE state END, updated_at = ?
WHERE id = ? AND state IN ('active', 'paused', 'failed')
`,
		reminder.Text,
		reminder.Title,
		reminder.Prompt,
		string(reminder.Schedule.Type),
		reminder.Schedule.Timezone,
		formatSQLiteTime(reminder.NextDueAt),
		reminder.Schedule.IntervalValue,
		int(reminder.Schedule.WeekdayMask),
		reminder.Schedule.DayOfMonth,
		reminder.Schedule.TimeOfDayMinutes,
		string(reminder.State),
		formatSQLiteTime(reminder.UpdatedAt),
		reminder.ID,
	)
	if err != nil {
		return fmt.Errorf("update reminder: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("update reminder: rows affected: %w", err)
	}
	if affected == 0 {
		return reminders.ErrReminderNotFound
	}

	return nil
}

// UpdateReminderLastDelivered records only the delivery time: the schedule,
// the active state and updated_at stay as the latest change left them.
func (s *Store) UpdateReminderLastDelivered(ctx context.Context, reminderID string, deliveredAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE reminders
SET last_delivered_at = ?
WHERE id = ?
`, formatSQLiteTime(deliveredAt), reminderID)
	if err != nil {
		return fmt.Errorf("update reminder last delivered: %w", err)
	}

	return nil
}

// outcomeColumns maps an outcome to the counter column it increments. The
// column names are fixed here and never come from input.
var outcomeColumns = map[reminders.Outcome]string{
	reminders.OutcomeDelivered:       "delivered_count",
	reminders.OutcomeSilent:          "silent_count",
	reminders.OutcomeFailed:          "failed_count",
	reminders.OutcomeSkippedAccess:   "skipped_access_count",
	reminders.OutcomeSkippedDisabled: "skipped_disabled_count",
}

// RecordReminderOutcome counts one handled occurrence in a single statement, so
// concurrent runs never lose an increment. consecutive_failures is +1 for a
// failure, 0 after a delivery or a silent run and unchanged for a skip. The
// updated_at stamp is not touched: counters are statistics, not an edit. It
// returns the row as the statement left it, so the caller can keep its copy in
// step. A zero at is refused: the stamps would read as "never".
func (s *Store) RecordReminderOutcome(ctx context.Context, reminderID string, outcome reminders.Outcome, at time.Time) (reminders.Reminder, error) {
	column, ok := outcomeColumns[outcome]
	if !ok {
		return reminders.Reminder{}, fmt.Errorf("record reminder outcome: invalid outcome %q", outcome)
	}
	if at.IsZero() {
		return reminders.Reminder{}, errors.New("record reminder outcome: zero time")
	}

	stamp := formatSQLiteTime(at)
	//nolint:gosec // the only spliced values are a column from outcomeColumns and the constant column list
	query := `
UPDATE reminders
SET ` + column + ` = ` + column + ` + 1,
    last_outcome = ?,
    last_outcome_at = ?,
    last_run_at = CASE WHEN ? THEN ? ELSE last_run_at END,
    consecutive_failures = CASE
      WHEN ? = 'failed' THEN consecutive_failures + 1
      WHEN ? IN ('delivered', 'silent') THEN 0
      ELSE consecutive_failures END
WHERE id = ?
RETURNING ` + reminderColumns + `
`
	rows, err := s.db.QueryContext(ctx, query, string(outcome), stamp, outcome.Ran(), stamp, string(outcome), string(outcome), reminderID)
	if err != nil {
		return reminders.Reminder{}, fmt.Errorf("record reminder outcome: %w", err)
	}
	defer func() { _ = rows.Close() }()

	result, err := scanReminders(rows)
	if err != nil {
		return reminders.Reminder{}, fmt.Errorf("record reminder outcome: %w", err)
	}
	if len(result) == 0 {
		return reminders.Reminder{}, reminders.ErrReminderNotFound
	}

	return result[0], nil
}

func scanReminders(rows *sql.Rows) ([]reminders.Reminder, error) {
	result := make([]reminders.Reminder, 0)
	for rows.Next() {
		var reminder reminders.Reminder
		var nextDueAt string
		var lastDeliveredAt string
		var createdAt string
		var updatedAt string
		var weekdayMask int
		var lastRunAt sql.NullString
		var lastOutcomeAt sql.NullString
		var pausedByFailures int

		err := rows.Scan(
			&reminder.ID,
			&reminder.Scope.ChatID,
			&reminder.Scope.TopicID,
			&reminder.CreatorUserID,
			&reminder.Text,
			&reminder.Schedule.Type,
			&reminder.Schedule.Timezone,
			&nextDueAt,
			&lastDeliveredAt,
			&reminder.Schedule.IntervalValue,
			&weekdayMask,
			&reminder.Schedule.DayOfMonth,
			&reminder.Schedule.TimeOfDayMinutes,
			&reminder.State,
			&createdAt,
			&updatedAt,
			&reminder.Kind,
			&reminder.Title,
			&reminder.Prompt,
			&lastRunAt,
			&reminder.ConsecutiveFailures,
			&reminder.Counters.Delivered,
			&reminder.Counters.Silent,
			&reminder.Counters.Failed,
			&reminder.Counters.SkippedAccess,
			&reminder.Counters.SkippedDisabled,
			&reminder.LastOutcome,
			&lastOutcomeAt,
			&pausedByFailures,
		)
		if err != nil {
			return nil, fmt.Errorf("scan reminder: %w", err)
		}

		if weekdayMask < 0 || weekdayMask > 127 {
			return nil, fmt.Errorf("invalid weekday mask %d", weekdayMask)
		}
		reminder.Schedule.WeekdayMask = reminders.WeekdayMask(uint8(weekdayMask))
		reminder.PausedByFailures = pausedByFailures != 0
		reminder.NextDueAt = parseSQLiteTime(nextDueAt)
		reminder.LastDeliveredAt = parseSQLiteTime(lastDeliveredAt)
		reminder.CreatedAt = parseSQLiteTime(createdAt)
		reminder.UpdatedAt = parseSQLiteTime(updatedAt)
		if lastRunAt.Valid {
			reminder.LastRunAt = parseSQLiteTime(lastRunAt.String)
		}
		if lastOutcomeAt.Valid {
			reminder.LastOutcomeAt = parseSQLiteTime(lastOutcomeAt.String)
		}
		result = append(result, reminder)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate reminders: %w", err)
	}

	return result, nil
}
