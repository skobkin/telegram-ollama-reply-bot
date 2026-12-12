package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
)

// migrateV20AddStaleMessageAge introduces the global setting that decides how
// old a message may be before the bot records it but does not answer it. The
// default is 10 minutes, so existing deployments get the rule on purpose (see
// UPGRADE.md).
func migrateV20AddStaleMessageAge(ctx context.Context, tx *sql.Tx, log *slog.Logger) error {
	const column = "stale_message_age"

	exists, err := globalSettingsColumnExists(ctx, tx, column)
	if err != nil {
		return fmt.Errorf("check global_settings.%s: %w", column, err)
	}
	if exists {
		if log != nil {
			log.Debug("sqlite migration column already exists", "table", "global_settings", "column", column)
		}

		return nil
	}

	if log != nil {
		log.Debug("adding sqlite migration column", "table", "global_settings", "column", column)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE global_settings ADD COLUMN stale_message_age TEXT NOT NULL DEFAULT '10m'`); err != nil {
		return fmt.Errorf("add global_settings.%s: %w", column, err)
	}

	return nil
}
