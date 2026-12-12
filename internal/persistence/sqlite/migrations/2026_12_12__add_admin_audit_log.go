package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
)

// migrateV22AddAdminAuditLog creates the administrative audit log and the
// global audit_retention_days setting (#117).
//
// The log is durable operator data, unlike chat history: it records who
// changed which administrative setting and when, so it must survive restarts.
// Values are stored already shortened and prompt bodies as a fingerprint only
// (see internal/audit). The primary key doubles as the keyset paging index;
// the one extra index serves the per-chat filter. The retention default is 180
// days; 0 keeps everything. The log starts empty, so nothing existing is pruned.
func migrateV22AddAdminAuditLog(ctx context.Context, tx *sql.Tx, log *slog.Logger) error {
	const column = "audit_retention_days"

	if err := applyStatements(ctx, tx, "add_admin_audit_log", []string{
		`CREATE TABLE IF NOT EXISTS admin_audit_log (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  at TEXT NOT NULL,
  actor_id INTEGER NOT NULL,
  source TEXT NOT NULL,
  action TEXT NOT NULL,
  scope TEXT NOT NULL,
  chat_id INTEGER NOT NULL DEFAULT 0,
  target TEXT NOT NULL DEFAULT '',
  old_value TEXT NOT NULL DEFAULT '',
  new_value TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT ''
);`,
		`CREATE INDEX IF NOT EXISTS idx_admin_audit_log_chat ON admin_audit_log(chat_id, id);`,
	}, log); err != nil {
		return err
	}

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
	if _, err := tx.ExecContext(ctx, `ALTER TABLE global_settings ADD COLUMN audit_retention_days INTEGER NOT NULL DEFAULT 180`); err != nil {
		return fmt.Errorf("add global_settings.%s: %w", column, err)
	}

	return nil
}
