package adminui

import (
	"strconv"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// clearLabel is the button that clears a selected global model: models
// with a named fallback state say what they reset to, the others just
// clear.
func clearLabel(field string) string {
	switch field {
	case "image_generation_model":
		return "↺ Reset to default (none)"
	case "systemone_model":
		return "↺ Reset to default (unconfigured)"
	default:
		return "✕ Clear"
	}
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
	case "describe_images_before_deciding":
		return strconv.FormatBool(settings.DescribeImagesBeforeDeciding)
	default:
		value, _ := settings.RuntimeOrDefault().FieldValue(spec.Name)

		return value
	}
}
