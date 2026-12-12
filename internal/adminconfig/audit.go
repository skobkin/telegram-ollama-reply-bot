package adminconfig

import (
	"context"
	"fmt"
	"log/slog"

	"telegram-ollama-reply-bot/internal/audit"
)

// SetAuditRecorder installs the recorder every configuration write reports to
// (#117); nil turns auditing off. It is set once at wiring time, before any
// admin can change a setting.
//
// Audited writes read the stored value first, under the write lock, and a
// write that would leave it unchanged is skipped entirely: no store write, no
// updated_by change and no event. A change is recorded after its store write
// succeeded and still under the lock, so records follow commit order. Recording
// is best-effort: a recorder failure is logged (action only) and never undoes
// or fails the change. The interface comes from the context
// (audit.WithSource); prompts and multiline fields are recorded as
// audit.Summarize fingerprints, never as text.
func (s *Service) SetAuditRecorder(recorder audit.Recorder) {
	s.auditor = recorder
}

// SetLogger installs the logger of audit failures; without one they go to
// slog.Default(). Set once at wiring time.
func (s *Service) SetLogger(logger *slog.Logger) {
	s.logger = logger
}

// recordAudit reports one change to the recorder. It must run under writeMu,
// after the store write succeeded. The log line carries the action and a
// value-free reason only: no values and no actor.
func (s *Service) recordAudit(ctx context.Context, actorID int64, event audit.Event) {
	audit.RecordBestEffort(ctx, s.auditor, s.logger, actorID, event)
}

// auditScope returns the scope and chat ID of an event for a store chat ID,
// where 0 is the global scope.
func auditScope(chatID int64) (audit.Scope, int64) {
	if chatID == 0 {
		return audit.ScopeGlobal, 0
	}

	return audit.ScopeChat, chatID
}

// auditValue is the value of a settings field as the log keeps it: multiline
// fields (the decision instructions) as a fingerprint, never as text.
func auditValue(spec FieldSpec, value string) string {
	if spec.Multiline && value != "" {
		return audit.Summarize(value)
	}

	return value
}

// auditSettingChange builds the event of one stored change of a settings
// field. oldValue is "" when the field had no override.
func auditSettingChange(chatID int64, spec FieldSpec, cleared bool, oldValue, newValue string) audit.Event {
	scope, scopeChatID := auditScope(chatID)
	event := audit.Event{
		Scope:    scope,
		ChatID:   scopeChatID,
		Target:   spec.Name,
		OldValue: auditValue(spec, oldValue),
		NewValue: auditValue(spec, newValue),
	}

	switch {
	case chatID == 0 && cleared:
		event.Action = audit.ActionSettingClear
	case chatID == 0:
		event.Action = audit.ActionSettingSet
	case cleared:
		event.Action = audit.ActionChatOverrideClear
	default:
		event.Action = audit.ActionChatOverrideSet
	}

	return event
}

// auditPromptChange builds the event of a prompt write: fingerprints only.
func auditPromptChange(action string, feature PromptFeature, chatID int64, oldBody string, hadOld bool, newBody string) audit.Event {
	scope, scopeChatID := auditScope(chatID)
	event := audit.Event{Action: action, Scope: scope, ChatID: scopeChatID, Target: string(feature)}
	if hadOld {
		event.OldValue = audit.Summarize(oldBody)
	}
	if action == audit.ActionPromptSet {
		event.NewValue = audit.Summarize(newBody)
	}

	return event
}

// storedChatOverrides lists the chat's overridden settings fields, optionally
// leaving out the decision instructions.
func (s *Service) storedChatOverrides(ctx context.Context, chatID int64, keepInstructions bool) ([]string, error) {
	current, err := s.currentStoredValues(ctx, chatID)
	if err != nil {
		return nil, err
	}

	var overridden []string
	for _, spec := range ChatFieldSpecs() {
		if keepInstructions && spec.Name == "decision_instructions" {
			continue
		}
		if current(spec.Name).Set {
			overridden = append(overridden, spec.Name)
		}
	}

	return overridden, nil
}

func clearedOverridesDetail(count int) string {
	return fmt.Sprintf("overrides cleared: %d", count)
}
