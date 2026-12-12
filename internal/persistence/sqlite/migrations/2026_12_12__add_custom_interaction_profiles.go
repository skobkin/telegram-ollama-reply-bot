package migrations

import (
	"context"
	"database/sql"
	"log/slog"
)

// migrateV23AddCustomInteractionProfiles creates the catalog of named custom
// interaction profiles (#163).
//
// A custom profile is durable operator-managed configuration, like a prompt
// template: administrators create it in the web admin and the settings refer to
// it by ID (custom:<8 lowercase hex>) in the existing profile columns, so those
// columns need no change. The name is unique case-insensitively. The revision
// is the optimistic-concurrency guard of the editor: it starts at 1 and every
// committed update increments it. The table starts empty and every existing
// profile setting keeps pointing at a built-in.
func migrateV23AddCustomInteractionProfiles(ctx context.Context, tx *sql.Tx, log *slog.Logger) error {
	return applyStatements(ctx, tx, "add_custom_interaction_profiles", []string{
		`CREATE TABLE IF NOT EXISTS interaction_profiles (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE COLLATE NOCASE,
  allow_react INTEGER NOT NULL DEFAULT 0,
  allow_reply INTEGER NOT NULL DEFAULT 0,
  reaction_threshold REAL NOT NULL,
  reply_threshold REAL NOT NULL,
  relevance_weight REAL NOT NULL,
  contribution_weight REAL NOT NULL,
  intrusion_penalty REAL NOT NULL,
  reaction_suitability_min REAL NOT NULL,
  reply_suitability_min REAL NOT NULL,
  max_intrusion REAL NOT NULL,
  revision INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
  updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
  updated_by INTEGER NOT NULL DEFAULT 0
);`,
	}, log)
}
