package historyd

import (
	"context"
	"errors"
	"fmt"

	"connectrpc.com/connect"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/state"
)

// Error reasons carried in the historydv1.ErrorDetail of every error the daemon
// returns (system.proto). The Connect code alone is ambiguous
// (FailedPrecondition is both a protocol mismatch and an epoch change); the
// reason is what clients match on.
const (
	ReasonStale            = "STALE"
	ReasonInvalid          = "INVALID"
	ReasonNotFound         = "NOT_FOUND"
	ReasonUnavailable      = "UNAVAILABLE"
	ReasonUnauthenticated  = "UNAUTHENTICATED"
	ReasonProtocolMismatch = "PROTOCOL_MISMATCH"
	ReasonEpochChanged     = "EPOCH_CHANGED"
	ReasonResponseTooLarge = "RESPONSE_TOO_LARGE"
	ReasonRequestTooLarge  = "REQUEST_TOO_LARGE"
	ReasonInternal         = "INTERNAL"
)

// reasonMessages are the fixed messages sent with each reason: an error
// message on the wire never carries err.Error() text, which may hold request
// content.
var reasonMessages = map[string]string{
	ReasonStale:            "stale: the history changed",
	ReasonInvalid:          "invalid request",
	ReasonNotFound:         "not found",
	ReasonUnavailable:      "storage unavailable",
	ReasonUnauthenticated:  "unauthenticated",
	ReasonProtocolMismatch: "protocol mismatch",
	ReasonEpochChanged:     "epoch changed",
	ReasonResponseTooLarge: "response too large",
	ReasonRequestTooLarge:  "request too large",
	ReasonInternal:         "internal error",
}

const (
	messageDeadlineExceeded = "deadline exceeded"
	messageCanceled         = "canceled"
)

// sentinelReasons maps the storage sentinels to their wire code and reason, in
// match order.
var sentinelReasons = []struct {
	sentinel error
	code     connect.Code
	reason   string
}{
	{state.ErrStale, connect.CodeAborted, ReasonStale},
	{state.ErrInvalid, connect.CodeInvalidArgument, ReasonInvalid},
	{state.ErrNotFound, connect.CodeNotFound, ReasonNotFound},
	{state.ErrUnavailable, connect.CodeUnavailable, ReasonUnavailable},
	{state.ErrIncompatible, connect.CodeFailedPrecondition, ReasonProtocolMismatch},
	{state.ErrEpochChanged, connect.CodeFailedPrecondition, ReasonEpochChanged},
}

// ToConnectError maps a storage error to the wire. Context errors come first
// and keep their meaning (DeadlineExceeded, Canceled; never Unavailable), then
// the state sentinels, and anything else is Internal. The message is a
// constant per reason and the original error is not wrapped, so nothing of
// err.Error() reaches the client. It returns nil for a nil error.
func ToConnectError(err error) *connect.Error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.DeadlineExceeded):
		return connect.NewError(connect.CodeDeadlineExceeded, errors.New(messageDeadlineExceeded))
	case errors.Is(err, context.Canceled):
		return connect.NewError(connect.CodeCanceled, errors.New(messageCanceled))
	}
	for _, s := range sentinelReasons {
		if errors.Is(err, s.sentinel) {
			return newReasonError(s.code, s.reason)
		}
	}

	return newReasonError(connect.CodeInternal, ReasonInternal)
}

// newReasonError builds an error with the reason's fixed message and its
// ErrorDetail.
func newReasonError(code connect.Code, reason string) *connect.Error {
	msg, ok := reasonMessages[reason]
	if !ok {
		msg = reasonMessages[ReasonInternal]
	}
	ce := connect.NewError(code, errors.New(msg))
	// NewErrorDetail fails only when the detail cannot be marshalled, which a
	// one-string message cannot; the code still carries the meaning then.
	if detail, err := connect.NewErrorDetail(&historydv1.ErrorDetail{Reason: reason}); err == nil {
		ce.AddDetail(detail)
	}

	return ce
}

