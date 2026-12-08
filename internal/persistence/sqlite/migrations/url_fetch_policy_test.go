package migrations

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// legacyV16Database builds a file-backed database with exactly the pre-v17
// schema plus one chat settings row.
func legacyV16Database(t *testing.T) *sql.DB {
	t.Helper()

	path := filepath.Join(t.TempDir(), "legacy.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ctx := context.Background()
	for _, migration := range schemaMigrations[:16] {
		if err := applyMigration(ctx, db, migration, nil); err != nil {
			t.Fatalf("apply migration %s: %v", migration.name, err)
		}
	}

	if _, err := db.ExecContext(ctx, `INSERT INTO chat_settings(chat_id, updated_at, updated_by) VALUES(?, CURRENT_TIMESTAMP, 42)`, int64(-100123)); err != nil {
		t.Fatalf("seed chat settings: %v", err)
	}

	return db
}

// TestV17RestrictsURLFetchingForExistingData verifies the rollout: existing
// deployments move to known_only and existing chats inherit it.
func TestV17RestrictsURLFetchingForExistingData(t *testing.T) {
	ctx := context.Background()
	db := legacyV16Database(t)

	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	var global string
	if err := db.QueryRowContext(ctx, `SELECT url_fetch_policy FROM global_settings WHERE id = 1`).Scan(&global); err != nil {
		t.Fatalf("read global url_fetch_policy: %v", err)
	}
	if global != "known_only" {
		t.Fatalf("global url_fetch_policy = %q, want known_only", global)
	}

	var chat string
	if err := db.QueryRowContext(ctx, `SELECT url_fetch_policy FROM chat_settings WHERE chat_id = -100123`).Scan(&chat); err != nil {
		t.Fatalf("read chat url_fetch_policy: %v", err)
	}
	if chat != "" {
		t.Fatalf("chat url_fetch_policy = %q, want '' (inherit)", chat)
	}

	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	if version != targetSchemaVersion {
		t.Fatalf("expected schema version %d, got %d", targetSchemaVersion, version)
	}
}

// TestV17IsIdempotent re-applies the step over an already migrated schema.
func TestV17IsIdempotent(t *testing.T) {
	ctx := context.Background()
	db := legacyV16Database(t)

	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := migrateV17AddURLFetchPolicy(ctx, tx, nil); err != nil {
		t.Fatalf("re-applying v17 must be a no-op, got: %v", err)
	}
}
