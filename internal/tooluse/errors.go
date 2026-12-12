package tooluse

import (
	"context"
	"encoding/json"
	"errors"

	"telegram-ollama-reply-bot/internal/provider"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/state"

	"github.com/mymmrac/telego/telegoapi"
)

// ErrorClass is safe, content-free diagnostic metadata, shared by records and events.
type ErrorClass = string

const (
	ErrorArguments   = "invalid_arguments"
	ErrorNotFound    = "not_found"
	ErrorUnavailable = "unavailable"
	ErrorRateLimited = "rate_limited"
	ErrorPermanent   = "permanent"
	ErrorTransient   = "transient"
	ErrorCancelled   = "cancelled"
	ErrorAmbiguous   = "ambiguous_outcome"
)

// ToolError contains only model-safe explanations; it never wraps a raw cause.
type ToolError struct {
	Code              string     `json:"code"`
	Class             ErrorClass `json:"class"`
	Message           string     `json:"message"`
	Retryable         bool       `json:"retryable"`
	RecoveryHint      string     `json:"recovery_hint,omitempty"`
	RetryAfterSeconds int        `json:"retry_after_seconds,omitempty"`
}

func (e *ToolError) Error() string { return e.Message }

func NewToolError(code, class, message string, retryable bool, hint string) *ToolError {
	return &ToolError{Code: code, Class: class, Message: message, Retryable: retryable, RecoveryHint: hint}
}

func ErrorResult(err *ToolError) ToolResult { return ToolResult{Status: "error", Error: err} }

func invalidArguments(message string) error {
	return NewToolError("invalid_arguments", ErrorArguments, message, true, "Correct the arguments and try again.")
}

// isHistoryStoreError reports a storage failure of the conversation history:
// the backend is unreachable, incompatible or restarted. A done context is not
// one; it keeps its own classification.
func isHistoryStoreError(err error) bool {
	return errors.Is(err, state.ErrUnavailable) || errors.Is(err, state.ErrIncompatible) || errors.Is(err, state.ErrEpochChanged)
}

