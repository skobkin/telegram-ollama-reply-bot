package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
)

// migrateV19AddDescribeImagesBeforeDeciding introduces the "Describe images
// before deciding" switch (#232): a global default that is OFF, so the
// proactive decision no longer calls the vision model for pictures it may
// ignore, and a nullable per-chat override (NULL = inherit).
func migrateV19AddDescribeImagesBeforeDeciding(ctx context.Context, tx *sql.Tx, log *slog.Logger) error {
	type columnAddition struct {
		table  string
		column string
		ddl    string
		exists func(context.Context, *sql.Tx, string) (bool, error)
	}

	additions := []columnAddition{
		{
			table:  "global_settings",
			column: "describe_images_before_deciding",
			ddl:    `ALTER TABLE global_settings ADD COLUMN describe_images_before_deciding INTEGER NOT NULL DEFAULT 0`,
			exists: globalSettingsColumnExists,
		},
		{
			table:  "chat_settings",
			column: "describe_images_before_deciding",
			ddl:    `ALTER TABLE chat_settings ADD COLUMN describe_images_before_deciding INTEGER`,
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
