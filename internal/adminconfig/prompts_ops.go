package adminconfig

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"telegram-ollama-reply-bot/internal/audit"
)

// PromptBodyLimit is the cap on a prompt template body accepted from the admin
// UIs (32 KiB, in bytes). The service does not enforce it: each UI checks the
// text it receives before calling SetPrompt.
const PromptBodyLimit = 32 * 1024

// ErrPromptChanged reports that a prompt differs from the text a caller based
// its change on, because another admin or UI changed it meanwhile. Nothing was
// written.
var ErrPromptChanged = errors.New("prompt changed since it was loaded")

// PromptSource reports where an effective prompt body comes from.
type PromptSource string

const (
	// PromptSourceChat is a chat-scoped stored template.
	PromptSourceChat PromptSource = "chat"
	// PromptSourceGlobal is a globally stored template.
	PromptSourceGlobal PromptSource = "global"
	// PromptSourceBuiltin is the compiled-in template, used when nothing is
	// stored for the scope (or after a restore-to-builtin reset).
	PromptSourceBuiltin PromptSource = "builtin"
)

// PromptStatus summarizes one prompt feature for the prompts screens.
type PromptStatus struct {
	Feature         PromptFeature
	HasChatStored   bool
	HasGlobalStored bool
	Effective       PromptSource
}

// PromptFeatureLabel is the display name of a prompt feature (or of the
// decision instructions), shared by every admin UI.
func PromptFeatureLabel(feature PromptFeature) string {
	switch feature {
	case PromptFeatureChat:
		return "Chat"
	case PromptFeatureSummarize:
		return "Summarize"
	case PromptFeatureImageRecognition:
		return "Image recognition"
	case PromptFeatureDecisionInstructions:
		return "Decision instructions"
	default:
		return string(feature)
	}
}

// BuiltinPrompt returns the built-in template body for a feature verbatim
// (placeholders intact), or false when no builtin is registered.
func (s *Service) BuiltinPrompt(feature PromptFeature) (string, bool) {
	body, ok := s.builtins[feature]

	return body, ok
}

// PromptOverview reports the prompt status of every feature for a scope.
// chatID == 0 inspects the global scope only. Resolution precedence mirrors
// the runtime renderer: chat → global → builtin.
func (s *Service) PromptOverview(ctx context.Context, chatID int64) ([]PromptStatus, error) {
	overview := make([]PromptStatus, 0, len(s.PromptFeatures()))
	for _, feature := range s.PromptFeatures() {
		status := PromptStatus{Feature: feature, Effective: PromptSourceBuiltin}

		_, hasGlobal, err := s.store.GetPromptTemplate(ctx, feature, 0)
		if err != nil {
			return nil, err
		}
		status.HasGlobalStored = hasGlobal
		if hasGlobal {
			status.Effective = PromptSourceGlobal
		}

		if chatID != 0 {
			_, hasChat, err := s.store.GetPromptTemplate(ctx, feature, chatID)
			if err != nil {
				return nil, err
			}
			status.HasChatStored = hasChat
			if hasChat {
				status.Effective = PromptSourceChat
			}
		}

		overview = append(overview, status)
	}

	return overview, nil
}

// ActivePrompt resolves the effective prompt body for a feature and scope
// with its source (chat → global → builtin).
func (s *Service) ActivePrompt(ctx context.Context, feature PromptFeature, chatID int64) (string, PromptSource, error) {
	if !IsPromptFeature(feature) {
		return "", "", fmt.Errorf("unknown prompt feature %q", feature)
	}

	if chatID != 0 {
		body, ok, err := s.store.GetPromptTemplate(ctx, feature, chatID)
		if err != nil {
			return "", "", err
		}
		if ok {
			return body, PromptSourceChat, nil
		}
	}

	body, ok, err := s.store.GetPromptTemplate(ctx, feature, 0)
	if err != nil {
		return "", "", err
	}
	if ok {
		return body, PromptSourceGlobal, nil
	}

	builtin, hasBuiltin := s.BuiltinPrompt(feature)
	if !hasBuiltin {
		return "", "", fmt.Errorf("no builtin prompt registered for %q", feature)
	}

	return builtin, PromptSourceBuiltin, nil
}

