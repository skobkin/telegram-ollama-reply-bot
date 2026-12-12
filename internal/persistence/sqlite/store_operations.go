package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

func (s *Store) GetGlobalSettings(ctx context.Context) (adminconfig.GlobalSettings, error) {
	var settings adminconfig.GlobalSettings
	var defaultAutoSummaryEnabled int
	var showReplyPreviews int
	var keepToolHistory int
	var webSearchEnabled int
	var imageGenerationEnabled int
	var imageRecognitionEnabled int
	var describeImagesBeforeDeciding int
	var scheduledTasksEnabled int
	var updatedAt string

	err := s.db.QueryRowContext(ctx, `
SELECT character_name, language, gender, default_interactivity_mode, default_auto_summary_enabled,
       show_reply_previews, default_preview_mode, keep_tool_history, web_search_enabled, chat_model, summarize_model,
       image_recognition_model, systemone_model, default_interaction_profile, decision_instructions,
       image_generation_enabled, image_generation_model, url_fetch_policy, image_recognition_enabled,
       describe_images_before_deciding, stale_message_age, scheduled_tasks_enabled, updated_at, updated_by
FROM global_settings
WHERE id = 1
`).Scan(
		&settings.CharacterName,
		&settings.Language,
		&settings.Gender,
		&settings.DefaultInteractivityMode,
		&defaultAutoSummaryEnabled,
		&showReplyPreviews,
		&settings.DefaultPreviewMode,
		&keepToolHistory,
		&webSearchEnabled,
		&settings.ChatModel,
		&settings.SummarizeModel,
		&settings.ImageRecognitionModel,
		&settings.SystemOneModel,
		&settings.DefaultInteractionProfile,
		&settings.DecisionInstructions,
		&imageGenerationEnabled,
		&settings.ImageGenerationModel,
		&settings.URLFetchPolicy,
		&imageRecognitionEnabled,
		&describeImagesBeforeDeciding,
		&settings.StaleMessageAge,
		&scheduledTasksEnabled,
		&updatedAt,
		&settings.UpdatedBy,
	)
	if err != nil {
		return adminconfig.GlobalSettings{}, fmt.Errorf("get global settings: %w", err)
	}

	runtime, err := s.getRuntimeSettings(ctx)
	if err != nil {
		return adminconfig.GlobalSettings{}, err
	}
	settings.Runtime = runtime
	settings.ImageRecognitionEnabled = imageRecognitionEnabled == 1
	settings.DescribeImagesBeforeDeciding = describeImagesBeforeDeciding == 1
	settings.ScheduledTasksEnabled = scheduledTasksEnabled == 1

	settings.DefaultAutoSummaryEnabled = defaultAutoSummaryEnabled == 1
	settings.ShowReplyPreviews = showReplyPreviews == 1
	settings.KeepToolHistory = keepToolHistory == 1
	settings.WebSearchEnabled = webSearchEnabled == 1
	settings.ImageGenerationEnabled = imageGenerationEnabled == 1
	settings.UpdatedAt = parseSQLiteTime(updatedAt)

	return settings, nil
}

func (s *Store) SetGlobalField(ctx context.Context, field, value string, actorID int64) error {
	column, transformed, err := globalFieldAssignment(field, value)
	if err != nil {
		return err
	}

	query, err := globalFieldUpdateQuery(column)
	if err != nil {
		return err
	}

	_, err = s.db.ExecContext(ctx, query, transformed, actorID)
	if err != nil {
		return fmt.Errorf("set global field %s: %w", field, err)
	}

	return nil
}

// chatSettingsColumns lists the chat_settings columns scanChatSettings reads.
const chatSettingsColumns = `chat_id, character_name, language, gender, interactivity_mode, auto_summary_enabled,
       preview_mode, keep_tool_history, web_search_enabled, chat_model, systemone_model, interaction_profile,
       decision_instructions, image_generation_enabled, url_fetch_policy, image_recognition_enabled,
       describe_images_before_deciding, scheduled_tasks_enabled, updated_at, updated_by`

// rowScanner is the Scan method of *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

