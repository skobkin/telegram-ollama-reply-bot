package migrations

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// v19 adds the "Describe images before deciding" switch off for the global
// scope and inheriting for every existing chat.
func TestV19AddsDescribeImagesBeforeDecidingOffAndInheriting(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "v18.sqlite"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	// A v18 database, with envs absent: the steps up to v18 apply as usual.
	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	// Rewind to the pre-v19 shape by dropping the columns and the version.
	for _, stmt := range []string{
		`ALTER TABLE global_settings DROP COLUMN describe_images_before_deciding`,
		`ALTER TABLE chat_settings DROP COLUMN describe_images_before_deciding`,
		`PRAGMA user_version = 18`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("rewind %q: %v", stmt, err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO chat_settings(chat_id, updated_at, updated_by) VALUES(?, CURRENT_TIMESTAMP, 42)`, int64(-100123)); err != nil {
		t.Fatalf("seed chat settings: %v", err)
	}

	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply v19: %v", err)
	}

	var global int
	if err := db.QueryRowContext(ctx, `SELECT describe_images_before_deciding FROM global_settings WHERE id = 1`).Scan(&global); err != nil {
		t.Fatalf("read global switch: %v", err)
	}
	if global != 0 {
		t.Fatalf("the global switch must default to off, got %d", global)
	}

	var chat sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT describe_images_before_deciding FROM chat_settings WHERE chat_id = -100123`).Scan(&chat); err != nil {
		t.Fatalf("read chat override: %v", err)
	}
	if chat.Valid {
		t.Fatalf("existing chats must inherit, got %d", chat.Int64)
	}

	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != targetSchemaVersion {
		t.Fatalf("schema version %d (%v), want %d", version, err, targetSchemaVersion)
	}

	// Re-running is a no-op.
	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("re-apply: %v", err)
	}
}
