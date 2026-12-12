// Package errreport is the single entry point for reporting request-scoped
// errors to Sentry.
//
// A request that exceeds its processing deadline, or whose context is
// cancelled while it is being served, fails at several independent steps at
// once (backend call, prompt rendering, typing indicator, image description).
// The top-level handler already maps that outcome to a dedicated timeout error
// and records statistics, so reporting every step's context error only fans a
// single timeout out into several unactionable Sentry issues. Capture drops
// those errors; structured logs at the call sites remain the record of them.
//
// Capture also drops the history backend's availability errors
// (state.ErrUnavailable, state.ErrIncompatible, state.ErrEpochChanged): an
// outage or a daemon restart fails every history call at once, and the
// availability monitor and the admin alerts already report it once
// (docs/specs/history_service_integration.md §4).
package errreport

import (
	"context"
	"errors"

	"github.com/getsentry/sentry-go"

	"telegram-ollama-reply-bot/internal/state"
)

// IsContextError reports whether err signals context cancellation or deadline
// expiry anywhere in its chain.
func IsContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// isHistoryAvailabilityError reports whether err is a history backend outage,
// incompatibility or restart anywhere in its chain.
func isHistoryAvailabilityError(err error) bool {
	return errors.Is(err, state.ErrUnavailable) ||
		errors.Is(err, state.ErrIncompatible) ||
		errors.Is(err, state.ErrEpochChanged)
}

// Capture reports err to Sentry unless it is nil, a context error, or a
// history availability error (state.ErrUnavailable, state.ErrIncompatible,
// state.ErrEpochChanged), which the availability monitor and the admin alerts
// report instead.
func Capture(err error) {
	captureWith(sentry.CurrentHub(), err)
}

func captureWith(hub *sentry.Hub, err error) {
	if err == nil || IsContextError(err) || isHistoryAvailabilityError(err) {
		return
	}

	hub.CaptureException(err)
}
