package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
)

// migrateV17AddURLFetchPolicy introduces the URL fetch policy: a global
// default of known_only (existing deployments become restricted on purpose,
// see UPGRADE.md) and a per-chat override where an empty value means inherit.
func migrateV17AddURLFetchPolicy(ctx context.Context, tx *sql.Tx, log *slog.Logger) error {
	type columnAddition struct {
		table  string
		column string
		ddl    string
		exists func(context.Context, *sql.Tx, string) (bool, error)
	}

	additions := []columnAddition{
		{
			table:  "global_settings",
			column: "url_fetch_policy",
			ddl:    `ALTER TABLE global_settings ADD COLUMN url_fetch_policy TEXT NOT NULL DEFAULT 'known_only'`,
			exists: globalSettingsColumnExists,
		},
		{
			table:  "chat_settings",
			column: "url_fetch_policy",
			ddl:    `ALTER TABLE chat_settings ADD COLUMN url_fetch_policy TEXT NOT NULL DEFAULT ''`,
			exists: chatSettingsColumnExists,
		},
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
