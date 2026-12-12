package migrations

import (
	"context"
	"strings"
	"testing"
)

// TestV23CreatesAnEmptyProfileCatalog verifies the rollout: the table exists
// and is empty, existing profile settings are untouched, and the version is
// recorded.
func TestV23CreatesAnEmptyProfileCatalog(t *testing.T) {
	ctx := context.Background()
	db := legacyV20Database(t)

	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	var rows int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM interaction_profiles`).Scan(&rows); err != nil {
		t.Fatalf("count profiles: %v", err)
	}
	if rows != 0 {
		t.Fatalf("catalog starts with %d rows, want none", rows)
	}

	var profile string
	if err := db.QueryRowContext(ctx, `SELECT default_interaction_profile FROM global_settings WHERE id = 1`).Scan(&profile); err != nil {
		t.Fatalf("read default profile: %v", err)
	}
	if strings.HasPrefix(profile, "custom:") {
		t.Fatalf("default profile = %q, want a built-in", profile)
	}

	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	if version != targetSchemaVersion || targetSchemaVersion < 23 {
		t.Fatalf("schema version = %d, target %d, want at least 23", version, targetSchemaVersion)
	}
}

// TestV23ProfileTableRules pins the table rules the store relies on: unique
// names compared case-insensitively, revision 1 by default, and no second
// application of the step.
func TestV23ProfileTableRules(t *testing.T) {
	ctx := context.Background()
	db := legacyV20Database(t)
	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	const insert = `INSERT INTO interaction_profiles(id, name, reaction_threshold, reply_threshold, relevance_weight,
contribution_weight, intrusion_penalty, reaction_suitability_min, reply_suitability_min, max_intrusion)
VALUES(?, ?, 0.3, 0.5, 0.45, 0.55, 0.4, 0.5, 0.5, 0.8)`
	if _, err := db.ExecContext(ctx, insert, "custom:0000000a", "Lively"); err != nil {
		t.Fatalf("insert profile: %v", err)
	}
	if _, err := db.ExecContext(ctx, insert, "custom:0000000b", "LIVELY"); err == nil {
		t.Fatal("a name differing only in case was accepted")
	}

	var revision int
	var react, reply bool
	if err := db.QueryRowContext(ctx, `SELECT revision, allow_react, allow_reply FROM interaction_profiles WHERE id = 'custom:0000000a'`).
		Scan(&revision, &react, &reply); err != nil {
		t.Fatalf("read profile: %v", err)
	}
	if revision != 1 || react || reply {
		t.Fatalf("defaults: revision %d react %v reply %v, want 1 false false", revision, react, reply)
	}

	if err := Apply(ctx, db, nil); err != nil {
		t.Fatalf("re-apply migrations: %v", err)
	}
}