// ClassifyError discards raw error text. sideEffecting means dispatch may already
// have applied an action; unknown transport failures must not invite replay.
func ClassifyError(err error, sideEffecting bool) *ToolError {
	var typed *ToolError
	if errors.As(err, &typed) {
		return typed
	}
	var reminderInput *reminders.ValidationError
	if errors.As(err, &reminderInput) {
		hint := "Correct the selected schedule fields before retrying."
		if reminderInput.Hint != "" {
			hint = reminderInput.Hint
		}

		return NewToolError("invalid_arguments", ErrorArguments, reminderInput.Message, !reminderInput.Final, hint)
	}
	var syntax *json.SyntaxError
	var value *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax), errors.As(err, &value):
		return NewToolError("invalid_arguments", ErrorArguments, "Arguments must match the tool's JSON schema.", true, "Correct the JSON object and try again.")
	case errors.Is(err, state.ErrUnavailable):
		return NewToolError("history_unavailable", ErrorUnavailable, "The conversation history cannot be read right now.", true, "Try again later, or continue without the history.")
	case isHistoryStoreError(err):
		// A restarted or incompatible store fails the turn closed: neither a
		// retry nor an answer without the history can be trusted.
		return NewToolError("history_unavailable", ErrorUnavailable, "The conversation history changed or is incompatible.", false, "Stop; do not answer from history in this turn.")
	case errors.Is(err, state.ErrInvalid):
		// The store refused the request itself, as the remote backend does
		// with an over-long search keyword or a result too large to send.
		return NewToolError("invalid_arguments", ErrorArguments, "The conversation history refused the request as invalid or too large.", true, "Shorten the arguments or ask for fewer messages.")
	case errors.Is(err, errDecisionInvalidArguments):
		return NewToolError("invalid_arguments", ErrorArguments, err.Error(), true, "Correct the decision arguments and try again.")
	case errors.Is(err, errDecisionRequestTooLarge):
		return NewToolError("request_too_large", ErrorArguments, "Decision input exceeds the request budget.", true, "Shorten the state, instructions or question batch.")
	case errors.Is(err, errDecisionUnavailable):
		return NewToolError("tool_unavailable", ErrorUnavailable, "The decision backend is unavailable for this turn.", false, "")
	case errors.Is(err, errDecisionBackendFailed):
		return NewToolError("decision_unavailable", ErrorTransient, "The decision backend could not complete the request.", true, "")
	case errors.Is(err, errDecisionBackendRejected):
		return NewToolError("decision_unavailable", ErrorPermanent, "The decision backend rejected the request.", false, "Do not retry; an operator has to check the backend configuration.")
	case errors.Is(err, errDecisionInvalidResponse):
		return NewToolError("invalid_response", ErrorTransient, "The decision backend returned an invalid response.", true, "")
	case errors.Is(err, errDecisionResultTooLarge):
		return NewToolError("result_too_large", ErrorArguments, "The decision result exceeds its budget.", true, "Use fewer options or questions.")
	case errors.Is(err, reminders.ErrReminderNotFound):
		return NewToolError("reminder_not_found", ErrorNotFound, "The reminder no longer exists.", true, "Use list_chat_schedule to obtain a current reminder ID before updating or removing a reminder.")
	case errors.Is(err, reminders.ErrReminderBusy):
		return NewToolError("reminder_busy", ErrorTransient, "The reminder was busy being delivered and nothing was changed.", true, "Try the same call again shortly.")
	case errors.Is(err, reminders.ErrReminderForbidden):
		return NewToolError("reminder_forbidden", ErrorPermanent, "The requester cannot manage this reminder.", false, "")
	case errors.Is(err, reminders.ErrReminderNoIdentity):
		return NewToolError("reminder_forbidden", ErrorPermanent, "Anonymous and channel senders cannot own reminders.", false, "")
	}
	var api *telegoapi.Error
	if errors.As(err, &api) {
		if api.ErrorCode == 429 {
			result := NewToolError("rate_limited", ErrorRateLimited, "Telegram rate-limited this action.", true, "Wait until the retry delay has passed; do not retry immediately.")
			if api.Parameters != nil {
				result.RetryAfterSeconds = api.Parameters.RetryAfter
			}

			return result
		}
		if api.ErrorCode >= 400 && api.ErrorCode < 500 {
			return NewToolError("telegram_rejected", ErrorPermanent, "Telegram rejected this action.", false, "Check the target and the bot's permissions.")
		}
	}
	if sideEffecting {
		return NewToolError("outcome_unknown", ErrorAmbiguous, "The action was not confirmed; it may already have been applied.", false, "Do not repeat the action without verifying its outcome.")
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return NewToolError("cancelled", ErrorCancelled, "The call was cancelled or its deadline elapsed.", false, "")
	}
	switch provider.KindOf(err) {
	case provider.ErrorKindBadRequest:
		return NewToolError("invalid_arguments", ErrorArguments, "The provider rejected the supplied request.", true, "Correct or shorten the arguments before trying again.")
	case provider.ErrorKindRateLimited:
		return NewToolError("rate_limited", ErrorRateLimited, "The provider rate-limited the call.", true, "Wait before trying again.")
	case provider.ErrorKindAuthFailed, provider.ErrorKindCreditsExhausted, provider.ErrorKindMisconfigured, provider.ErrorKindUnsupported:
		return NewToolError("provider_unavailable", ErrorPermanent, "The provider cannot perform this call with its current configuration.", false, "")
	case provider.ErrorKindUpstreamUnavailable:
		return NewToolError("provider_unavailable", ErrorTransient, "The provider is temporarily unavailable.", true, "")
	default:
		return NewToolError("execution_failed", ErrorPermanent, "The tool could not complete the call.", false, "Use another available method or report the failure.")
	}
}

// normalizeResult bounds explanations before encoding, explicitly marks their
// reduction, and supplies a safe fallback for an unclassified handler failure.
func normalizeResult(result toolResult) toolResult {
	result, _ = normalizeResultReport(result)

	return result
}

// normalizeResultReport normalizes a result and reports whether it shortened
// the error message or recovery hint to their bounds.
func normalizeResultReport(result toolResult) (toolResult, bool) {
	if result.Status == "error" && result.Error == nil {
		result.Error = NewToolError("execution_failed", ErrorPermanent, "The tool reported a failure.", false, "")
	}
	if result.Error == nil {
		return result, false
	}
	result.Status = "error"
	e := *result.Error
	if e.Class == "" {
		e.Class = ErrorPermanent
	}
	shortened := len([]rune(e.Message)) > 160 || len([]rune(e.RecoveryHint)) > 128
	if shortened {
		result.Truncated = true
	}
	e.Message = truncateUTF8(e.Message, 160)
	e.RecoveryHint = truncateUTF8(e.RecoveryHint, 128)
	result.Error = &e

	return result, shortened
}
