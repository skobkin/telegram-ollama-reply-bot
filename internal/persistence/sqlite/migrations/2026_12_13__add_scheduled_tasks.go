package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
)

// migrateV24AddScheduledTasks gives the reminders table the columns of the
// second schedule item kind, the scheduled task (#175), and adds the settings
// that govern tasks.
//
// A task is a stored prompt the bot runs as a full model turn when it is due.
// It lives in the same table and ID space as reminders, so one scheduler,
// one list and one set of admin tools cover both. The kind column separates
// them; every existing row becomes a 'reminder'. title and prompt are empty
// for reminders. The per-item counters (delivered, silent, failed, skipped by
// access policy, skipped while disabled) and last_run_at, last_outcome and
// last_outcome_at report what happened to each item; consecutive_failures
// drives the automatic pause, and paused_by_failures marks a task that the
// scheduler paused for it (as opposed to an admin), so that only such a task is
// resumed by a successful manual run.
//
// The state column needs no change: v21 already lists 'failed' in its CHECK,
// and SQLite cannot alter a CHECK in place, so no table rebuild is needed.
// The kind column carries its own CHECK, which is possible here because it is
// a fresh column.
//
// Downgrade semantics (D20c, D8). Task rows always have is_active = 0, whatever
// their state, so an older binary, which selects WHERE is_active = 1, never
// loads a task and never posts its prompt as a message. The legacy text column
// holds only the title for a task; the prompt has its own column. The
// reminders_legacy_done trigger from v21 fires only when is_active goes from 1
// to 0, so it never touches a task row; keep it that way.
//
// Settings: scheduled_tasks_enabled is a global default (off) with a nullable
// per-chat override (NULL inherits). The other three are global runtime
// settings; scheduled_task_timeout is stored in milliseconds, 0 meaning "use
// the processing timeout".
func migrateV24AddScheduledTasks(ctx context.Context, tx *sql.Tx, log *slog.Logger) error {
	type columnAddition struct {
		table  string
		column string
		ddl    string
		exists func(context.Context, *sql.Tx, string) (bool, error)
	}

	additions := []columnAddition{
		{"reminders", "kind", `ALTER TABLE reminders ADD COLUMN kind TEXT NOT NULL DEFAULT 'reminder' CHECK (kind IN ('reminder', 'task'))`, reminderColumnExists},
		{"reminders", "title", `ALTER TABLE reminders ADD COLUMN title TEXT NOT NULL DEFAULT ''`, reminderColumnExists},
		{"reminders", "prompt", `ALTER TABLE reminders ADD COLUMN prompt TEXT NOT NULL DEFAULT ''`, reminderColumnExists},
		{"reminders", "last_run_at", `ALTER TABLE reminders ADD COLUMN last_run_at TEXT`, reminderColumnExists},
		{"reminders", "consecutive_failures", `ALTER TABLE reminders ADD COLUMN consecutive_failures INTEGER NOT NULL DEFAULT 0`, reminderColumnExists},
		{"reminders", "delivered_count", `ALTER TABLE reminders ADD COLUMN delivered_count INTEGER NOT NULL DEFAULT 0`, reminderColumnExists},
		{"reminders", "silent_count", `ALTER TABLE reminders ADD COLUMN silent_count INTEGER NOT NULL DEFAULT 0`, reminderColumnExists},
		{"reminders", "failed_count", `ALTER TABLE reminders ADD COLUMN failed_count INTEGER NOT NULL DEFAULT 0`, reminderColumnExists},
		{"reminders", "skipped_access_count", `ALTER TABLE reminders ADD COLUMN skipped_access_count INTEGER NOT NULL DEFAULT 0`, reminderColumnExists},
		{"reminders", "paused_by_failures", `ALTER TABLE reminders ADD COLUMN paused_by_failures INTEGER NOT NULL DEFAULT 0`, reminderColumnExists},
		{"reminders", "skipped_disabled_count", `ALTER TABLE reminders ADD COLUMN skipped_disabled_count INTEGER NOT NULL DEFAULT 0`, reminderColumnExists},
		{"reminders", "last_outcome", `ALTER TABLE reminders ADD COLUMN last_outcome TEXT NOT NULL DEFAULT ''`, reminderColumnExists},
		{"reminders", "last_outcome_at", `ALTER TABLE reminders ADD COLUMN last_outcome_at TEXT`, reminderColumnExists},
		{"global_settings", "scheduled_tasks_enabled", `ALTER TABLE global_settings ADD COLUMN scheduled_tasks_enabled INTEGER NOT NULL DEFAULT 0`, globalSettingsColumnExists},
		{"global_settings", "scheduled_tasks_max_per_chat", `ALTER TABLE global_settings ADD COLUMN scheduled_tasks_max_per_chat INTEGER NOT NULL DEFAULT 5`, globalSettingsColumnExists},
		{"global_settings", "scheduled_tasks_pause_after_failures", `ALTER TABLE global_settings ADD COLUMN scheduled_tasks_pause_after_failures INTEGER NOT NULL DEFAULT 3`, globalSettingsColumnExists},
		{"global_settings", "scheduled_task_timeout_ms", `ALTER TABLE global_settings ADD COLUMN scheduled_task_timeout_ms INTEGER NOT NULL DEFAULT 0`, globalSettingsColumnExists},
		{"chat_settings", "scheduled_tasks_enabled", `ALTER TABLE chat_settings ADD COLUMN scheduled_tasks_enabled INTEGER`, chatSettingsColumnExists},
	}

	for _, addition := range additions {
		exists, err := addition.exists(ctx, tx, addition.column)
		if err != nil {
			return fmt.Errorf("check %s.%s: %w", addition.table, addition.column, err)
		}
		if exists {
			if log != nil {
				log.Debug("sqlite migration column already exists", "table", addition.table, "column", addition.column)
			}

			continue
		}
		if log != nil {
			log.Debug("adding sqlite migration column", "table", addition.table, "column", addition.column)
		}
		if _, err := tx.ExecContext(ctx, addition.ddl); err != nil {
			return fmt.Errorf("add %s.%s: %w", addition.table, addition.column, err)
		}
	}

	return nil
}
