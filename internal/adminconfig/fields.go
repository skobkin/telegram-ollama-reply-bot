package adminconfig

import (
	"fmt"
	"strconv"
	"strings"
)

// FieldKind classifies how a settings field is edited and validated.
type FieldKind int

const (
	// KindString is a free-form text field. Most instances are single-line;
	// decision_instructions may span multiple lines and is edited through a
	// multi-line pending input in the UI.
	KindString FieldKind = iota
	// KindBool is a global boolean field with On/Off states only.
	KindBool
	// KindBoolTriState is a chat boolean field that may additionally inherit
	// the global value (inherit clears the override in storage).
	KindBoolTriState
	// KindEnum is a field restricted to a fixed set of supported values.
	KindEnum
	// KindInt is a whole number within [Min, Max], stored in decimal.
	KindInt
	// KindDuration is a Go duration within [Min, Max] milliseconds, stored in
	// its compact form ("30s", "1m30s", "12h").
	KindDuration
	// KindByteSize is a byte count within [Min, Max], stored in decimal and
	// entered as a number with an optional B, KiB or MiB suffix.
	KindByteSize
	// KindList is an ordered subset of Enum, stored comma-separated without
	// spaces. It must hold at least MinItems entries.
	KindList
)

// EnumOption is one selectable value of a KindEnum field.
type EnumOption struct {
	Value string
	Label string
}

// FieldSpec is metadata for one editable settings field. Specs are pure
// domain data: they carry no Telegram-specific encoding (callback codes and
// short button identifiers live in the UI layer).
//
// access_policy deliberately has no FieldSpec: it is not an ordinary settings
// field and may only be written through Service.SetAccessPolicy, which the
// admin UI guards behind an explicit confirmation.
type FieldSpec struct {
	// Name is the storage field name, e.g. "language".
	Name string
	// Label is a human-readable label for screens.
	Label string
	Kind  FieldKind
	// Enum lists the supported values of a KindEnum field.
	Enum []EnumOption
	// MaxLen is the byte limit for KindString input (0 means unlimited).
	MaxLen int
	// Clearable marks global string fields where an explicit empty value is
	// meaningful (model selections cleared back to unset,
	// decision instructions cleared). Clearable fields are emptied through
	// Service.ClearGlobalSetting instead of a normal set; non-clearable
	// fields have no global unset.
	Clearable bool
	// Multiline marks string fields whose values may span multiple lines.
	// It only shapes the input prompt wording; parsing and storage accept
	// multi-line values regardless.
	Multiline bool
	// Help says what the setting does; screens show it next to the value.
	Help string
	// Min and Max bound KindInt and KindByteSize values, and KindDuration
	// values in milliseconds.
	Min, Max int64
	// Unit names what a KindInt counts ("messages"); display only.
	Unit string
	// ZeroLabel names what a zero duration means ("Off"); display only.
	ZeroLabel string
	// Default is the canonical value a fresh installation starts with.
	Default string
	// Presets are canonical values offered as one-tap choices.
	Presets []string
	// MinItems is the smallest number of entries a KindList accepts.
	MinItems int
	// ASCIIOnly restricts a KindString to printable ASCII (header values).
	ASCIIOnly bool
}

