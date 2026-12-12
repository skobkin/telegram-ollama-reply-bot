package migrations

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// legacyV20Database builds a file-backed database at schema version 20, the
// last one before reminders gained a state, and seeds one active and one
// inactive reminder.
func legacyV20Database(t *testing.T) *sql.DB {
	t.Helper()

	path := filepath.Join(t.TempDir(), "legacy.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ctx := context.Background()
	for _, migration := range schemaMigrations[:20] {
		if err := applyMigration(ctx, db, migration); err != nil {
			t.Fatalf("apply migration %s: %v", migration.name, err)
		}
	}
	const insert = `INSERT INTO reminders(id, chat_id, creator_user_id, text, schedule_type, next_due_at, is_active, created_at, updated_at)
VALUES(?, -100, 7, 'text', 'one_shot', '2026-12-12T10:00:00Z', ?, '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`
	for id, active := range map[string]int{"rem_active": 1, "rem_inactive": 0} {
		if _, err := db.ExecContext(ctx, insert, id, active); err != nil {
			t.Fatalf("seed reminder %s: %v", id, err)
		}
	}

	return db
}

func reminderStates(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()

	rows, err := db.QueryContext(context.Background(), `SELECT id, state FROM reminders`)
	if err != nil {
		t.Fatalf("read reminder states: %v", err)
	}
	defer func() { _ = rows.Close() }()

	states := map[string]string{}
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			t.Fatalf("scan reminder state: %v", err)
		}
		states[id] = state
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate reminder states: %v", err)
	}

	return states
}

// TestV21BackfillsReminderStateFromIsActive pins the rollout: an active row
// stays active and an inactive (removed or completed) row becomes done, so it
// is never loaded again.
func TestV21BackfillsReminderStateFromIsActive(t *testing.T) {
	ctx := context.Background()
	db := legacyV20Database(t)

	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	states := reminderStates(t, db)
	if states["rem_active"] != "active" || states["rem_inactive"] != "done" || len(states) != 2 {
		t.Fatalf("states = %v, want rem_active=active rem_inactive=done", states)
	}

	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	if version != targetSchemaVersion || targetSchemaVersion < 21 {
		t.Fatalf("schema version = %d, target %d, want at least 21", version, targetSchemaVersion)
	}
}

// TestV21RejectsUnknownReminderState pins the CHECK constraint.
func TestV21RejectsUnknownReminderState(t *testing.T) {
	ctx := context.Background()
	db := legacyV20Database(t)
	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	if _, err := db.ExecContext(ctx, `UPDATE reminders SET state = 'bogus' WHERE id = 'rem_active'`); err == nil {
		t.Fatal("an unknown reminder state must be rejected by the CHECK constraint")
	}
	// 'failed' is listed ahead of its use so scheduled tasks need no rebuild.
	if _, err := db.ExecContext(ctx, `UPDATE reminders SET state = 'failed' WHERE id = 'rem_active'`); err != nil {
		t.Fatalf("the CHECK must already allow 'failed': %v", err)
	}
}

// TestV21NewRowsDefaultToActive keeps a row inserted by an older binary
// (which knows only is_active) active.
func TestV21NewRowsDefaultToActive(t *testing.T) {
	ctx := context.Background()
	db := legacyV20Database(t)
	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	if _, err := db.ExecContext(ctx, `INSERT INTO reminders(id, chat_id, creator_user_id, text, schedule_type, next_due_at, is_active, created_at, updated_at)
VALUES('rem_new', -100, 7, 'text', 'one_shot', '2026-12-12T10:00:00Z', 1, '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`); err != nil {
		t.Fatalf("insert reminder: %v", err)
	}
	if got := reminderStates(t, db)["rem_new"]; got != "active" {
		t.Fatalf("default state = %q, want active", got)
	}
}

// TestV21IsIdempotent re-applies the step over an already migrated schema.
func TestV21IsIdempotent(t *testing.T) {
	ctx := context.Background()
	db := legacyV20Database(t)
	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE reminders SET state = 'paused', is_active = 0 WHERE id = 'rem_active'`); err != nil {
		t.Fatalf("pause reminder: %v", err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := migrateV21AddReminderState(ctx, tx, nil); err != nil {
		t.Fatalf("re-applying v21 must be a no-op, got: %v", err)
	}
	if got := reminderStates(t, db)["rem_active"]; got != "paused" {
		t.Fatalf("re-applying v21 changed a paused reminder to %q", got)
	}
}

// TestV21LegacyBinaryCompletionStaysDone replays what a v20 binary does on a
// migrated database: it finishes a reminder with SET is_active = 0 alone. The
// trigger must carry that into state, or a re-upgrade would load the finished
// item as active again.
func TestV21LegacyBinaryCompletionStaysDone(t *testing.T) {
	ctx := context.Background()
	db := legacyV20Database(t)
	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	const legacyComplete = `UPDATE reminders SET last_delivered_at = '2026-12-12T10:00:00Z', next_due_at = '2026-12-12T10:00:00Z', is_active = 0, updated_at = CURRENT_TIMESTAMP WHERE id = 'rem_active'`
	if _, err := db.ExecContext(ctx, legacyComplete); err != nil {
		t.Fatalf("legacy statement: %v", err)
	}
	if got := reminderStates(t, db)["rem_active"]; got != "done" {
		t.Fatalf("state after a legacy is_active = 0 = %q, want done", got)
	}
}

// TestV21TriggerLeavesCurrentWritesAndTaskRowsAlone pins the guards: pausing
// (state and mirror together) and rows that are active with is_active 0 on
// purpose are not turned into done.
func TestV21TriggerLeavesCurrentWritesAndTaskRowsAlone(t *testing.T) {
	ctx := context.Background()
	db := legacyV20Database(t)
	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	if _, err := db.ExecContext(ctx, `UPDATE reminders SET state = 'paused', is_active = 0 WHERE id = 'rem_active'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO reminders(id, chat_id, creator_user_id, text, schedule_type, next_due_at, state, is_active, created_at, updated_at)
VALUES('task_row', -100, 7, 'text', 'one_shot', '2026-12-12T10:00:00Z', 'active', 0, '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE reminders SET is_active = 0, updated_at = CURRENT_TIMESTAMP WHERE id = 'task_row'`); err != nil {
		t.Fatal(err)
	}

	states := reminderStates(t, db)
	if states["rem_active"] != "paused" || states["task_row"] != "active" {
		t.Fatalf("states = %v, want rem_active=paused task_row=active", states)
	}
}