// scanChatSettings reads one chatSettingsColumns row.
func scanChatSettings(row rowScanner) (adminconfig.ChatSettings, error) {
	var settings adminconfig.ChatSettings
	var characterName string
	var language string
	var gender string
	var interactivity string
	var autoSummaryEnabled sql.NullInt64
	var keepToolHistory sql.NullInt64
	var webSearchEnabled sql.NullInt64
	var imageGenerationEnabled sql.NullInt64
	var imageRecognitionEnabled sql.NullInt64
	var describeImagesBeforeDeciding sql.NullInt64
	var scheduledTasksEnabled sql.NullInt64
	var updatedAt string

	err := row.Scan(
		&settings.ChatID,
		&characterName,
		&language,
		&gender,
		&interactivity,
		&autoSummaryEnabled,
		&settings.PreviewMode,
		&keepToolHistory,
		&webSearchEnabled,
		&settings.ChatModel,
		&settings.SystemOneModel,
		&settings.InteractionProfile,
		&settings.DecisionInstructions,
		&imageGenerationEnabled,
		&settings.URLFetchPolicy,
		&imageRecognitionEnabled,
		&describeImagesBeforeDeciding,
		&scheduledTasksEnabled,
		&updatedAt,
		&settings.UpdatedBy,
	)
	if err != nil {
		return adminconfig.ChatSettings{}, err
	}

	settings.CharacterName = characterName
	settings.Language = language
	settings.Gender = gender
	settings.InteractivityMode = adminconfig.InteractivityMode(interactivity)
	settings.HasInteractivity = interactivity != ""
	if autoSummaryEnabled.Valid {
		v := autoSummaryEnabled.Int64 == 1
		settings.AutoSummaryEnabled = &v
	}
	settings.HasPreviewMode = settings.PreviewMode != ""
	if keepToolHistory.Valid {
		v := keepToolHistory.Int64 == 1
		settings.KeepToolHistory = &v
	}
	if webSearchEnabled.Valid {
		v := webSearchEnabled.Int64 == 1
		settings.WebSearchEnabled = &v
	}
	if imageGenerationEnabled.Valid {
		v := imageGenerationEnabled.Int64 == 1
		settings.ImageGenerationEnabled = &v
	}
	if imageRecognitionEnabled.Valid {
		v := imageRecognitionEnabled.Int64 == 1
		settings.ImageRecognitionEnabled = &v
	}
	if describeImagesBeforeDeciding.Valid {
		v := describeImagesBeforeDeciding.Int64 == 1
		settings.DescribeImagesBeforeDeciding = &v
	}
	if scheduledTasksEnabled.Valid {
		v := scheduledTasksEnabled.Int64 == 1
		settings.ScheduledTasksEnabled = &v
	}
	settings.UpdatedAt = parseSQLiteTime(updatedAt)

	return settings, nil
}

func (s *Store) GetChatSettings(ctx context.Context, chatID int64) (adminconfig.ChatSettings, bool, error) {
	settings, err := scanChatSettings(s.db.QueryRowContext(ctx, `SELECT `+chatSettingsColumns+` FROM chat_settings WHERE chat_id = ?`, chatID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return adminconfig.ChatSettings{}, false, nil
		}

		return adminconfig.ChatSettings{}, false, fmt.Errorf("get chat settings: %w", err)
	}

	return settings, true, nil
}

// bootstrapChatSettingsQuery creates the chat's override row, all fields
// inheriting, when it does not exist yet.
const bootstrapChatSettingsQuery = `
INSERT INTO chat_settings(chat_id, character_name, language, gender, interactivity_mode, auto_summary_enabled, preview_mode, keep_tool_history, updated_at, updated_by)
VALUES(?, '', '', '', '', NULL, '', NULL, CURRENT_TIMESTAMP, ?)
ON CONFLICT(chat_id) DO NOTHING
`

func (s *Store) SetChatField(ctx context.Context, chatID int64, field, value string, actorID int64) error {
	column, transformed, err := chatFieldAssignment(field, value)
	if err != nil {
		return err
	}

	if _, err := s.db.ExecContext(ctx, bootstrapChatSettingsQuery, chatID, actorID); err != nil {
		return fmt.Errorf("bootstrap chat settings: %w", err)
	}

	query, err := chatFieldUpdateQuery(column)
	if err != nil {
		return err
	}

	_, err = s.db.ExecContext(ctx, query, transformed, actorID, chatID)
	if err != nil {
		return fmt.Errorf("set chat field %s: %w", field, err)
	}

	return nil
}

