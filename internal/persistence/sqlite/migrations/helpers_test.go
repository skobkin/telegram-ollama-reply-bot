package migrations

import (
	"context"
	"database/sql"
)

// applyMigration runs one step without a logger and with an empty
// environment, the way the schema tests build legacy databases.
func applyMigration(ctx context.Context, db *sql.DB, migration migrationStep) error {
	return applyMigrationWithEnv(ctx, db, migration, nil, Env{})
}
