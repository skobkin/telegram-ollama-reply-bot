package sqlite

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

func globalFieldAssignment(field, value string) (string, any, error) {
	switch field {
	case "character_name":
		return "character_name", value, nil
	case "language":
		return "language", value, nil
	case "gender":
		return "gender", value, nil
	case "default_interactivity_mode":
		mode := adminconfig.InteractivityMode(value)
		if !isValidInteractivityMode(mode) {
			return "", nil, fmt.Errorf("unsupported interactivity mode %q; supported values: %s", value, formatInteractivityModes())
		}

		return "default_interactivity_mode", string(mode), nil
	case "default_auto_summary_enabled":
		parsed, err := parseBoolValue(value)

		return "default_auto_summary_enabled", boolToSQLite(parsed), err
	case "show_reply_previews":
		parsed, err := parseBoolValue(value)

		return "show_reply_previews", boolToSQLite(parsed), err
	case "default_preview_mode":
		mode := adminconfig.PreviewMode(value)
		if !isValidGlobalPreviewMode(mode) {
			return "", nil, fmt.Errorf("unsupported preview mode %q; supported values: %s", value, formatGlobalPreviewModes())
		}

		return "default_preview_mode", string(mode), nil
	case "stale_message_age":
		if !adminconfig.IsValidStaleMessageAge(value) {
			return "", nil, fmt.Errorf("unsupported stale message age %q; supported values: %v", value, adminconfig.StaleMessageAges())
		}

		return "stale_message_age", value, nil
	case "keep_tool_history":
		parsed, err := parseBoolValue(value)

		return "keep_tool_history", boolToSQLite(parsed), err
	case "web_search_enabled":
		parsed, err := parseBoolValue(value)

		return "web_search_enabled", boolToSQLite(parsed), err
	case "url_fetch_policy":
		return urlFetchPolicyAssignment(value)
	case "image_generation_enabled":
		parsed, err := parseBoolValue(value)

		return "image_generation_enabled", boolToSQLite(parsed), err
	case "chat_model", "summarize_model", "image_recognition_model", "image_generation_model", "systemone_model", "decision_instructions":
		// Plain string fields, including the explicit empty value written by
		// ClearGlobalSetting: unset semantics live in the caller, the column
		// stores '' verbatim.
		return field, value, nil
	case "default_interaction_profile":
		profile := adminconfig.InteractionProfile(value)
		if value != "" && !isValidInteractionProfile(profile) {
			return "", nil, fmt.Errorf("unsupported interaction profile %q; supported values: %s", value, formatInteractionProfiles())
		}

		return "default_interaction_profile", string(profile), nil
	case "image_recognition_enabled":
		parsed, err := parseBoolValue(value)

		return "image_recognition_enabled", boolToSQLite(parsed), err
	case "describe_images_before_deciding":
		parsed, err := parseBoolValue(value)

		return "describe_images_before_deciding", boolToSQLite(parsed), err
	case "scheduled_tasks_enabled":
		parsed, err := parseBoolValue(value)

		return "scheduled_tasks_enabled", boolToSQLite(parsed), err
	default:
		column, stored, ok, err := runtimeAssignment(field, value)
		if ok {
			return column, stored, err
		}

		return "", nil, fmt.Errorf("unsupported global field %q", field)
	}
}

func chatFieldAssignment(field, value string) (string, any, error) {
	switch field {
	case "character_name":
		return "character_name", value, nil
	case "language":
		return "language", value, nil
	case "gender":
		return "gender", value, nil
	case "interactivity_mode":
		mode := adminconfig.InteractivityMode(value)
		if !isValidInteractivityMode(mode) {
			return "", nil, fmt.Errorf("unsupported interactivity mode %q; supported values: %s", value, formatInteractivityModes())
		}

		return "interactivity_mode", string(mode), nil
	case "auto_summary_enabled":
		parsed, err := parseBoolValue(value)

		return "auto_summary_enabled", boolToSQLite(parsed), err
	case "preview_mode":
		mode := adminconfig.PreviewMode(value)
		if !isValidPreviewMode(mode) {
			return "", nil, fmt.Errorf("unsupported preview mode %q; supported values: %s", value, formatPreviewModes())
		}

		return "preview_mode", string(mode), nil
	case "keep_tool_history":
		parsed, err := parseBoolValue(value)

		return "keep_tool_history", boolToSQLite(parsed), err
	case "web_search_enabled":
		parsed, err := parseBoolValue(value)

		return "web_search_enabled", boolToSQLite(parsed), err
	case "url_fetch_policy":
		return urlFetchPolicyAssignment(value)
	case "image_generation_enabled":
		parsed, err := parseBoolValue(value)

		return "image_generation_enabled", boolToSQLite(parsed), err
	case "image_recognition_enabled":
		parsed, err := parseBoolValue(value)

		return "image_recognition_enabled", boolToSQLite(parsed), err
	case "describe_images_before_deciding":
		parsed, err := parseBoolValue(value)

		return "describe_images_before_deciding", boolToSQLite(parsed), err
	case "scheduled_tasks_enabled":
		parsed, err := parseBoolValue(value)

		return "scheduled_tasks_enabled", boolToSQLite(parsed), err
	case "chat_model", "systemone_model", "decision_instructions":
		return field, value, nil
	case "interaction_profile":
		profile := adminconfig.InteractionProfile(value)
		if value != "" && !isValidInteractionProfile(profile) {
			return "", nil, fmt.Errorf("unsupported interaction profile %q; supported values: %s", value, formatInteractionProfiles())
		}

		return "interaction_profile", string(profile), nil
	default:
		return "", nil, fmt.Errorf("unsupported chat field %q", field)
	}
}

