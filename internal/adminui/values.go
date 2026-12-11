package adminui

import (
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
	return adminconfig.GlobalFieldValue(settings, spec.Name)
}
