package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
)

// migrateV21AddReminderState gives reminders a lifecycle state (active,
// paused, done) so an admin can pause an item without losing it. The code
// reads state; is_active stays as a downgrade mirror and is 1 only while the
// state is active. An older binary selects WHERE is_active = 1, so a paused
// reminder (is_active 0) is never delivered by it, but it also does not see
// the paused item in its lists, which is the safe direction.
//
// Backfill: is_active = 1 becomes 'active', is_active = 0 becomes 'done'
// (removed or completed items never come back). The CHECK also lists 'failed',
// which the code starts using with scheduled tasks: SQLite cannot alter a CHECK
// in place, so it is listed now instead of rebuilding the table later. The new
// indexes serve loading by state; the old is_active indexes stay for the mirror.
//
// Running an older binary on this schema is supported. It completes or cancels
// a reminder with SET is_active = 0 alone, leaving state 'active', and a later
// upgrade would load the finished item again (re-sending a completed one-shot).
// The reminders_legacy_done trigger closes that gap: when is_active goes from 1
// to 0 and the same statement left state 'active', it sets state 'done'. The
// current code writes both columns together (pause writes state 'paused', cancel
// and completion write 'done'), so the trigger never fires for it. The
// OLD.is_active = 1 guard keeps rows that are active with is_active 0 on
// purpose (scheduled tasks, which an older binary must not run) untouched.
func migrateV21AddReminderState(ctx context.Context, tx *sql.Tx, log *slog.Logger) error {
	exists, err := reminderColumnExists(ctx, tx, "state")
	if err != nil {
		return fmt.Errorf("check reminders.state: %w", err)
	}
	if exists {
		if log != nil {
			log.Debug("sqlite migration column already exists", "table", "reminders", "column", "state")
		}
	} else {
		if log != nil {
			log.Debug("adding sqlite migration column", "table", "reminders", "column", "state")
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE reminders ADD COLUMN state TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'paused', 'done', 'failed'))`); err != nil {
			return fmt.Errorf("add reminders.state: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE reminders SET state = 'done' WHERE is_active = 0`); err != nil {
			return fmt.Errorf("backfill reminders.state: %w", err)
		}
	}

	return applyStatements(ctx, tx, "add_reminder_state", []string{
		`CREATE INDEX IF NOT EXISTS idx_reminders_state_due ON reminders(state, next_due_at);`,
		`CREATE INDEX IF NOT EXISTS idx_reminders_chat_state ON reminders(chat_id, state, next_due_at);`,
		`CREATE TRIGGER IF NOT EXISTS reminders_legacy_done
AFTER UPDATE OF is_active ON reminders
WHEN OLD.is_active = 1 AND NEW.is_active = 0 AND NEW.state = 'active'
BEGIN
  UPDATE reminders SET state = 'done' WHERE id = NEW.id;
END;`,
	}, log)
}

func reminderColumnExists(ctx context.Context, tx *sql.Tx, columnName string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(reminders)`)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &pk); err != nil {
			return false, err
		}
		if name == columnName {
			return true, nil
		}
	}

	return false, rows.Err()
}