func chatFieldClearValue(field string) (string, any, error) {
	switch field {
	case "character_name":
		return "character_name", "", nil
	case "language":
		return "language", "", nil
	case "gender":
		return "gender", "", nil
	case "interactivity_mode":
		return "interactivity_mode", "", nil
	case "auto_summary_enabled":
		return "auto_summary_enabled", nil, nil
	case "preview_mode":
		return "preview_mode", "", nil
	case "keep_tool_history":
		return "keep_tool_history", nil, nil
	case "web_search_enabled":
		return "web_search_enabled", nil, nil
	case "url_fetch_policy":
		return "url_fetch_policy", "", nil
	case "image_generation_enabled":
		return "image_generation_enabled", nil, nil
	case "image_recognition_enabled":
		return "image_recognition_enabled", nil, nil
	case "describe_images_before_deciding":
		return "describe_images_before_deciding", nil, nil
	case "scheduled_tasks_enabled":
		return "scheduled_tasks_enabled", nil, nil
	case "chat_model", "systemone_model", "interaction_profile", "decision_instructions":
		return field, "", nil
	default:
		return "", nil, fmt.Errorf("unsupported chat field %q", field)
	}
}

// urlFetchPolicyAssignment validates a URL fetch policy for either scope.
// Inheriting is done by clearing the chat override, never by storing "".
func urlFetchPolicyAssignment(value string) (string, any, error) {
	if !adminconfig.IsValidURLFetchPolicy(adminconfig.URLFetchPolicy(value)) {
		return "", nil, fmt.Errorf("unsupported URL fetch policy %q; supported values: %v", value, adminconfig.URLFetchPolicies())
	}

	return "url_fetch_policy", value, nil
}

func parseBoolValue(value string) (bool, error) {
	parsed, err := strconv.ParseBool(strings.ToLower(strings.TrimSpace(value)))
	if err != nil {
		return false, fmt.Errorf("parse bool value %q: %w", value, err)
	}

	return parsed, nil
}

func boolToSQLite(v bool) int {
	if v {
		return 1
	}

	return 0
}

func isValidInteractivityMode(mode adminconfig.InteractivityMode) bool {
	for _, supported := range adminconfig.InteractivityModes() {
		if mode == supported {
			return true
		}
	}

	return false
}

// isValidInteractionProfile accepts the built-in profiles and the shape of a
// custom profile ID (#163). Whether the custom profile exists is checked by
// adminconfig.Service under its write lock, before the write reaches here.
func isValidInteractionProfile(profile adminconfig.InteractionProfile) bool {
	return adminconfig.IsValidInteractionProfile(profile) || adminconfig.IsCustomProfileID(profile)
}

func formatInteractionProfiles() string {
	profiles := make([]string, 0, len(adminconfig.InteractionProfiles()))
	for _, profile := range adminconfig.InteractionProfiles() {
		profiles = append(profiles, string(profile))
	}

	return strings.Join(profiles, ", ")
}

func formatInteractivityModes() string {
	modes := make([]string, 0, len(adminconfig.InteractivityModes()))
	for _, mode := range adminconfig.InteractivityModes() {
		modes = append(modes, string(mode))
	}

	return strings.Join(modes, ", ")
}

func isValidPreviewMode(mode adminconfig.PreviewMode) bool {
	return adminconfig.IsValidPreviewMode(mode)
}

func isValidGlobalPreviewMode(mode adminconfig.PreviewMode) bool {
	return adminconfig.IsValidGlobalPreviewMode(mode)
}

func formatPreviewModes() string {
	return formatModeList(adminconfig.PreviewModes())
}

func formatGlobalPreviewModes() string {
	return formatModeList(adminconfig.GlobalPreviewModes())
}

