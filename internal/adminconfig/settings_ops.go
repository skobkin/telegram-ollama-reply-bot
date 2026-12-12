package adminconfig

import (
	"context"
	"fmt"

	"telegram-ollama-reply-bot/internal/audit"
)

// SetGlobalSetting validates raw UI input for a global settings field and
// stores it. Validation runs before any store write, so an invalid value
// never reaches storage. access_policy is not a settings field and is
// rejected here — it is only writable through SetAccessPolicy.
func (s *Service) SetGlobalSetting(ctx context.Context, field, rawValue string, actorID int64) error {
	spec, err := globalFieldSpecByName(field)
	if err != nil {
		return err
	}

	value, err := spec.ParseAndValidate(rawValue)
	if err != nil {
		return err
	}

	return s.writeGlobalField(ctx, spec, false, value, actorID)
}

// writeGlobalField stores one global field under the write lock unless it
// already holds the value, records the change and notifies the change hook.
// cleared marks a clear, which stores the empty value.
func (s *Service) writeGlobalField(ctx context.Context, spec FieldSpec, cleared bool, value string, actorID int64) error {
	changed := false
	oldValue := ""
	err := s.locked(func() error {
		global, err := s.store.GetGlobalSettings(ctx)
		if err != nil {
			return err
		}

		oldValue = GlobalFieldValue(global, spec.Name)
		if oldValue == value {
			return nil
		}
		if !cleared {
			if err := s.checkProfileExists(ctx, spec.Name, value); err != nil {
				return err
			}
		}

		if err := s.store.SetGlobalField(ctx, spec.Name, value, actorID); err != nil {
			return err
		}
		changed = true
		s.recordAudit(ctx, actorID, auditSettingChange(0, spec, cleared, oldValue, value))

		return nil
	})
	if err != nil || !changed {
		return err
	}
	s.notifyGlobalChanged(ctx, spec.Name, value, actorID)

	return nil
}

// SetChatSetting validates raw UI input for a chat settings field and stores
// the override.
func (s *Service) SetChatSetting(ctx context.Context, chatID int64, field, rawValue string, actorID int64) error {
	spec, err := chatFieldSpecByName(field)
	if err != nil {
		return err
	}

	value, err := spec.ParseAndValidate(rawValue)
	if err != nil {
		return err
	}

	return s.locked(func() error {
		current, err := s.currentStoredValues(ctx, chatID)
		if err != nil {
			return err
		}

		before := current(field)
		if before.Set && before.Value == value {
			return nil
		}
		if err := s.checkProfileExists(ctx, field, value); err != nil {
			return err
		}

		if err := s.store.SetChatField(ctx, chatID, field, value, actorID); err != nil {
			return err
		}
		s.recordAudit(ctx, actorID, auditSettingChange(chatID, spec, false, before.Value, value))

		return nil
	})
}

// ClearGlobalSetting empties a clearable global field, restoring its unset
// semantics. For the chat model the unset state means no replies until one
// is selected; summarize and image recognition then use the chat model;
// image generation has no model; for systemone_model
// it means the decision backend is unconfigured for chats without a per-chat
// override — clearing the global default does not disable the backend where
// overrides exist. Only fields marked Clearable in their spec may be cleared;
// booleans and enums have no unset state.
func (s *Service) ClearGlobalSetting(ctx context.Context, field string, actorID int64) error {
	spec, err := globalFieldSpecByName(field)
	if err != nil {
		return err
	}
	if !spec.Clearable {
		return fmt.Errorf("field %s has no unset state and cannot be cleared", field)
	}

	return s.writeGlobalField(ctx, spec, true, "", actorID)
}

// ClearChatOverride removes one chat override so the field inherits the
// global value again.
func (s *Service) ClearChatOverride(ctx context.Context, chatID int64, field string, actorID int64) error {
	spec, err := chatFieldSpecByName(field)
	if err != nil {
		return err
	}

	return s.locked(func() error {
		current, err := s.currentStoredValues(ctx, chatID)
		if err != nil {
			return err
		}

		before := current(field)
		if !before.Set {
			return nil
		}

		if err := s.store.ClearChatField(ctx, chatID, field, actorID); err != nil {
			return err
		}
		s.recordAudit(ctx, actorID, auditSettingChange(chatID, spec, true, before.Value, ""))

		return nil
	})
}

// ClearAllExceptInstructions is the ClearChatField pseudo-field that removes
// every override but the decision instructions.
const ClearAllExceptInstructions = "all_except_instructions"

// ClearChatSettingsKeepingInstructions removes every chat settings override
// except the decision instructions, which the admin menu treats as a prompt.
// Like ClearAllChatOverrides it is one atomic store operation.
func (s *Service) ClearChatSettingsKeepingInstructions(ctx context.Context, chatID int64, actorID int64) error {
	return s.resetChatOverrides(ctx, chatID, ClearAllExceptInstructions, audit.ActionChatResetSettings, true, actorID)
}

// ClearAllChatOverrides removes every chat settings override for a chat in a
// single atomic store operation (fields only — prompt templates have their
// own reset operations). The store implementation is one SQL DELETE, so a
// failed reset cannot leave the chat partially reset: either every override
// is gone or none is.
func (s *Service) ClearAllChatOverrides(ctx context.Context, chatID int64, actorID int64) error {
	return s.resetChatOverrides(ctx, chatID, "all", audit.ActionChatResetAll, false, actorID)
}

// resetChatOverrides runs one of the two bulk resets under the write lock. A
// chat without overrides to clear is left untouched and records nothing;
// otherwise one event carries how many overrides went.
func (s *Service) resetChatOverrides(ctx context.Context, chatID int64, pseudoField, action string, keepInstructions bool, actorID int64) error {
	return s.locked(func() error {
		overridden, err := s.storedChatOverrides(ctx, chatID, keepInstructions)
		if err != nil {
			return err
		}
		if len(overridden) == 0 {
			return nil
		}

		if err := s.store.ClearChatField(ctx, chatID, pseudoField, actorID); err != nil {
			return err
		}
		s.recordAudit(ctx, actorID, audit.Event{
			Action: action,
			Scope:  audit.ScopeChat,
			ChatID: chatID,
			Detail: clearedOverridesDetail(len(overridden)),
		})

		return nil
	})
}

// locked runs a settings write under the service write mutex. The global
// setting change hook fires after it returns, never under the lock; the
// custom profile hook (OnProfilesChanged) runs inside it on purpose, so the
// catalog reloads in write order.
func (s *Service) locked(write func() error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	return write()
}

func globalFieldSpecByName(field string) (FieldSpec, error) {
	for _, spec := range GlobalFieldSpecs() {
		if spec.Name == field {
			return spec, nil
		}
	}

	return FieldSpec{}, fmt.Errorf("unknown global settings field %q", field)
}

func chatFieldSpecByName(field string) (FieldSpec, error) {
	for _, spec := range ChatFieldSpecs() {
		if spec.Name == field {
			return spec, nil
		}
	}

	return FieldSpec{}, fmt.Errorf("unknown chat settings field %q", field)
}