// GlobalFieldSpecs describes the editable global settings fields.
func GlobalFieldSpecs() []FieldSpec {
	specs := []FieldSpec{
		{Name: "character_name", Label: "Character name", Kind: KindString, MaxLen: 128},
		{Name: "language", Label: "Language", Kind: KindString, MaxLen: 64},
		{Name: "gender", Label: "Gender", Kind: KindString, MaxLen: 64},
		{Name: "default_interactivity_mode", Label: "Interactivity mode", Kind: KindEnum, Enum: InteractivityEnumOptions()},
		{Name: "default_auto_summary_enabled", Label: "Auto summary", Kind: KindBool},
		{Name: "show_reply_previews", Label: "Show reply previews", Kind: KindBool},
		{Name: "default_preview_mode", Label: "Preview mode", Kind: KindEnum, Enum: GlobalPreviewModeEnumOptions()},
		{Name: "stale_message_age", Label: "Skip replies to messages older than", Kind: KindEnum, Enum: StaleMessageAgeEnumOptions(), Help: staleMessageAgeHelp},
		{Name: "keep_tool_history", Label: "Keep tool history", Kind: KindBool, Help: keepToolHistoryHelp},
		{Name: "web_search_enabled", Label: "Web search", Kind: KindBool, Help: webSearchHelp},
		{Name: "url_fetch_policy", Label: "URL fetching", Kind: KindEnum, Enum: URLFetchPolicyEnumOptions(), Help: urlFetchPolicyHelp},
		{Name: "image_generation_enabled", Label: "Image generation", Kind: KindBool, Help: imageGenerationHelp},
		{Name: "image_recognition_enabled", Label: "Image recognition", Kind: KindBool, Help: imageRecognitionHelp},
		{Name: "describe_images_before_deciding", Label: "Describe images before deciding", Kind: KindBool, Help: describeImagesBeforeDecidingHelp},
		{Name: "scheduled_tasks_enabled", Label: "Scheduled tasks", Kind: KindBool, Help: scheduledTasksHelp},
		{Name: "chat_model", Label: "Generation model", Kind: KindString, MaxLen: 128, Clearable: true},
		{Name: "summarize_model", Label: "Summarize model", Kind: KindString, MaxLen: 128, Clearable: true},
		{Name: "image_recognition_model", Label: "Image recognition model", Kind: KindString, MaxLen: 128, Clearable: true},
		{Name: "image_generation_model", Label: "Image generation model", Kind: KindString, MaxLen: 128, Clearable: true},
		{Name: "systemone_model", Label: "System One decision model", Kind: KindString, MaxLen: 128, Clearable: true},
		{Name: "default_interaction_profile", Label: "Interaction profile", Kind: KindEnum, Enum: InteractionProfileEnumOptions()},
		{Name: "decision_instructions", Label: "Decision instructions", Kind: KindString, MaxLen: 4000, Clearable: true, Multiline: true},
	}

	return append(specs, RuntimeFieldSpecs()...)
}

// Help texts shared by the global and chat specs of a setting.
const (
	keepToolHistoryHelp  = "Appends completed tool calls to replies while live previews are enabled."
	webSearchHelp        = "External search can consume paid provider resources. It applies only while a search provider is selected and has an API key."
	urlFetchPolicyHelp   = "Which links the model may open by itself, including feeds. Known links only means links from users' messages, web search results and the feed tools' results."
	imageGenerationHelp  = "Image generation is billed per image. It applies only while a generation backend and a generation model are configured."
	imageRecognitionHelp = "Describes images users send, so replies and decisions can take them into account. Off keeps images out of both."

	describeImagesBeforeDecidingHelp = "Whether the proactive decision may call the image recognizer. Off: the decision sees a description only if the image was already described and otherwise just knows a picture is attached; a reaction or reply still describes the pictures it answers. On: pictures are described first, so the decision sees them, at the cost of a vision request for each picture even when the bot then stays silent. History summaries describe images either way. Applies only while image recognition and a decision model are set."
	scheduledTasksHelp               = "Whether the bot may create scheduled tasks (prompts it runs on a schedule) and run the ones that exist. Off hides the tool; existing tasks are kept and skipped until it is turned back on."
	staleMessageAgeHelp              = "Messages that waited longer than this, for example while the bot was paused or offline, are saved to history but get no reply, reaction or summary. Old commands are ignored."
)

