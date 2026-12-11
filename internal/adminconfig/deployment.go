package adminconfig

import (
	"fmt"
	"time"
)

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
	if code == "ti" {
		if shortfall, short := d.ImageGenerationShortfall(settings); short {
			lines = append(lines, fmt.Sprintf(
				"⚠️ Processing timeout %s is shorter than %s, the generation timeout plus time for the replies around it: image requests may be declined. Raise it in 💬 Replies & history.",
				FormatDuration(shortfall.ProcessingTimeout), FormatDuration(shortfall.Recommended)))
		}
	}

	return lines
}

// DeadlineShortfall describes a processing timeout that is too short for
// image generation.
type DeadlineShortfall struct {
	ProcessingTimeout time.Duration
	// Recommended is the smallest processing timeout that leaves room for
	// the generation timeout and the replies around it.
	Recommended time.Duration
}

// ImageGenerationShortfall reports a processing timeout shorter than image
// generation needs. It is never reported while image generation is hidden in
// this deployment. Both admin UIs word the warning themselves.
func (d Deployment) ImageGenerationShortfall(settings GlobalSettings) (DeadlineShortfall, bool) {
	if d.HideImageGeneration {
		return DeadlineShortfall{}, false
	}

	runtime := settings.RuntimeOrDefault()
	recommended, short := runtime.ImageGenerationDeadlineShortfall()
	if !short {
		return DeadlineShortfall{}, false
	}

	return DeadlineShortfall{ProcessingTimeout: runtime.ProcessingTimeout, Recommended: recommended}, true
}

// RecognizerState is the selected image recognizer and where it stands, as
// facts; each admin UI words its own status line from it.
type RecognizerState struct {
	// Label is the recognizer's display name.
	Label string
	// Unavailable is set when the deployment cannot use the recognizer, so
	// image recognition is off; UnavailableReason says why.
	Unavailable       bool
	UnavailableReason string
	// OpenAICompat is set for the OpenAI-compatible recognizer, the only one
	// with an endpoint and model selection.
	OpenAICompat bool
	// Endpoint is where it connects: the dedicated endpoint or "main
	// connector".
	Endpoint string
	// Model is the model it uses; empty means none is selected. ModelFromChat
	// says the chat model is used because no recognition model is set.
	Model         string
	ModelFromChat bool
}

// RecognizerState reports the selected recognizer for the global settings.
func (d Deployment) RecognizerState(settings GlobalSettings) RecognizerState {
	recognizer := settings.RuntimeOrDefault().ImageRecognizer
	state := RecognizerState{Label: recognizer, OpenAICompat: recognizer == RecognizerOpenAICompat}
	for _, option := range RecognizerEnumOptions() {
		if option.Value == recognizer {
			state.Label = option.Label
		}
	}

	if reason, unavailable := d.UnavailableReason("image_recognizer", recognizer); unavailable {
		state.Unavailable, state.UnavailableReason = true, reason

		return state
	}
	if !state.OpenAICompat {
		return state
	}

	state.Endpoint = d.ImageRecognitionEndpoint
	if state.Endpoint == "" {
		state.Endpoint = "main connector"
	}
	switch {
	case settings.ImageRecognitionModel != "":
		state.Model = settings.ImageRecognitionModel
	case settings.ChatModel != "":
		state.Model, state.ModelFromChat = settings.ChatModel, true
	}

	return state
}

// RecognizerStatus is the Telegram Images status line about image
// recognition: the selected recognizer, where it connects and with which
// model, or why recognition is off when the recognizer is unavailable in this
// deployment.
func (d Deployment) RecognizerStatus(settings GlobalSettings) string {
	state := d.RecognizerState(settings)
	if state.Unavailable {
		return fmt.Sprintf("⚠️ %s is selected, but %s: image recognition is off.", state.Label, state.UnavailableReason)
	}
	if !state.OpenAICompat {
		return "🔎 Image recognition: " + state.Label
	}

	modelPart := "⚠️ no model selected"
	switch {
	case state.ModelFromChat:
		modelPart = "model " + state.Model + " (the chat model)"
	case state.Model != "":
		modelPart = "model " + state.Model
	}

	return fmt.Sprintf("🔎 Image recognition: %s · %s · %s", state.Label, state.Endpoint, modelPart)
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
