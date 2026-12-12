package migrations

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// legacyV23Database builds a file-backed database at schema version 23, the
// last one before scheduled tasks, with one active reminder, one inactive
// reminder and one chat that has settings.
func legacyV23Database(t *testing.T) *sql.DB {
	t.Helper()

	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "legacy.sqlite"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ctx := context.Background()
	for _, migration := range schemaMigrations[:23] {
		if err := applyMigration(ctx, db, migration); err != nil {
			t.Fatalf("apply migration %s: %v", migration.name, err)
		}
	}
	const insert = `INSERT INTO reminders(id, chat_id, creator_user_id, text, schedule_type, next_due_at, is_active, state, created_at, updated_at)
VALUES(?, -100, 7, 'text', 'one_shot', '2026-12-12T10:00:00Z', ?, ?, '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`
	for id, state := range map[string]string{"rem_active": "active", "rem_inactive": "done"} {
		active := 0
		if state == "active" {
			active = 1
		}
		if _, err := db.ExecContext(ctx, insert, id, active, state); err != nil {
			t.Fatalf("seed reminder %s: %v", id, err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO chat_settings(chat_id, updated_at, updated_by) VALUES(-100123, CURRENT_TIMESTAMP, 42)`); err != nil {
		t.Fatalf("seed chat settings: %v", err)
	}

	return db
}

// TestV24MakesExistingRemindersRemindersWithZeroCounters pins the rollout:
// every existing row is a reminder with an empty task payload and empty
// statistics, and its state is untouched.
func TestV24MakesExistingRemindersRemindersWithZeroCounters(t *testing.T) {
	ctx := context.Background()
	db := legacyV23Database(t)

	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	rows, err := db.QueryContext(ctx, `SELECT id, kind, title, prompt, last_run_at, consecutive_failures, delivered_count,
silent_count, failed_count, skipped_access_count, skipped_disabled_count, last_outcome, last_outcome_at, state, paused_by_failures FROM reminders`)
	if err != nil {
		t.Fatalf("read reminders: %v", err)
	}
	defer func() { _ = rows.Close() }()

	states := map[string]string{}
	for rows.Next() {
		var id, kind, title, prompt, lastOutcome, state string
		var lastRunAt, lastOutcomeAt sql.NullString
		var failures, delivered, silent, failed, skippedAccess, skippedDisabled, pausedByFailures int
		if err := rows.Scan(&id, &kind, &title, &prompt, &lastRunAt, &failures, &delivered, &silent, &failed, &skippedAccess, &skippedDisabled, &lastOutcome, &lastOutcomeAt, &state, &pausedByFailures); err != nil {
			t.Fatalf("scan reminder: %v", err)
		}
		if kind != "reminder" || title != "" || prompt != "" || lastRunAt.Valid || lastOutcomeAt.Valid || lastOutcome != "" {
			t.Fatalf("%s: kind %q title %q prompt %q last run %v last outcome %q %v, want a plain reminder", id, kind, title, prompt, lastRunAt, lastOutcome, lastOutcomeAt)
		}
		if failures+delivered+silent+failed+skippedAccess+skippedDisabled+pausedByFailures != 0 {
			t.Fatalf("%s: counters and the paused-by-failures mark must start at zero", id)
		}
		states[id] = state
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate reminders: %v", err)
	}
	if states["rem_active"] != "active" || states["rem_inactive"] != "done" || len(states) != 2 {
		t.Fatalf("states = %v, want the existing states unchanged", states)
	}

	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != targetSchemaVersion || targetSchemaVersion < 24 {
		t.Fatalf("schema version %d (%v), target %d, want at least 24", version, err, targetSchemaVersion)
	}
}

// TestV24AddsTheSettingsOffAndInheriting pins the settings defaults: tasks are
// off globally, capped at five per chat, pause after three failures and use
// the processing timeout; existing chats inherit the switch.
func TestV24AddsTheSettingsOffAndInheriting(t *testing.T) {
	ctx := context.Background()
	db := legacyV23Database(t)

	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	var enabled, maxPerChat, pauseAfter, timeoutMS int
	if err := db.QueryRowContext(ctx, `SELECT scheduled_tasks_enabled, scheduled_tasks_max_per_chat,
scheduled_tasks_pause_after_failures, scheduled_task_timeout_ms FROM global_settings WHERE id = 1`).Scan(&enabled, &maxPerChat, &pauseAfter, &timeoutMS); err != nil {
		t.Fatalf("read global settings: %v", err)
	}
	if enabled != 0 || maxPerChat != 5 || pauseAfter != 3 || timeoutMS != 0 {
		t.Fatalf("global defaults = %d/%d/%d/%d, want 0/5/3/0", enabled, maxPerChat, pauseAfter, timeoutMS)
	}

	var chat sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT scheduled_tasks_enabled FROM chat_settings WHERE chat_id = -100123`).Scan(&chat); err != nil {
		t.Fatalf("read chat override: %v", err)
	}
	if chat.Valid {
		t.Fatalf("existing chats must inherit, got %d", chat.Int64)
	}
}

// TestV24ConstraintsAllowTasksAndFailedState checks the checks: a task row and
// the failed state are accepted (no table rebuild was needed, v21 listed
// 'failed'), an unknown kind is not.
func TestV24ConstraintsAllowTasksAndFailedState(t *testing.T) {
	ctx := context.Background()
	db := legacyV23Database(t)
	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	const insert = `INSERT INTO reminders(id, chat_id, creator_user_id, text, schedule_type, next_due_at, is_active, state, kind, created_at, updated_at)
VALUES(?, -100, 7, 'title', 'one_shot', '2026-12-12T10:00:00Z', 0, ?, ?, '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`
	for _, tc := range []struct {
		id, state, kind string
		wantErr         bool
	}{
		{"task_active", "active", "task", false},
		{"task_failed", "failed", "task", false},
		{"bad_kind", "active", "bogus", true},
		{"bad_state", "bogus", "task", true},
	} {
		_, err := db.ExecContext(ctx, insert, tc.id, tc.state, tc.kind)
		if (err != nil) != tc.wantErr {
			t.Fatalf("insert %s: error %v, want error %v", tc.id, err, tc.wantErr)
		}
	}
}

// TestV24LegacyTriggerLeavesTaskRowsAlone keeps the downgrade promise: a task
// row is active with is_active 0, and the v21 trigger (which fires only when
// is_active goes from 1 to 0) never rewrites it, while it still completes a
// reminder an older binary finished.
func TestV24LegacyTriggerLeavesTaskRowsAlone(t *testing.T) {
	ctx := context.Background()
	db := legacyV23Database(t)
	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	if _, err := db.ExecContext(ctx, `INSERT INTO reminders(id, chat_id, creator_user_id, text, schedule_type, next_due_at, is_active, state, kind, created_at, updated_at)
VALUES('task_1', -100, 7, 'title', 'one_shot', '2026-12-12T10:00:00Z', 0, 'active', 'task', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	// An older binary selects is_active = 1, so it never sees the task, and
	// finishing the legacy reminder marks it done through the trigger.
	var legacy int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM reminders WHERE is_active = 1 AND kind = 'task'`).Scan(&legacy); err != nil || legacy != 0 {
		t.Fatalf("an is_active = 1 read returned %d tasks (%v), want 0", legacy, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE reminders SET is_active = 0 WHERE id IN ('task_1', 'rem_active')`); err != nil {
		t.Fatalf("legacy update: %v", err)
	}

	states := reminderStates(t, db)
	if states["task_1"] != "active" || states["rem_active"] != "done" {
		t.Fatalf("states = %v, want the task untouched and the legacy reminder done", states)
	}
}

// TestV24IsIdempotentOnPartiallyMigratedDatabases lets the step run again over
// columns that already exist.
func TestV24IsIdempotentOnPartiallyMigratedDatabases(t *testing.T) {
	ctx := context.Background()
	db := legacyV23Database(t)
	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	if _, err := db.ExecContext(ctx, `PRAGMA user_version = 23`); err != nil {
		t.Fatalf("rewind version: %v", err)
	}

	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("re-apply v24: %v", err)
	}
}
