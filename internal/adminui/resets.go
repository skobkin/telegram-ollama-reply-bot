package adminui

import (
	"context"
	"fmt"
	"strings"
)

// beginChatReset asks to confirm one of the two chat resets, naming what it
// removes: the setting overrides only, or those plus every chat prompt.
func (c *Controller) beginChatReset(ctx context.Context, s *Session, everything bool) error {
	chatID := scopeFromScreen(s)
	if chatID == 0 {
		return errInvalidArg
	}
	data, err := c.hubData(ctx, chatID)
	if err != nil {
		return err
	}

	removed, kept := data.SettingOverrides, data.PromptOverrides
	question, kind := "Reset the settings of %s (keep prompts)?", ConfirmChatSettings
	if everything {
		removed, kept = append(removed, kept...), nil
		question, kind = "Reset ALL settings and prompts of %s?", ConfirmChatEverything
	}
	if len(removed) == 0 {
		s.setNotice(NoticeInfo, "Nothing to reset.")
		s.MarkRerender()

		return nil
	}

	description := fmt.Sprintf(question, truncateRunes(data.ChatName, 40)) +
		"\n\nRemoved: " + strings.Join(removed, ", ") + "."
	if len(kept) > 0 {
		description += "\nKept: " + strings.Join(kept, ", ") + "."
	}
	description += "\n\nThe chat will use the global values instead. Access is not changed."

	s.PushScreen(confirmState(description, true, chatID, ""))
	s.Confirm = &PendingConfirm{Kind: kind, ChatID: chatID}
	s.MarkRerender()

	return nil
}

// resetChatEverything removes the setting overrides and then every chat prompt
// template. The settings go first, in one store operation; a later failure is
// reported as partial, never as nothing done.
func (c *Controller) resetChatEverything(ctx context.Context, chatID, adminID int64) (NoticeKind, string, error) {
	// Read before writing: failing here must leave the chat untouched.
	overview, err := c.service.PromptOverview(ctx, chatID)
	if err != nil {
		return NoticeWarning, "", err
	}
	if err := c.service.ClearAllChatOverrides(ctx, chatID, adminID); err != nil {
		return NoticeWarning, "", err
	}

	for _, status := range overview {
		if !status.HasChatStored {
			continue
		}
		if err := c.service.ResetChatPrompt(ctx, status.Feature, chatID, adminID); err != nil {
			return NoticeWarning, "Settings were reset, but not every prompt template could be removed: " + err.Error(), nil //nolint:nilerr // reported as a partial reset
		}
	}

	return NoticeSuccess, "Settings and prompts reset — using global values.", nil
}
