package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// ApplySettingChanges writes a batch of settings changes in one transaction,
// using the same per-field mapping as SetGlobalField, SetChatField and
// ClearChatField. chatID == 0 is the global scope. Any error rolls the whole
// batch back, including a chat row the batch would have created.
func (s *Store) ApplySettingChanges(ctx context.Context, chatID int64, changes []adminconfig.StoredChange, actorID int64) error {
	if len(changes) == 0 {
		return nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin settings batch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if chatID == 0 {
		err = applyGlobalChanges(ctx, tx, changes, actorID)
	} else {
		err = applyChatChanges(ctx, tx, chatID, changes, actorID)
	}
	if err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit settings batch: %w", err)
	}

	return nil
}

func applyGlobalChanges(ctx context.Context, tx *sql.Tx, changes []adminconfig.StoredChange, actorID int64) error {
	for _, change := range changes {
		// Clearing a global field stores its empty value, like
		// Service.ClearGlobalSetting does through SetGlobalField; the
		// change's Value is not trusted then.
		raw := change.Value
		if change.Clear {
			raw = ""
		}
		column, value, err := globalFieldAssignment(change.Field, raw)
		if err != nil {
			return err
		}

		query, err := globalFieldUpdateQuery(column)
		if err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, query, value, actorID); err != nil {
			return fmt.Errorf("set global field %s: %w", change.Field, err)
		}
	}

	return nil
}

func applyChatChanges(ctx context.Context, tx *sql.Tx, chatID int64, changes []adminconfig.StoredChange, actorID int64) error {
	bootstrapped := false
	for _, change := range changes {
		var column string
		var value any
		var err error
		if change.Clear {
			column, value, err = chatFieldClearValue(change.Field)
		} else {
			column, value, err = chatFieldAssignment(change.Field, change.Value)
		}
		if err != nil {
			return err
		}

		query, err := chatFieldUpdateQuery(column)
		if err != nil {
			return err
		}

		// Only a set needs the row; clearing an override of a chat without
		// one is a no-op, as in ClearChatField.
		if !change.Clear && !bootstrapped {
			if _, err := tx.ExecContext(ctx, bootstrapChatSettingsQuery, chatID, actorID); err != nil {
				return fmt.Errorf("bootstrap chat settings: %w", err)
			}
			bootstrapped = true
		}

		if _, err := tx.ExecContext(ctx, query, value, actorID, chatID); err != nil {
			return fmt.Errorf("write chat field %s: %w", change.Field, err)
		}
	}

	return nil
}
