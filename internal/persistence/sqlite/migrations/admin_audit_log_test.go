package migrations

import (
	"context"
	"testing"
)

// TestV22CreatesAuditLogAndRetentionDefault verifies the rollout: the log
// table exists and empty, its indexes are in place, and existing deployments
// get the 180 day retention default.
func TestV22CreatesAuditLogAndRetentionDefault(t *testing.T) {
	ctx := context.Background()
	db := legacyV20Database(t)

	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	var retention int
	if err := db.QueryRowContext(ctx, `SELECT audit_retention_days FROM global_settings WHERE id = 1`).Scan(&retention); err != nil {
		t.Fatalf("read audit_retention_days: %v", err)
	}
	if retention != 180 {
		t.Fatalf("audit_retention_days = %d, want 180", retention)
	}

	var rows int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM admin_audit_log`).Scan(&rows); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	if rows != 0 {
		t.Fatalf("audit log starts with %d rows, want none", rows)
	}

	var chatIndex int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_index_info('idx_admin_audit_log_chat')`).Scan(&chatIndex); err != nil {
		t.Fatalf("read chat index: %v", err)
	}
	if chatIndex != 2 {
		t.Fatalf("idx_admin_audit_log_chat has %d columns, want 2 (chat_id, id)", chatIndex)
	}

	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	if version != targetSchemaVersion || targetSchemaVersion < 22 {
		t.Fatalf("schema version = %d, target %d, want at least 22", version, targetSchemaVersion)
	}
}

// TestV22AssignsIncreasingIDsAndDefaultsOptionalColumns pins the row shape the
// store relies on: ids grow and are never reused, and the optional columns
// default to empty.
func TestV22AssignsIncreasingIDsAndDefaultsOptionalColumns(t *testing.T) {
	ctx := context.Background()
	db := legacyV20Database(t)
	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	const insert = `INSERT INTO admin_audit_log(at, actor_id, source, action, scope) VALUES('2026-12-12T10:00:00Z', 7, 'web', 'setting.set', 'global')`
	for range 2 {
		if _, err := db.ExecContext(ctx, insert); err != nil {
			t.Fatalf("insert audit row: %v", err)
		}
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM admin_audit_log WHERE id = 2`); err != nil {
		t.Fatalf("delete audit row: %v", err)
	}
	if _, err := db.ExecContext(ctx, insert); err != nil {
		t.Fatalf("insert audit row: %v", err)
	}

	var maxID int64
	var chatID int64
	var target, oldValue, newValue, detail string
	if err := db.QueryRowContext(ctx, `SELECT id, chat_id, target, old_value, new_value, detail FROM admin_audit_log ORDER BY id DESC LIMIT 1`).
		Scan(&maxID, &chatID, &target, &oldValue, &newValue, &detail); err != nil {
		t.Fatalf("read audit row: %v", err)
	}
	if maxID != 3 {
		t.Fatalf("id after deleting the newest row = %d, want 3 (AUTOINCREMENT never reuses ids)", maxID)
	}
	if chatID != 0 || target != "" || oldValue != "" || newValue != "" || detail != "" {
		t.Fatalf("optional columns = %d %q %q %q %q, want empty defaults", chatID, target, oldValue, newValue, detail)
	}
}

// TestV22IsIdempotent re-applies the step over an already migrated schema.
func TestV22IsIdempotent(t *testing.T) {
	ctx := context.Background()
	db := legacyV20Database(t)
	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE global_settings SET audit_retention_days = 30 WHERE id = 1`); err != nil {
		t.Fatalf("set retention: %v", err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := migrateV22AddAdminAuditLog(ctx, tx, nil); err != nil {
		t.Fatalf("re-applying v22 must be a no-op, got: %v", err)
	}
	var retention int
	if err := tx.QueryRowContext(ctx, `SELECT audit_retention_days FROM global_settings WHERE id = 1`).Scan(&retention); err != nil || retention != 30 {
		t.Fatalf("retention after re-apply = %d (%v), want 30", retention, err)
	}
}
