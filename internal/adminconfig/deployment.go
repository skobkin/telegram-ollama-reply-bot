package adminconfig

import "fmt"

// Deployment carries what this deployment cannot offer, as facts about the
// environment: capabilities that are not configured and options that cannot be
// used. Both admin UIs read the same value, so they hide and mark the same
// things. The zero value offers everything.
type Deployment struct {
	// HideWebSearch hides the web search settings (permission and providers)
	// while no search provider has an API key in the environment: they can
	// only narrow an existing capability, so offering them would be
	// misleading. Hiding is render-time only: stored values stay untouched.
	HideWebSearch bool
	// HideImageGeneration hides the image generation settings (permission and
	// model) while no generation backend is configured in the environment.
	// Render-time only: stored values stay untouched.
	HideImageGeneration bool
	// Unavailable maps a field to the enum or list options this deployment
	// cannot use, each with the reason shown to the admin (a provider without
	// an API key). Such options are shown but cannot be selected.
	Unavailable map[string]map[string]string
	// ImageRecognitionEndpoint names where the OpenAI-compatible recognizer
	// connects, for the Images status line ("dedicated endpoint"). Empty means
	// the main connector.
	ImageRecognitionEndpoint string
}

// MarkUnavailable records that one option of an enum or list field cannot be
// used in this deployment, with the reason shown to the admin.
func (d *Deployment) MarkUnavailable(field, value, reason string) {
	if d.Unavailable == nil {
		d.Unavailable = map[string]map[string]string{}
	}
	if d.Unavailable[field] == nil {
		d.Unavailable[field] = map[string]string{}
	}
	d.Unavailable[field][value] = reason
}

// previewFieldNames lists the chat fields governed by the preview master
// switch; they disappear from chat screens while previews are globally off.
var previewFieldNames = map[string]bool{
	"preview_mode":      true,
	"keep_tool_history": true,
}

// FieldHidden reports whether a setting has no effect in this deployment,
// scope or the current global settings. Hiding is render-time only: stored
// values stay untouched.
func (d Deployment) FieldHidden(name string, global bool, settings GlobalSettings) bool {
	switch {
	case !global && !settings.ShowReplyPreviews && previewFieldNames[name]:
		return true
	case name == "image_recognition_model":
		// MiniMax takes no model selection.
		return settings.RuntimeOrDefault().ImageRecognizer == RecognizerMiniMaxVLM
	case name == "web_search_enabled", name == "search_providers":
		return d.HideWebSearch
	case name == "image_generation_enabled", name == "image_generation_model",
		name == "image_generation_cooldown", name == "image_generation_timeout",
		name == "image_generation_max_concurrent":
		return d.HideImageGeneration
	default:
		return false
	}
}

// UnavailableReason reports why one option of an enum or list field cannot be
// used in this deployment.
func (d Deployment) UnavailableReason(field, value string) (string, bool) {
	reason, unavailable := d.Unavailable[field][value]

	return reason, unavailable
}

// SectionStatus returns the status lines of one section, computed from the
// global settings: a state worth showing under the section title, such as a
// setting combination that cannot work.
func (d Deployment) SectionStatus(code string, settings GlobalSettings) []string {
	var lines []string
	if code == "ti" {
		lines = append(lines, d.RecognizerStatus(settings))
	}
	if code == "ti" && !d.HideImageGeneration {
		runtime := settings.RuntimeOrDefault()
		if recommended, short := runtime.ImageGenerationDeadlineShortfall(); short {
			lines = append(lines, fmt.Sprintf(
				"⚠️ Processing timeout %s is shorter than %s, the generation timeout plus time for the replies around it: image requests may be declined. Raise it in 💬 Replies & history.",
				FormatDuration(runtime.ProcessingTimeout), FormatDuration(recommended)))
		}
	}

	return lines
}

// RecognizerStatus is the Images status line about image recognition: the
// selected recognizer, where it connects and with which model, or why
// recognition is off when the recognizer is unavailable in this deployment.
func (d Deployment) RecognizerStatus(settings GlobalSettings) string {
	recognizer := settings.RuntimeOrDefault().ImageRecognizer
	label := recognizer
	for _, option := range RecognizerEnumOptions() {
		if option.Value == recognizer {
			label = option.Label
		}
	}

	if reason, unavailable := d.UnavailableReason("image_recognizer", recognizer); unavailable {
		return fmt.Sprintf("⚠️ %s is selected, but %s: image recognition is off.", label, reason)
	}
	if recognizer != RecognizerOpenAICompat {
		return "🔎 Image recognition: " + label
	}

	endpoint := d.ImageRecognitionEndpoint
	if endpoint == "" {
		endpoint = "main connector"
	}
	modelPart := "⚠️ no model selected"
	switch {
	case settings.ImageRecognitionModel != "":
		modelPart = "model " + settings.ImageRecognitionModel
	case settings.ChatModel != "":
		modelPart = "model " + settings.ChatModel + " (the chat model)"
	}

	return fmt.Sprintf("🔎 Image recognition: %s · %s · %s", label, endpoint, modelPart)
}

// The warning sentences both admin UIs show. A UI may add its own navigation
// hint after a sentence, but never rewords it.
const (
	WarningNoChatModel     = "No chat model is selected: the bot cannot reply."
	WarningDebugLogging    = "Debug logging is on: logs carry more detail than usual."
	WarningNoDecisionModel = "No decision model: decision features stay off in this scope."
)

// GlobalWarningFlags says which global-settings warnings apply. The predicates
// live here once; each UI renders the flags in its own words.
type GlobalWarningFlags struct {
	NoChatModel     bool
	DebugLogging    bool
	NoDecisionModel bool
}

// MissingDecisionModel reports an interactive profile without a decision
// model. An empty profile means non-interactive, which needs none.
func MissingDecisionModel(profile, decisionModel string) bool {
	return profile != "" && profile != string(ProfileNonInteractive) && decisionModel == ""
}

// GlobalWarningFlagsFor evaluates the global-settings warnings: no chat model
// is selected, debug logging is on, and an interactive default profile has no
// decision model. Privacy mode is not among them: it comes from Telegram, not
// from settings.
func GlobalWarningFlagsFor(settings GlobalSettings) GlobalWarningFlags {
	return GlobalWarningFlags{
		NoChatModel:     settings.ChatModel == "",
		DebugLogging:    settings.RuntimeOrDefault().LogLevel == LogLevelDebug,
		NoDecisionModel: MissingDecisionModel(string(settings.DefaultInteractionProfile), settings.SystemOneModel),
	}
}

// GlobalWarnings lists the sentences of the applying global-settings warnings,
// in the order the Telegram dashboard and hub show them. The deployment is
// part of the signature for warnings that depend on it; none does today.
func GlobalWarnings(settings GlobalSettings, _ Deployment) []string {
	flags := GlobalWarningFlagsFor(settings)
	var warnings []string
	if flags.NoChatModel {
		warnings = append(warnings, WarningNoChatModel)
	}
	if flags.DebugLogging {
		warnings = append(warnings, WarningDebugLogging)
	}
	if flags.NoDecisionModel {
		warnings = append(warnings, WarningNoDecisionModel)
	}

	return warnings
}