// ChatFieldSpecs describes the editable per-chat settings fields.
func ChatFieldSpecs() []FieldSpec {
	return []FieldSpec{
		{Name: "character_name", Label: "Character name", Kind: KindString, MaxLen: 128},
		{Name: "language", Label: "Language", Kind: KindString, MaxLen: 64},
		{Name: "gender", Label: "Gender", Kind: KindString, MaxLen: 64},
		{Name: "interactivity_mode", Label: "Interactivity mode", Kind: KindEnum, Enum: InteractivityEnumOptions()},
		{Name: "auto_summary_enabled", Label: "Auto summary", Kind: KindBoolTriState},
		{Name: "preview_mode", Label: "Preview mode", Kind: KindEnum, Enum: ChatPreviewModeEnumOptions()},
		{Name: "keep_tool_history", Label: "Keep tool history", Kind: KindBoolTriState, Help: keepToolHistoryHelp},
		{Name: "web_search_enabled", Label: "Web search", Kind: KindBoolTriState, Help: webSearchHelp},
		{Name: "url_fetch_policy", Label: "URL fetching", Kind: KindEnum, Enum: URLFetchPolicyEnumOptions(), Help: urlFetchPolicyHelp},
		{Name: "image_generation_enabled", Label: "Image generation", Kind: KindBoolTriState, Help: imageGenerationHelp},
		{Name: "image_recognition_enabled", Label: "Image recognition", Kind: KindBoolTriState, Help: imageRecognitionHelp},
		{Name: "describe_images_before_deciding", Label: "Describe images before deciding", Kind: KindBoolTriState, Help: describeImagesBeforeDecidingHelp},
		{Name: "scheduled_tasks_enabled", Label: "Scheduled tasks", Kind: KindBoolTriState, Help: scheduledTasksHelp},
		{Name: "chat_model", Label: "Generation model", Kind: KindString, MaxLen: 128},
		{Name: "systemone_model", Label: "System One decision model", Kind: KindString, MaxLen: 128},
		{Name: "interaction_profile", Label: "Interaction profile", Kind: KindEnum, Enum: InteractionProfileEnumOptions()},
		{Name: "decision_instructions", Label: "Decision instructions", Kind: KindString, MaxLen: 4000, Multiline: true},
	}
}

// InteractivityEnumOptions derives enum options from the supported
// interactivity modes so a new mode is picked up everywhere at once.
func InteractivityEnumOptions() []EnumOption {
	modes := InteractivityModes()
	options := make([]EnumOption, 0, len(modes))
	for _, mode := range modes {
		options = append(options, EnumOption{Value: string(mode), Label: InteractivityModeLabel(mode)})
	}

	return options
}

// ChatPreviewModeEnumOptions derives enum options from the supported
// per-chat preview modes (off/tools/all_tools; inherit is a separate
// clear-override action, mirroring the other inheritable chat fields).
func ChatPreviewModeEnumOptions() []EnumOption {
	modes := PreviewModes()
	options := make([]EnumOption, 0, len(modes))
	for _, mode := range modes {
		options = append(options, EnumOption{Value: string(mode), Label: PreviewModeLabel(mode)})
	}

	return options
}

// GlobalPreviewModeEnumOptions derives enum options from the supported
// global default preview modes (no off — the master switch governs that).
func GlobalPreviewModeEnumOptions() []EnumOption {
	modes := GlobalPreviewModes()
	options := make([]EnumOption, 0, len(modes))
	for _, mode := range modes {
		options = append(options, EnumOption{Value: string(mode), Label: PreviewModeLabel(mode)})
	}

	return options
}

// InteractionProfileEnumOptions derives enum options from the supported
// interaction profiles so a new profile is picked up everywhere at once.
func InteractionProfileEnumOptions() []EnumOption {
	profiles := InteractionProfiles()
	options := make([]EnumOption, 0, len(profiles))
	for _, profile := range profiles {
		options = append(options, EnumOption{Value: string(profile), Label: InteractionProfileLabel(profile)})
	}

	return options
}

// URLFetchPolicyEnumOptions derives enum options from the supported URL
// fetch policies, shared by the global default and the chat override.
func URLFetchPolicyEnumOptions() []EnumOption {
	policies := URLFetchPolicies()
	options := make([]EnumOption, 0, len(policies))
	for _, policy := range policies {
		options = append(options, EnumOption{Value: string(policy), Label: URLFetchPolicyLabel(policy)})
	}

	return options
}

// StaleMessageAgeEnumOptions derives enum options from the supported ages.
func StaleMessageAgeEnumOptions() []EnumOption {
	ages := StaleMessageAges()
	options := make([]EnumOption, 0, len(ages))
	for _, age := range ages {
		options = append(options, EnumOption{Value: string(age), Label: StaleMessageAgeLabel(age)})
	}

	return options
}