func formatModeList(modes []adminconfig.PreviewMode) string {
	formatted := make([]string, 0, len(modes))
	for _, mode := range modes {
		formatted = append(formatted, string(mode))
	}

	return strings.Join(formatted, ", ")
}

func globalFieldUpdateQuery(column string) (string, error) {
	switch column {
	case "character_name":
		return `UPDATE global_settings SET character_name = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "language":
		return `UPDATE global_settings SET language = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "gender":
		return `UPDATE global_settings SET gender = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "default_interactivity_mode":
		return `UPDATE global_settings SET default_interactivity_mode = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "default_auto_summary_enabled":
		return `UPDATE global_settings SET default_auto_summary_enabled = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "show_reply_previews":
		return `UPDATE global_settings SET show_reply_previews = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "default_preview_mode":
		return `UPDATE global_settings SET default_preview_mode = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "keep_tool_history":
		return `UPDATE global_settings SET keep_tool_history = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "web_search_enabled":
		return `UPDATE global_settings SET web_search_enabled = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "stale_message_age":
		return `UPDATE global_settings SET stale_message_age = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "url_fetch_policy":
		return `UPDATE global_settings SET url_fetch_policy = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "image_generation_enabled":
		return `UPDATE global_settings SET image_generation_enabled = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "image_generation_model":
		return `UPDATE global_settings SET image_generation_model = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "chat_model":
		return `UPDATE global_settings SET chat_model = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "summarize_model":
		return `UPDATE global_settings SET summarize_model = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "image_recognition_model":
		return `UPDATE global_settings SET image_recognition_model = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "systemone_model":
		return `UPDATE global_settings SET systemone_model = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "default_interaction_profile":
		return `UPDATE global_settings SET default_interaction_profile = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "decision_instructions":
		return `UPDATE global_settings SET decision_instructions = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "image_recognition_enabled":
		return `UPDATE global_settings SET image_recognition_enabled = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "describe_images_before_deciding":
		return `UPDATE global_settings SET describe_images_before_deciding = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	case "scheduled_tasks_enabled":
		return `UPDATE global_settings SET scheduled_tasks_enabled = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
	default:
		// Runtime columns come from the fixed spec table (isRuntimeColumn is
		// the whitelist), so the name is safe to place in the statement.
		if isRuntimeColumn(column) {
			return `UPDATE global_settings SET ` + column + ` = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE id = 1`, nil
		}

		return "", fmt.Errorf("unsupported global column %q", column)
	}
}

func chatFieldUpdateQuery(column string) (string, error) {
	switch column {
	case "character_name":
		return `UPDATE chat_settings SET character_name = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	case "language":
		return `UPDATE chat_settings SET language = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	case "gender":
		return `UPDATE chat_settings SET gender = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	case "interactivity_mode":
		return `UPDATE chat_settings SET interactivity_mode = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	case "auto_summary_enabled":
		return `UPDATE chat_settings SET auto_summary_enabled = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	case "preview_mode":
		return `UPDATE chat_settings SET preview_mode = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	case "keep_tool_history":
		return `UPDATE chat_settings SET keep_tool_history = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	case "web_search_enabled":
		return `UPDATE chat_settings SET web_search_enabled = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	case "url_fetch_policy":
		return `UPDATE chat_settings SET url_fetch_policy = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	case "image_generation_enabled":
		return `UPDATE chat_settings SET image_generation_enabled = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	case "image_recognition_enabled":
		return `UPDATE chat_settings SET image_recognition_enabled = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	case "describe_images_before_deciding":
		return `UPDATE chat_settings SET describe_images_before_deciding = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	case "scheduled_tasks_enabled":
		return `UPDATE chat_settings SET scheduled_tasks_enabled = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	case "chat_model":
		return `UPDATE chat_settings SET chat_model = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	case "systemone_model":
		return `UPDATE chat_settings SET systemone_model = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	case "interaction_profile":
		return `UPDATE chat_settings SET interaction_profile = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	case "decision_instructions":
		return `UPDATE chat_settings SET decision_instructions = ?, updated_at = CURRENT_TIMESTAMP, updated_by = ? WHERE chat_id = ?`, nil
	default:
		return "", fmt.Errorf("unsupported chat column %q", column)
	}
}

func formatSQLiteTime(ts time.Time) string {
	return ts.UTC().Format(time.RFC3339)
}

func parseSQLiteTime(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	if ts, err := time.Parse(time.RFC3339, raw); err == nil {
		return ts
	}
	if ts, err := time.Parse("2006-01-02 15:04:05", raw); err == nil {
		return ts.UTC()
	}

	return time.Time{}
}

// nullableSQLiteTime stores a zero time as NULL, for optional timestamp columns.
func nullableSQLiteTime(ts time.Time) any {
	if ts.IsZero() {
		return nil
	}

	return formatSQLiteTime(ts)
}
