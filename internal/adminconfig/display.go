package adminconfig

// UnsetValue renders a setting with no value.
const UnsetValue = "—"

// DisplayValue renders one value for display: enum labels, formatted
// numbers, and what an unset value means. Every screen of every admin UI
// shows values through it, so raw storage values never appear.
func DisplayValue(spec FieldSpec, raw string) string {
	switch spec.Kind {
	case KindBool, KindBoolTriState:
		if raw == "true" {
			return "On"
		}

		return "Off"
	case KindEnum:
		if raw == "" && IsProfileField(spec.Name) {
			// An empty profile means the non-interactive default everywhere.
			raw = string(ProfileNonInteractive)
		}
		if raw == "" {
			return UnsetValue
		}

		return spec.EnumLabel(raw)
	case KindInt, KindDuration, KindByteSize, KindList:
		return spec.FormatValue(raw)
	case KindString:
	}

	if raw != "" {
		return raw
	}
	switch spec.Name {
	case "chat_model":
		return "⚠️ none selected"
	case "summarize_model", "image_recognition_model":
		return "the chat model"
	case "image_generation_model":
		return "none"
	case systemOneModelName:
		return "unconfigured"
	default:
		return UnsetValue
	}
}

// IsProfileField reports whether a field holds an interaction profile, where
// an empty value means the non-interactive default.
func IsProfileField(name string) bool {
	return name == "interaction_profile" || name == "default_interaction_profile"
}