func (s *Store) ClearChatField(ctx context.Context, chatID int64, field string, actorID int64) error {
	if field == "all" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM chat_settings WHERE chat_id = ?`, chatID)
		if err != nil {
			return fmt.Errorf("clear chat settings: %w", err)
		}

		return nil
	}

	if field == adminconfig.ClearAllExceptInstructions {
		// Each column goes back to its chatFieldClearValue.
		_, err := s.db.ExecContext(ctx, `
UPDATE chat_settings SET
	character_name = '', language = '', gender = '', interactivity_mode = '',
	auto_summary_enabled = NULL, preview_mode = '', keep_tool_history = NULL,
	web_search_enabled = NULL, image_generation_enabled = NULL, image_recognition_enabled = NULL,
	describe_images_before_deciding = NULL, scheduled_tasks_enabled = NULL, url_fetch_policy = '',
	chat_model = '', systemone_model = '', interaction_profile = '',
	updated_at = CURRENT_TIMESTAMP, updated_by = ?
WHERE chat_id = ?
`, actorID, chatID)
		if err != nil {
			return fmt.Errorf("clear chat settings keeping instructions: %w", err)
		}

		return nil
	}

	column, value, err := chatFieldClearValue(field)
	if err != nil {
		return err
	}

	query, err := chatFieldUpdateQuery(column)
	if err != nil {
		return err
	}

	_, err = s.db.ExecContext(ctx, query, value, actorID, chatID)
	if err != nil {
		return fmt.Errorf("clear chat field %s: %w", field, err)
	}

	return nil
}

func (s *Store) GetPromptTemplate(ctx context.Context, feature adminconfig.PromptFeature, chatID int64) (string, bool, error) {
	scopeType := "global"
	scopeID := int64(0)
	if chatID != 0 {
		scopeType = "chat"
		scopeID = chatID
	}

	var body string
	err := s.db.QueryRowContext(ctx, `
SELECT template_text
FROM prompt_templates
WHERE scope_type = ? AND scope_id = ? AND feature = ?
`, scopeType, scopeID, feature).Scan(&body)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}

		return "", false, fmt.Errorf("get prompt template: %w", err)
	}

	return body, true, nil
}

func (s *Store) SetPromptTemplate(ctx context.Context, feature adminconfig.PromptFeature, chatID int64, body string, actorID int64) error {
	scopeType := "global"
	scopeID := int64(0)
	if chatID != 0 {
		scopeType = "chat"
		scopeID = chatID
	}

	_, err := s.db.ExecContext(ctx, `
INSERT INTO prompt_templates(scope_type, scope_id, feature, template_text, updated_at, updated_by)
VALUES(?, ?, ?, ?, CURRENT_TIMESTAMP, ?)
ON CONFLICT(scope_type, scope_id, feature)
DO UPDATE SET template_text = excluded.template_text, updated_at = CURRENT_TIMESTAMP, updated_by = excluded.updated_by
`, scopeType, scopeID, feature, body, actorID)
	if err != nil {
		return fmt.Errorf("set prompt template: %w", err)
	}

	return nil
}

func (s *Store) ClearPromptTemplate(ctx context.Context, feature adminconfig.PromptFeature, chatID int64) error {
	scopeType := "global"
	scopeID := int64(0)
	if chatID != 0 {
		scopeType = "chat"
		scopeID = chatID
	}

	_, err := s.db.ExecContext(ctx, `
DELETE FROM prompt_templates
WHERE scope_type = ? AND scope_id = ? AND feature = ?
`, scopeType, scopeID, feature)
	if err != nil {
		return fmt.Errorf("clear prompt template: %w", err)
	}

	return nil
}

func (s *Store) UpsertChatCatalog(ctx context.Context, entry adminconfig.ChatCatalogEntry) error {
	if entry.FirstSeenAt.IsZero() {
		entry.FirstSeenAt = time.Now().UTC()
	}
	if entry.LastSeenAt.IsZero() {
		entry.LastSeenAt = entry.FirstSeenAt
	}

	_, err := s.db.ExecContext(ctx, `
INSERT INTO chat_catalog(chat_id, chat_type, title, username, display_name, first_seen_at, last_seen_at)
VALUES(?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(chat_id)
DO UPDATE SET
  chat_type = excluded.chat_type,
  title = excluded.title,
  username = excluded.username,
  display_name = excluded.display_name,
  last_seen_at = excluded.last_seen_at
`, entry.ChatID, entry.ChatType, entry.Title, entry.Username, entry.DisplayName, formatSQLiteTime(entry.FirstSeenAt), formatSQLiteTime(entry.LastSeenAt))
	if err != nil {
		return fmt.Errorf("upsert chat catalog: %w", err)
	}

	return nil
}

func (s *Store) ListChats(ctx context.Context) ([]adminconfig.ChatCatalogEntry, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT chat_id, chat_type, title, username, display_name, first_seen_at, last_seen_at
FROM chat_catalog
ORDER BY last_seen_at DESC, chat_id ASC
`)
	if err != nil {
		return nil, fmt.Errorf("list chats: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var result []adminconfig.ChatCatalogEntry
	for rows.Next() {
		var entry adminconfig.ChatCatalogEntry
		var firstSeen string
		var lastSeen string
		if err := rows.Scan(&entry.ChatID, &entry.ChatType, &entry.Title, &entry.Username, &entry.DisplayName, &firstSeen, &lastSeen); err != nil {
			return nil, fmt.Errorf("scan chat catalog: %w", err)
		}
		entry.FirstSeenAt = parseSQLiteTime(firstSeen)
		entry.LastSeenAt = parseSQLiteTime(lastSeen)
		result = append(result, entry)
	}

	return result, rows.Err()
}

func (s *Store) GetAccessPolicy(ctx context.Context) (adminconfig.AccessPolicy, error) {
	var policy string
	err := s.db.QueryRowContext(ctx, `SELECT access_policy FROM global_settings WHERE id = 1`).Scan(&policy)
	if err != nil {
		return adminconfig.AccessPolicyAllowlist, fmt.Errorf("get access policy: %w", err)
	}

	return adminconfig.AccessPolicy(policy), nil
}

func (s *Store) SetAccessPolicy(ctx context.Context, policy adminconfig.AccessPolicy, actorID int64) error {
	if !adminconfig.IsValidAccessPolicy(policy) {
		return fmt.Errorf("unsupported access policy %q", policy)
	}

	_, err := s.db.ExecContext(ctx, `
UPDATE global_settings SET access_policy = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1
`, string(policy), actorID)
	if err != nil {
		return fmt.Errorf("set access policy: %w", err)
	}

	return nil
}

func (s *Store) AddWhitelistChat(ctx context.Context, chatID int64, actorID int64) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO chat_whitelist(chat_id, added_at, added_by)
VALUES(?, CURRENT_TIMESTAMP, ?)
ON CONFLICT(chat_id) DO UPDATE SET added_at = CURRENT_TIMESTAMP, added_by = excluded.added_by
`, chatID, actorID)
	if err != nil {
		return fmt.Errorf("add whitelist chat: %w", err)
	}

	return nil
}

func (s *Store) RemoveWhitelistChat(ctx context.Context, chatID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM chat_whitelist WHERE chat_id = ?`, chatID)
	if err != nil {
		return fmt.Errorf("remove whitelist chat: %w", err)
	}

	return nil
}

