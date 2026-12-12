package llm

import (
	"context"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// ModelResolver resolves the selected model for a feature from the runtime
// settings. Implementations return "" for unset — the feature then has no
// model and fails with ErrModelNotConfigured — and must propagate
// resolution failures: unset and failed are different states.
// chatID scopes per-chat overrides; global-only features (summarize,
// image recognition) ignore it, and callers pass 0 for them.
type ModelResolver interface {
	ResolveModel(ctx context.Context, feature Feature, chatID int64) (string, error)
}

// TurnConfig is one operation's resolved model selection, taken from a
// single settings snapshot when the operation starts and kept fixed for its
// whole duration — a settings change mid-operation affects only operations
// that start later.
type TurnConfig struct {
	// GenerationModel routes the chat wire requests and the {{.Model}}
	// prompt placeholder across every tool-loop iteration. Empty means no
	// chat model is selected: the turn fails with ErrModelNotConfigured.
	GenerationModel string
	// SystemOneModel names the decision backend model used by the
	// interaction engine and the decision tools. Empty means unset: the
	// decision backend is unconfigured for this operation.
	SystemOneModel string
	// WebSearchEnabled is the effective web search permission for this
	// operation. It is a fail-closed gate: the zero value hides and rejects
	// search_web even when a search backend is configured, so a caller that
	// forgets to set it can never spend paid search quota unintentionally.
	WebSearchEnabled bool
	// URLFetchPolicy limits which URLs the model may open in this operation.
	// The zero value means the restricted default (known_only), so a caller
	// that forgets to set it never allows arbitrary URLs.
	URLFetchPolicy adminconfig.URLFetchPolicy
	// ImageGenerationEnabled is the effective image generation permission
	// for this operation. Like WebSearchEnabled it is fail-closed: the zero
	// value hides and rejects generate_image even when a generation backend
	// is configured, so a caller that forgets to set it can never spend paid
	// generation quota unintentionally.
	ImageGenerationEnabled bool
	// ImageGenerationModel is the effective generation model name for this
	// operation. Empty means none is selected and generate_image stays
	// unavailable: it has no fallback.
	ImageGenerationModel string
	// ImageRecognitionEnabled is the effective image recognition switch for
	// this operation: on only while the chat allows it and the selected
	// recognizer (Runtime.ImageRecognizer) is available. Fail-closed like
	// WebSearchEnabled: the zero value hides and rejects the image tools.
	ImageRecognitionEnabled bool
	// ScheduledTasksEnabled is the chat's effective scheduled tasks switch for
	// this operation. Fail-closed like WebSearchEnabled: the zero value hides
	// and rejects add_scheduled_task.
	ScheduledTasksEnabled bool
	// Runtime is the operation's runtime settings snapshot. Nil means the
	// defaults: a caller that forgets to set it gets the documented
	// behavior, never a zero limit.
	Runtime *adminconfig.RuntimeSettings
}

// RuntimeOrDefault returns the operation's runtime settings, or the
// defaults when none were set.
func (c TurnConfig) RuntimeOrDefault() adminconfig.RuntimeSettings {
	if c.Runtime == nil {
		return adminconfig.DefaultRuntimeSettings()
	}

	return *c.Runtime
}
