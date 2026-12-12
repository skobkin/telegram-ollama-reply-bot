package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// ListChatSettings returns every chat_settings row in chat ID order.
func (s *Store) ListChatSettings(ctx context.Context) ([]adminconfig.ChatSettings, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+chatSettingsColumns+` FROM chat_settings ORDER BY chat_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list chat settings: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var result []adminconfig.ChatSettings
	for rows.Next() {
		settings, err := scanChatSettings(rows)
		if err != nil {
			return nil, fmt.Errorf("scan chat settings: %w", err)
		}
		result = append(result, settings)
	}

	return result, rows.Err()
}

// ListPromptTemplates returns every prompt_templates row, global scope first.
func (s *Store) ListPromptTemplates(ctx context.Context) ([]adminconfig.PromptTemplate, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT scope_type, scope_id, feature, template_text, updated_at, updated_by
FROM prompt_templates
ORDER BY scope_type = 'global' DESC, scope_id ASC, feature ASC
`)
	if err != nil {
		return nil, fmt.Errorf("list prompt templates: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var result []adminconfig.PromptTemplate
	for rows.Next() {
		var template adminconfig.PromptTemplate
		var updatedAt string
		if err := rows.Scan(&template.ScopeType, &template.ScopeID, &template.Feature, &template.Template, &updatedAt, &template.UpdatedBy); err != nil {
			return nil, fmt.Errorf("scan prompt template: %w", err)
		}
		template.UpdatedAt = parseSQLiteTime(updatedAt)
		result = append(result, template)
	}

	return result, rows.Err()
}

// ReplaceConfiguration replaces the custom interaction profiles, the global
// settings, every chat override, every prompt row, the access policy and the
// allowlist in one transaction, the profiles first;
// any failure rolls all of it back. The chat catalog, reminders, statistics
// and stickers are not touched. Every row written is stamped with actorID
// and the current time.
func (s *Store) ReplaceConfiguration(ctx context.Context, replacement adminconfig.ConfigurationReplacement, actorID int64) error {
	if !adminconfig.IsValidAccessPolicy(replacement.AccessPolicy) {
		return fmt.Errorf("unsupported access policy %q", replacement.AccessPolicy)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin configuration replace: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// The profiles go first: the settings below refer to them by ID.
	if err := replaceProfiles(ctx, tx, replacement.Profiles, actorID); err != nil {
		return err
	}
	if err := replaceGlobal(ctx, tx, replacement, actorID); err != nil {
		return err
	}
	if err := replaceChats(ctx, tx, replacement.Chats, actorID); err != nil {
		return err
	}
	if err := replacePrompts(ctx, tx, replacement.Prompts, actorID); err != nil {
		return err
	}
	if err := replaceAllowlist(ctx, tx, replacement.Allowlist, actorID); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit configuration replace: %w", err)
	}

	return nil
}

// replaceProfiles makes the custom profile table exactly the given profiles. A
// profile that already exists keeps its creation time and its revision moves
// on by one (an editor open on the old content then saves as stale); a new one
// starts at revision 1. Every row is stamped with the importing admin and the
// current time.
func replaceProfiles(ctx context.Context, tx *sql.Tx, profiles []adminconfig.CustomProfile, actorID int64) error {
	type previous struct {
		revision  int64
		createdAt string
	}

	rows, err := tx.QueryContext(ctx, `SELECT id, revision, created_at FROM interaction_profiles`)
	if err != nil {
		return fmt.Errorf("read custom profiles: %w", err)
	}

	existing := map[string]previous{}
	for rows.Next() {
		var (
			id   string
			prev previous
		)
		if err := rows.Scan(&id, &prev.revision, &prev.createdAt); err != nil {
			_ = rows.Close()

			return fmt.Errorf("scan custom profile: %w", err)
		}
		existing[id] = prev
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()

		return fmt.Errorf("read custom profiles: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("read custom profiles: %w", err)
	}

	// Cleared first so a name that moves from one profile to another does not
	// meet the unique index halfway.
	if _, err := tx.ExecContext(ctx, `DELETE FROM interaction_profiles`); err != nil {
		return fmt.Errorf("clear custom profiles: %w", err)
	}

	now := formatSQLiteTime(time.Now().UTC())
	for _, profile := range profiles {
		revision, createdAt := int64(1), now
		if prev, ok := existing[string(profile.ID)]; ok {
			revision, createdAt = prev.revision+1, prev.createdAt
		}

		if _, err := tx.ExecContext(ctx, `
INSERT INTO interaction_profiles(id, name, allow_react, allow_reply, reaction_threshold, reply_threshold,
  relevance_weight, contribution_weight, intrusion_penalty, reaction_suitability_min, reply_suitability_min,
  max_intrusion, revision, created_at, updated_at, updated_by)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			string(profile.ID), profile.Name, profile.AllowReact, profile.AllowReply,
			profile.ReactionThreshold, profile.ReplyThreshold, profile.RelevanceWeight, profile.ContributionWeight,
			profile.IntrusionPenalty, profile.ReactionSuitabilityMin, profile.ReplySuitabilityMin, profile.MaxIntrusion,
			revision, createdAt, now, actorID); err != nil {
			return profileWriteError("write custom profile", err)
		}
	}

	return nil
}

func replaceGlobal(ctx context.Context, tx *sql.Tx, replacement adminconfig.ConfigurationReplacement, actorID int64) error {
	// Sorted, so a failure does not depend on map order.
	fields := make([]string, 0, len(replacement.Global))
	for field := range replacement.Global {
		fields = append(fields, field)
	}
	sort.Strings(fields)

	changes := make([]adminconfig.StoredChange, 0, len(fields))
	for _, field := range fields {
		changes = append(changes, adminconfig.StoredChange{Field: field, Value: replacement.Global[field]})
	}
	if err := applyGlobalChanges(ctx, tx, changes, actorID); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `
UPDATE global_settings SET access_policy = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1
`, string(replacement.AccessPolicy), actorID); err != nil {
		return fmt.Errorf("set access policy: %w", err)
	}

	return nil
}

func replaceChats(ctx context.Context, tx *sql.Tx, chats []adminconfig.ChatOverrides, actorID int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM chat_settings`); err != nil {
		return fmt.Errorf("clear chat settings: %w", err)
	}

	for _, chat := range chats {
		fields := make([]string, 0, len(chat.Settings))
		for field := range chat.Settings {
			fields = append(fields, field)
		}
		sort.Strings(fields)

		changes := make([]adminconfig.StoredChange, 0, len(fields))
		for _, field := range fields {
			changes = append(changes, adminconfig.StoredChange{Field: field, Value: chat.Settings[field]})
		}
		if err := applyChatChanges(ctx, tx, chat.ChatID, changes, actorID); err != nil {
			return err
		}
	}

	return nil
}

func replacePrompts(ctx context.Context, tx *sql.Tx, prompts []adminconfig.PromptTemplate, actorID int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM prompt_templates`); err != nil {
		return fmt.Errorf("clear prompt templates: %w", err)
	}

	for _, prompt := range prompts {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO prompt_templates(scope_type, scope_id, feature, template_text, updated_at, updated_by)
VALUES(?, ?, ?, ?, CURRENT_TIMESTAMP, ?)
`, prompt.ScopeType, prompt.ScopeID, prompt.Feature, prompt.Template, actorID); err != nil {
			return fmt.Errorf("write prompt template: %w", err)
		}
	}

	return nil
}

func replaceAllowlist(ctx context.Context, tx *sql.Tx, chatIDs []int64, actorID int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM chat_whitelist`); err != nil {
		return fmt.Errorf("clear whitelist: %w", err)
	}

	for _, chatID := range chatIDs {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO chat_whitelist(chat_id, added_at, added_by) VALUES(?, CURRENT_TIMESTAMP, ?)
`, chatID, actorID); err != nil {
			return fmt.Errorf("write whitelist chat: %w", err)
		}
	}

	return nil
}