func (s *Store) ListWhitelistChats(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT chat_id FROM chat_whitelist ORDER BY chat_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list whitelist chats: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var result []int64
	for rows.Next() {
		var chatID int64
		if err := rows.Scan(&chatID); err != nil {
			return nil, fmt.Errorf("scan whitelist chat: %w", err)
		}
		result = append(result, chatID)
	}

	return result, rows.Err()
}

func (s *Store) ListWhitelistEntries(ctx context.Context) ([]adminconfig.WhitelistEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT chat_id, added_at, added_by FROM chat_whitelist ORDER BY chat_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list whitelist entries: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var result []adminconfig.WhitelistEntry
	for rows.Next() {
		var entry adminconfig.WhitelistEntry
		var addedAt string
		if err := rows.Scan(&entry.ChatID, &addedAt, &entry.AddedBy); err != nil {
			return nil, fmt.Errorf("scan whitelist entry: %w", err)
		}
		entry.AddedAt = parseSQLiteTime(addedAt)
		result = append(result, entry)
	}

	return result, rows.Err()
}

func (s *Store) IsChatWhitelisted(ctx context.Context, chatID int64) (bool, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM chat_whitelist WHERE chat_id = ?`, chatID).Scan(&count); err != nil {
		return false, fmt.Errorf("check whitelist chat: %w", err)
	}

	return count > 0, nil
}