// ParseAndValidate validates raw UI input for the field and returns the
// canonical storage value. Strings are trimmed and must be non-empty within
// MaxLen; booleans accept strconv forms and canonicalize to "true"/"false";
// enums must match a supported value exactly (an interaction profile field
// also accepts the shape of a custom profile ID: whether the profile exists
// is the service's check). The special tri-state value
// "inherit" is intentionally not handled here: inheriting maps to clearing
// the override, which is a separate storage operation.
func (spec FieldSpec) ParseAndValidate(raw string) (string, error) {
	switch spec.Kind {
	case KindEnum:
		for _, option := range spec.Enum {
			if raw == option.Value {
				return raw, nil
			}
		}
		if IsProfileField(spec.Name) && IsCustomProfileID(InteractionProfile(raw)) {
			// Only the shape is checked here; the service checks that the
			// profile exists, under the write lock.
			return raw, nil
		}

		return "", fmt.Errorf("field %s: unsupported value %q; supported values: %s", spec.Name, raw, spec.supportedEnumValues())
	case KindBool, KindBoolTriState:
		parsed, err := strconv.ParseBool(strings.ToLower(strings.TrimSpace(raw)))
		if err != nil {
			return "", fmt.Errorf("field %s: %q is not a boolean value", spec.Name, raw)
		}

		return strconv.FormatBool(parsed), nil
	case KindString:
		value := strings.TrimSpace(raw)
		if value == "" {
			return "", fmt.Errorf("field %s: value must not be empty", spec.Name)
		}
		if spec.MaxLen > 0 && len(value) > spec.MaxLen {
			return "", fmt.Errorf("field %s: value exceeds %d bytes", spec.Name, spec.MaxLen)
		}
		if spec.ASCIIOnly && !isPrintableASCII(value) {
			return "", fmt.Errorf("field %s: only printable ASCII characters are allowed", spec.Name)
		}

		return value, nil
	case KindInt:
		return spec.parseInt(raw)
	case KindDuration:
		return spec.parseDuration(raw)
	case KindByteSize:
		return spec.parseByteSize(raw)
	case KindList:
		return spec.parseList(raw)
	default:
		return "", fmt.Errorf("field %s: unsupported field kind %d", spec.Name, spec.Kind)
	}
}

func (spec FieldSpec) supportedEnumValues() string {
	values := make([]string, 0, len(spec.Enum))
	for _, option := range spec.Enum {
		values = append(values, option.Value)
	}

	return strings.Join(values, ", ")
}

// EnumLabel returns the display label for a supported enum value, falling
// back to the raw value when unknown.
func (spec FieldSpec) EnumLabel(value string) string {
	for _, option := range spec.Enum {
		if option.Value == value {
			return option.Label
		}
	}
	if IsProfileField(spec.Name) && IsCustomProfileID(InteractionProfile(value)) {
		return customProfileLabel(InteractionProfile(value))
	}

	return value
}

// InteractivityModeLabel returns the full human-readable label of an
// interactivity mode, used in screen text.
func InteractivityModeLabel(mode InteractivityMode) string {
	switch mode {
	case InteractivityDisabled:
		return "Disabled (commands only)"
	case InteractivityMentionsOnly:
		return "Mentions only"
	case InteractivityMentionsReplies:
		return "Mentions and replies"
	default:
		return string(mode)
	}
}

// PreviewModeLabel returns the full human-readable label of a preview mode,
// used in screen text.
func PreviewModeLabel(mode PreviewMode) string {
	switch mode {
	case PreviewModeOff:
		return "Off (typing indicator)"
	case PreviewModeTools:
		return "Standard tools"
	case PreviewModeAllTools:
		return "All tools and durations"
	default:
		return string(mode)
	}
}

// PreviewModeShortLabel returns a compact label for inline buttons.
func PreviewModeShortLabel(mode PreviewMode) string {
	switch mode {
	case PreviewModeOff:
		return "Off"
	case PreviewModeTools:
		return "Tools"
	case PreviewModeAllTools:
		return "All tools"
	default:
		return string(mode)
	}
}

// URLFetchPolicyLabel returns the human-readable label of a URL fetch policy.
func URLFetchPolicyLabel(policy URLFetchPolicy) string {
	switch policy {
	case URLFetchUnrestricted:
		return "Any URL"
	case URLFetchKnownOnly:
		return "Known links only"
	case URLFetchOff:
		return "Off"
	default:
		return string(policy)
	}
}

// StaleMessageAgeLabel returns the human-readable label of a stale message age.
func StaleMessageAgeLabel(age StaleMessageAge) string {
	switch age {
	case "2m":
		return "2 minutes"
	case "5m":
		return "5 minutes"
	case "10m":
		return "10 minutes"
	case "30m":
		return "30 minutes"
	case "1h":
		return "1 hour"
	case "3h":
		return "3 hours"
	case staleMessageAgeOff:
		return "Off (always reply)"
	default:
		return string(age)
	}
}
