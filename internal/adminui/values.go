package adminui

import (
	"strconv"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// unsetValue renders a setting with no value.
const unsetValue = "—"

// formatValue renders a stored settings value for the admin: every screen
// shows values through it, so raw storage values never appear. envDefaults
// maps a model field to the model its environment route resolves to.
func formatValue(spec adminconfig.FieldSpec, raw string, envDefaults map[string]string) string {
	switch spec.Kind {
	case adminconfig.KindBool, adminconfig.KindBoolTriState:
		if raw == "true" {
			return "On"
		}

		return "Off"
	case adminconfig.KindEnum:
		if raw == "" && isProfileField(spec.Name) {
			// An empty profile means the non-interactive default everywhere.
			raw = string(adminconfig.ProfileNonInteractive)
		}
		if raw == "" {
			return unsetValue
		}

		return spec.EnumLabel(raw)
	case adminconfig.KindInt, adminconfig.KindDuration, adminconfig.KindByteSize, adminconfig.KindList:
		return spec.FormatValue(raw)
	case adminconfig.KindString:
	}

	if raw != "" {
		return raw
	}
	switch spec.Name {
	case "chat_model", "summarize_model", "image_recognition_model":
		if model := envDefaults[spec.Name]; model != "" {
			return "ENV default: " + model
		}

		return "ENV default"
	case "image_generation_model":
		return "none"
	case "systemone_model":
		return "unconfigured"
	default:
		return unsetValue
	}
}

// defaultName names what a clearable global model falls back to.
func defaultName(field string, envDefaults map[string]string) string {
	switch field {
	case "image_generation_model":
		return "none"
	case "systemone_model":
		return "unconfigured"
	}
	if model := envDefaults[field]; model != "" {
		return model
	}

	return "ENV route"
}

func isProfileField(name string) bool {
	return name == "interaction_profile" || name == "default_interaction_profile"
}

// globalSettingsValue returns the stored (raw) global value of one field.
func globalSettingsValue(settings adminconfig.GlobalSettings, spec adminconfig.FieldSpec) string {
	switch spec.Name {
	case "character_name":
		return settings.CharacterName
	case "language":
		return settings.Language
	case "gender":
		return settings.Gender
	case "default_interactivity_mode":
		return string(settings.DefaultInteractivityMode)
	case "default_auto_summary_enabled":
		return strconv.FormatBool(settings.DefaultAutoSummaryEnabled)
	case "show_reply_previews":
		return strconv.FormatBool(settings.ShowReplyPreviews)
	case "default_preview_mode":
		return string(settings.DefaultPreviewMode)
	case "keep_tool_history":
		return strconv.FormatBool(settings.KeepToolHistory)
	case "web_search_enabled":
		return strconv.FormatBool(settings.WebSearchEnabled)
	case "url_fetch_policy":
		return string(settings.URLFetchPolicy)
	case "image_generation_enabled":
		return strconv.FormatBool(settings.ImageGenerationEnabled)
	case "chat_model":
		return settings.ChatModel
	case "summarize_model":
		return settings.SummarizeModel
	case "image_recognition_model":
		return settings.ImageRecognitionModel
	case "image_generation_model":
		return settings.ImageGenerationModel
	case "systemone_model":
		return settings.SystemOneModel
	case "default_interaction_profile":
		return string(settings.DefaultInteractionProfile)
	case "decision_instructions":
		return settings.DecisionInstructions
	case "image_recognition_enabled":
		return strconv.FormatBool(settings.ImageRecognitionEnabled)
	default:
		value, _ := settings.RuntimeOrDefault().FieldValue(spec.Name)

		return value
	}
}
