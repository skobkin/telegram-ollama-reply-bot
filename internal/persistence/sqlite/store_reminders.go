package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"telegram-ollama-reply-bot/internal/reminders"
)

// reminderColumns is the select list scanReminders reads. state is the source
// of truth; is_active is only the downgrade mirror (see isActiveMirror) and is
// never read.
const reminderColumns = `id, chat_id, topic_id, creator_user_id, text, schedule_type, timezone, next_due_at, last_delivered_at,
       interval_value, weekday_mask, day_of_month, time_of_day_minutes, state, created_at, updated_at`

// isActiveMirror is the legacy is_active value for a state: 1 only for an
// active reminder, so an older binary (which selects WHERE is_active = 1)
// never delivers a paused one.
func isActiveMirror(state reminders.State) int {
	return boolToSQLite(state == reminders.StateActive)
}

func (s *Store) CreateReminder(ctx context.Context, reminder reminders.Reminder) error {
	if !reminder.State.Valid() {
		return fmt.Errorf("create reminder: invalid state %q", reminder.State)
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO reminders(
  id, chat_id, topic_id, creator_user_id, text, schedule_type, timezone, next_due_at, last_delivered_at,
  interval_value, weekday_mask, day_of_month, time_of_day_minutes, state, is_active, created_at, updated_at
)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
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
		isActiveMirror(reminder.State),
		formatSQLiteTime(reminder.CreatedAt),
		formatSQLiteTime(reminder.UpdatedAt),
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

func (s *Store) UpdateReminderDelivery(ctx context.Context, reminderID string, deliveredAt time.Time, nextDueAt time.Time, state reminders.State) error {
	if !state.Valid() {
		return fmt.Errorf("update reminder delivery: invalid state %q", state)
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE reminders
SET last_delivered_at = ?, next_due_at = ?, state = ?, is_active = ?, updated_at = CURRENT_TIMESTAMP
WHERE id = ?
`, formatSQLiteTime(deliveredAt), formatSQLiteTime(nextDueAt), string(state), isActiveMirror(state), reminderID)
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

// SetReminderState moves a live reminder between active and paused and sets its
// due time in one statement, with the is_active mirror in step. A missing or
// done reminder matches no row and is reported as reminders.ErrReminderNotFound,
// so this can never revive a removed one.
func (s *Store) SetReminderState(ctx context.Context, reminderID string, state reminders.State, nextDueAt time.Time) error {
	if !state.Live() {
		return fmt.Errorf("set reminder state: %q is not a live state", state)
	}
	result, err := s.db.ExecContext(ctx, `
UPDATE reminders
SET state = ?, is_active = ?, next_due_at = ?, updated_at = CURRENT_TIMESTAMP
WHERE id = ? AND state IN ('active', 'paused')
`, string(state), isActiveMirror(state), formatSQLiteTime(nextDueAt), reminderID)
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

// UpdateReminder rewrites the editable fields of a live (active or paused)
// reminder and keeps its state. A reminder that is missing or already done
// matches no row and is reported as reminders.ErrReminderNotFound, so a change
// can never revive or recreate it.
func (s *Store) UpdateReminder(ctx context.Context, reminder reminders.Reminder) error {
	result, err := s.db.ExecContext(ctx, `
UPDATE reminders
SET text = ?, schedule_type = ?, timezone = ?, next_due_at = ?, interval_value = ?, weekday_mask = ?,
    day_of_month = ?, time_of_day_minutes = ?, updated_at = ?
WHERE id = ? AND state IN ('active', 'paused')
`,
		reminder.Text,
		string(reminder.Schedule.Type),
		reminder.Schedule.Timezone,
		formatSQLiteTime(reminder.NextDueAt),
		reminder.Schedule.IntervalValue,
		int(reminder.Schedule.WeekdayMask),
		reminder.Schedule.DayOfMonth,
		reminder.Schedule.TimeOfDayMinutes,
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

func scanReminders(rows *sql.Rows) ([]reminders.Reminder, error) {
	result := make([]reminders.Reminder, 0)
	for rows.Next() {
		var reminder reminders.Reminder
		var nextDueAt string
		var lastDeliveredAt string
		var createdAt string
		var updatedAt string
		var weekdayMask int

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
		)
		if err != nil {
			return nil, fmt.Errorf("scan reminder: %w", err)
		}

		if weekdayMask < 0 || weekdayMask > 127 {
			return nil, fmt.Errorf("invalid weekday mask %d", weekdayMask)
		}
		reminder.Schedule.WeekdayMask = reminders.WeekdayMask(uint8(weekdayMask))
		reminder.NextDueAt = parseSQLiteTime(nextDueAt)
		reminder.LastDeliveredAt = parseSQLiteTime(lastDeliveredAt)
		reminder.CreatedAt = parseSQLiteTime(createdAt)
		reminder.UpdatedAt = parseSQLiteTime(updatedAt)
		result = append(result, reminder)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate reminders: %w", err)
	}

	return result, nil
}
