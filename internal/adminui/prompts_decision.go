package adminui

import (
	"bytes"
	"context"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// decisionInstructions lists the decision instructions among the prompts. It
// exists in the menu only: the value is the settings field of the same name,
// with that field's rules (length limit, no template syntax, no built-in).
const decisionInstructions adminconfig.PromptFeature = "decision_instructions"

// promptSourceNone marks instructions that are set nowhere.
const promptSourceNone adminconfig.PromptSource = "none"

const noticeNoInstructions = "No decision instructions are set."

func decisionInstructionsSpec(chatID int64) (adminconfig.FieldSpec, error) {
	return fieldSpecFor(string(decisionInstructions), chatID)
}

// activePrompt returns the body in effect in a scope and where it comes from.
func (c *Controller) activePrompt(ctx context.Context, feature adminconfig.PromptFeature, chatID int64) (string, adminconfig.PromptSource, error) {
	if feature != decisionInstructions {
		return c.service.ActivePrompt(ctx, feature, chatID)
	}

	status, body, err := c.instructionsStatus(ctx, chatID)
	if err != nil {
		return "", "", err
	}

	return body, status.Effective, nil
}

// instructionsStatus describes the decision instructions like a prompt.
func (c *Controller) instructionsStatus(ctx context.Context, chatID int64) (adminconfig.PromptStatus, string, error) {
	status := adminconfig.PromptStatus{Feature: decisionInstructions, Effective: promptSourceNone}

	settings, err := c.service.Store().GetGlobalSettings(ctx)
	if err != nil {
		return status, "", err
	}
	body := settings.DecisionInstructions
	if body != "" {
		status.HasGlobalStored = true
		status.Effective = adminconfig.PromptSourceGlobal
	}
	if chatID == 0 {
		return status, body, nil
	}

	view, err := c.service.EffectiveChatConfig(ctx, chatID)
	if err != nil {
		return status, "", err
	}
	for _, field := range view.Fields {
		if field.Spec.Name == string(decisionInstructions) && field.Overridden {
			status.HasChatStored = true
			status.Effective = adminconfig.PromptSourceChat
			body = field.Effective
		}
	}

	return status, body, nil
}

// promptOverview lists every prompt of a scope, the decision instructions last.
func (c *Controller) promptOverview(ctx context.Context, chatID int64) ([]adminconfig.PromptStatus, error) {
	overview, err := c.service.PromptOverview(ctx, chatID)
	if err != nil {
		return nil, err
	}
	status, _, err := c.instructionsStatus(ctx, chatID)
	if err != nil {
		return nil, err
	}

	return append(overview, status), nil
}

// promptContent is what will be stored of a received body: templates are kept
// verbatim, the instructions settings field stores trimmed text.
func promptContent(feature adminconfig.PromptFeature, body []byte) []byte {
	if feature != decisionInstructions {
		return body
	}

	return bytes.TrimSpace(body)
}

func promptSavedNotice(feature adminconfig.PromptFeature) string {
	if feature == decisionInstructions {
		return "Instructions saved."
	}

	return "Template saved."
}

func promptBodyLimit(feature adminconfig.PromptFeature) int {
	if feature != decisionInstructions {
		return PromptBodyLimit
	}
	spec, err := decisionInstructionsSpec(0)
	if err != nil {
		return PromptBodyLimit
	}

	return spec.MaxLen
}

// validatePrompt separates input problems from persistence failures.
func (c *Controller) validatePrompt(feature adminconfig.PromptFeature, body string) error {
	if feature != decisionInstructions {
		return c.service.ValidatePromptBody(feature, body)
	}
	spec, err := decisionInstructionsSpec(0)
	if err != nil {
		return err
	}
	_, err = spec.ParseAndValidate(body)

	return err
}

func (c *Controller) setPrompt(ctx context.Context, feature adminconfig.PromptFeature, chatID int64, body string, adminID int64) error {
	switch {
	case feature != decisionInstructions:
		return c.service.SetPrompt(ctx, feature, chatID, body, adminID)
	case chatID == 0:
		return c.service.SetGlobalSetting(ctx, string(decisionInstructions), body, adminID)
	default:
		return c.service.SetChatSetting(ctx, chatID, string(decisionInstructions), body, adminID)
	}
}