// SetPrompt validates and stores a prompt body for a scope. Validation runs
// before persistence; an invalid body never overwrites the stored one. Writes
// serialize with every other settings and prompt write.
func (s *Service) SetPrompt(ctx context.Context, feature PromptFeature, chatID int64, body string, actorID int64) error {
	if !IsPromptFeature(feature) {
		return fmt.Errorf("unknown prompt feature %q", feature)
	}

	if err := s.validatePromptBody(feature, body); err != nil {
		return err
	}

	return s.locked(func() error { return s.storePrompt(ctx, feature, chatID, body, actorID) })
}

// storePrompt writes a prompt template unless the scope already stores exactly
// this body, and records the change. It runs under the write lock.
func (s *Service) storePrompt(ctx context.Context, feature PromptFeature, chatID int64, body string, actorID int64) error {
	stored, hadStored, err := s.store.GetPromptTemplate(ctx, feature, chatID)
	if err != nil {
		return err
	}
	if hadStored && stored == body {
		return nil
	}

	if err := s.store.SetPromptTemplate(ctx, feature, chatID, body, actorID); err != nil {
		return err
	}
	s.recordAudit(ctx, actorID, auditPromptChange(audit.ActionPromptSet, feature, chatID, stored, hadStored, body))

	return nil
}

// clearPrompt removes a stored prompt template, if the scope has one, and
// records the reset. It runs under the write lock.
func (s *Service) clearPrompt(ctx context.Context, feature PromptFeature, chatID int64, actorID int64) error {
	stored, hadStored, err := s.store.GetPromptTemplate(ctx, feature, chatID)
	if err != nil {
		return err
	}
	if !hadStored {
		return nil
	}

	if err := s.store.ClearPromptTemplate(ctx, feature, chatID); err != nil {
		return err
	}
	s.recordAudit(ctx, actorID, auditPromptChange(audit.ActionPromptReset, feature, chatID, stored, true, ""))

	return nil
}

// SetPromptIfUnchanged is SetPrompt for a caller that edited a text it read
// earlier: under the write lock it re-reads the body in effect for the scope
// (ActivePrompt) and writes only when it still equals beforeBody. Otherwise it
// returns ErrPromptChanged and writes nothing. The body is validated first.
func (s *Service) SetPromptIfUnchanged(ctx context.Context, feature PromptFeature, chatID int64, beforeBody, body string, actorID int64) error {
	if !IsPromptFeature(feature) {
		return fmt.Errorf("unknown prompt feature %q", feature)
	}

	if err := s.validatePromptBody(feature, body); err != nil {
		return err
	}

	return s.locked(func() error {
		current, _, err := s.ActivePrompt(ctx, feature, chatID)
		if err != nil {
			return err
		}

		if current != beforeBody {
			return ErrPromptChanged
		}

		return s.storePrompt(ctx, feature, chatID, body, actorID)
	})
}

// ResetChatPrompt removes a chat-scoped template so the chat falls back to
// the global one. A chat without a stored template is left untouched.
func (s *Service) ResetChatPrompt(ctx context.Context, feature PromptFeature, chatID int64, actorID int64) error {
	if !IsPromptFeature(feature) {
		return fmt.Errorf("unknown prompt feature %q", feature)
	}

	return s.locked(func() error { return s.clearPrompt(ctx, feature, chatID, actorID) })
}

// RestoreBuiltinGlobalPrompt removes the globally stored template so the
// runtime falls back to the compiled-in builtin. Without a stored template
// it does nothing.
func (s *Service) RestoreBuiltinGlobalPrompt(ctx context.Context, feature PromptFeature, actorID int64) error {
	if !IsPromptFeature(feature) {
		return fmt.Errorf("unknown prompt feature %q", feature)
	}

	return s.locked(func() error { return s.clearPrompt(ctx, feature, 0, actorID) })
}

// ValidatePromptBody checks a prompt body against the injected validator
// without storing it, so callers can separate validation failures (user
// input problems) from persistence failures.
func (s *Service) ValidatePromptBody(feature PromptFeature, body string) error {
	if !IsPromptFeature(feature) {
		return fmt.Errorf("unknown prompt feature %q", feature)
	}

	return s.validatePromptBody(feature, body)
}

func (s *Service) validatePromptBody(feature PromptFeature, body string) error {
	if strings.TrimSpace(body) == "" {
		return errors.New("prompt body must not be empty")
	}

	if s.promptValidator != nil {
		return s.promptValidator(feature, body)
	}

	return ValidatePrompt(feature, body)
}
