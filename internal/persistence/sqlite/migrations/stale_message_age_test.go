package migrations

import (
	"context"
	"testing"
)

// TestV20DefaultsStaleMessageAge verifies the rollout: existing deployments
// get the 10 minute default.
func TestV20DefaultsStaleMessageAge(t *testing.T) {
	ctx := context.Background()
	db := legacyV17Database(t, "")

	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	var age string
	if err := db.QueryRowContext(ctx, `SELECT stale_message_age FROM global_settings WHERE id = 1`).Scan(&age); err != nil {
		t.Fatalf("read stale_message_age: %v", err)
	}
	if age != "10m" {
		t.Fatalf("stale_message_age = %q, want 10m", age)
	}

	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	if version != targetSchemaVersion || targetSchemaVersion != 20 {
		t.Fatalf("schema version = %d, target %d, want 20", version, targetSchemaVersion)
	}
}

// TestV20IsIdempotent re-applies the step over an already migrated schema.
func TestV20IsIdempotent(t *testing.T) {
	ctx := context.Background()
	db := legacyV17Database(t, "")

	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := migrateV20AddStaleMessageAge(ctx, tx, nil); err != nil {
		t.Fatalf("re-applying v20 must be a no-op, got: %v", err)
	}
}