// Errors FromConnectError returns. Each wraps a state sentinel around constant
// text; the server's message and any transport detail are dropped.
var (
	errRemoteStale            = fmt.Errorf("historyd: %w", state.ErrStale)
	errRemoteInvalid          = fmt.Errorf("historyd: %w", state.ErrInvalid)
	errRemoteRequestTooLarge  = fmt.Errorf("historyd: request too large: %w", state.ErrInvalid)
	errRemoteResponseTooLarge = fmt.Errorf("historyd: response too large: %w", state.ErrInvalid)
	errRemoteNotFound         = fmt.Errorf("historyd: %w", state.ErrNotFound)
	errRemoteUnavailable      = fmt.Errorf("historyd: %w", state.ErrUnavailable)
	errRemoteInternal         = fmt.Errorf("historyd: internal error: %w", state.ErrUnavailable)
	errRemoteProtocol         = fmt.Errorf("historyd: protocol mismatch: %w", state.ErrIncompatible)
	errRemoteUnauthenticated  = fmt.Errorf("historyd: unauthenticated: %w", state.ErrIncompatible)
	errRemoteEpochChanged     = fmt.Errorf("historyd: %w", state.ErrEpochChanged)
)

var reasonErrors = map[string]error{
	ReasonStale:            errRemoteStale,
	ReasonInvalid:          errRemoteInvalid,
	ReasonNotFound:         errRemoteNotFound,
	ReasonUnavailable:      errRemoteUnavailable,
	ReasonUnauthenticated:  errRemoteUnauthenticated,
	ReasonProtocolMismatch: errRemoteProtocol,
	ReasonEpochChanged:     errRemoteEpochChanged,
	ReasonResponseTooLarge: errRemoteResponseTooLarge,
	ReasonRequestTooLarge:  errRemoteRequestTooLarge,
	ReasonInternal:         errRemoteInternal,
}

// FromConnectError is the inverse of ToConnectError for clients: a wire
// DeadlineExceeded or Canceled (or a plain context error) becomes
// context.DeadlineExceeded or context.Canceled, an ErrorDetail reason becomes
// its state sentinel (UNAUTHENTICATED is ErrIncompatible, the size reasons are
// ErrInvalid, INTERNAL is ErrUnavailable). An error without a detail comes
// from a proxy or the Connect runtime: Unauthenticated is ErrIncompatible,
// ResourceExhausted (the client's read limit included) and a received
// InvalidArgument are ErrInvalid, and everything else is ErrUnavailable. That
// includes an InvalidArgument the client made up itself (a response it cannot
// decompress or unmarshal is a transport problem, so it stays retryable) and
// Unimplemented, which a reverse proxy answers (404) while the daemon is down;
// an older daemon is stopped by the protocol check before it can answer it. It
// returns nil for a nil error.
func FromConnectError(err error) error {
	if err == nil {
		return nil
	}
	var ce *connect.Error
	if !errors.As(err, &ce) {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return context.DeadlineExceeded
		case errors.Is(err, context.Canceled):
			return context.Canceled
		default:
			return errRemoteUnavailable
		}
	}
	switch ce.Code() {
	case connect.CodeDeadlineExceeded:
		return context.DeadlineExceeded
	case connect.CodeCanceled:
		return context.Canceled
	}
	if reason, ok := errorDetailReason(ce); ok {
		if mapped, ok := reasonErrors[reason]; ok {
			return mapped
		}

		return errRemoteUnavailable
	}
	switch {
	case ce.Code() == connect.CodeUnauthenticated:
		return errRemoteUnauthenticated
	case ce.Code() == connect.CodeResourceExhausted,
		ce.Code() == connect.CodeInvalidArgument && connect.IsWireError(ce):
		return errRemoteInvalid
	default:
		return errRemoteUnavailable
	}
}

// errorDetailReason returns the reason of the first ErrorDetail in ce.
func errorDetailReason(ce *connect.Error) (string, bool) {
	for _, d := range ce.Details() {
		v, err := d.Value()
		if err != nil {
			continue
		}
		if detail, ok := v.(*historydv1.ErrorDetail); ok {
			return detail.GetReason(), true
		}
	}

	return "", false
}
