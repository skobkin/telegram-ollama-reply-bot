package historyd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"connectrpc.com/connect"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/state"
)

// errorReason returns the reason of the ErrorDetail attached to err, or "".
func errorReason(t *testing.T, err *connect.Error) string {
	t.Helper()
	for _, d := range err.Details() {
		v, derr := d.Value()
		if derr != nil {
			t.Fatalf("decode detail: %v", derr)
		}
		if detail, ok := v.(*historydv1.ErrorDetail); ok {
			return detail.GetReason()
		}
	}

	return ""
}

type sentinelCase struct {
	sentinel error
	code     connect.Code
	reason   string
}

var sentinelCases = []sentinelCase{
	{state.ErrStale, connect.CodeAborted, ReasonStale},
	{state.ErrInvalid, connect.CodeInvalidArgument, ReasonInvalid},
	{state.ErrNotFound, connect.CodeNotFound, ReasonNotFound},
	{state.ErrUnavailable, connect.CodeUnavailable, ReasonUnavailable},
	{state.ErrIncompatible, connect.CodeFailedPrecondition, ReasonProtocolMismatch},
	{state.ErrEpochChanged, connect.CodeFailedPrecondition, ReasonEpochChanged},
}

func TestToConnectErrorMapsEverySentinel(t *testing.T) {
	cases := make([]sentinelCase, 0, len(sentinelCases)+1)
	cases = append(cases, sentinelCases...)
	cases = append(cases, sentinelCase{errors.New("boom"), connect.CodeInternal, ReasonInternal})
	for _, tc := range cases {
		wrapped := fmt.Errorf("%w while storing SECRET-TEXT", tc.sentinel)
		got := ToConnectError(wrapped)
		if got.Code() != tc.code {
			t.Errorf("%v: code = %v, want %v", tc.sentinel, got.Code(), tc.code)
		}
		if reason := errorReason(t, got); reason != tc.reason {
			t.Errorf("%v: reason = %q, want %q", tc.sentinel, reason, tc.reason)
		}
		if strings.Contains(got.Error(), "SECRET-TEXT") || strings.Contains(got.Message(), "SECRET-TEXT") {
			t.Errorf("%v: message carries the wrapped text: %q", tc.sentinel, got.Error())
		}
		if errors.Is(got, tc.sentinel) {
			t.Errorf("%v: the connect error still wraps the original error", tc.sentinel)
		}
	}
	if ToConnectError(nil) != nil {
		t.Fatal("ToConnectError(nil) is not nil")
	}
}

func TestToConnectErrorMessagesAreConstant(t *testing.T) {
	for _, tc := range sentinelCases {
		a := ToConnectError(fmt.Errorf("%w: one", tc.sentinel))
		b := ToConnectError(fmt.Errorf("two: %w", tc.sentinel))
		if a.Message() != b.Message() || a.Message() == "" {
			t.Errorf("%v: messages differ or are empty: %q vs %q", tc.sentinel, a.Message(), b.Message())
		}
	}
}

func TestToConnectErrorKeepsContextMeaning(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code connect.Code
		ctx  error
	}{
		{"deadline", context.DeadlineExceeded, connect.CodeDeadlineExceeded, context.DeadlineExceeded},
		{"wrapped deadline", fmt.Errorf("read SECRET-TEXT: %w", context.DeadlineExceeded), connect.CodeDeadlineExceeded, context.DeadlineExceeded},
		{"canceled", context.Canceled, connect.CodeCanceled, context.Canceled},
		{"wrapped canceled", fmt.Errorf("read SECRET-TEXT: %w", context.Canceled), connect.CodeCanceled, context.Canceled},
		// The context error wins over a storage sentinel in the same chain.
		{"deadline and unavailable", errors.Join(state.ErrUnavailable, context.DeadlineExceeded), connect.CodeDeadlineExceeded, context.DeadlineExceeded},
		{"canceled and stale", errors.Join(state.ErrStale, context.Canceled), connect.CodeCanceled, context.Canceled},
	}
	for _, tc := range cases {
		got := ToConnectError(tc.err)
		if got.Code() != tc.code {
			t.Errorf("%s: code = %v, want %v", tc.name, got.Code(), tc.code)
		}
		if strings.Contains(got.Error(), "SECRET-TEXT") {
			t.Errorf("%s: message carries the wrapped text: %q", tc.name, got.Error())
		}
		if back := FromConnectError(got); !errors.Is(back, tc.ctx) {
			t.Errorf("%s: FromConnectError = %v, want %v", tc.name, back, tc.ctx)
		}
	}
}

func TestFromConnectErrorRoundTripsEverySentinel(t *testing.T) {
	for _, tc := range sentinelCases {
		back := FromConnectError(ToConnectError(fmt.Errorf("%w SECRET-TEXT", tc.sentinel)))
		if !errors.Is(back, tc.sentinel) {
			t.Errorf("%v: round trip = %v", tc.sentinel, back)
		}
		if strings.Contains(back.Error(), "SECRET-TEXT") {
			t.Errorf("%v: round trip carries the wrapped text: %q", tc.sentinel, back)
		}
	}
}

func TestFromConnectErrorReasonsAndFallbacks(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"nil", nil, nil},
		{"internal", ToConnectError(errors.New("boom")), state.ErrUnavailable},
		{"unauthenticated", newReasonError(connect.CodeUnauthenticated, ReasonUnauthenticated), state.ErrIncompatible},
		{"request too large", newReasonError(connect.CodeResourceExhausted, ReasonRequestTooLarge), state.ErrInvalid},
		{"response too large", newReasonError(connect.CodeResourceExhausted, ReasonResponseTooLarge), state.ErrInvalid},
		{"unknown reason", newReasonError(connect.CodeAborted, "SOMETHING_NEW"), state.ErrUnavailable},
		{"no detail unavailable", connect.NewError(connect.CodeUnavailable, errors.New("dial")), state.ErrUnavailable},
		{"no detail unauthenticated", connect.NewError(connect.CodeUnauthenticated, errors.New("no")), state.ErrIncompatible},
		{"no detail aborted", connect.NewError(connect.CodeAborted, errors.New("proxy")), state.ErrUnavailable},
		{"wire deadline", connect.NewWireError(connect.CodeDeadlineExceeded, errors.New("late")), context.DeadlineExceeded},
		{"plain error", errors.New("transport SECRET-TEXT"), state.ErrUnavailable},
		{"plain context error", fmt.Errorf("x: %w", context.Canceled), context.Canceled},
	}
	for _, tc := range cases {
		got := FromConnectError(tc.err)
		if tc.want == nil {
			if got != nil {
				t.Errorf("%s: got %v, want nil", tc.name, got)
			}

			continue
		}
		if !errors.Is(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
		if strings.Contains(got.Error(), "SECRET-TEXT") {
			t.Errorf("%s: result carries the original text: %q", tc.name, got)
		}
	}
}

func TestReasonErrorsCarryTheirDetail(t *testing.T) {
	for _, reason := range []string{ReasonUnauthenticated, ReasonRequestTooLarge, ReasonResponseTooLarge} {
		err := newReasonError(connect.CodeResourceExhausted, reason)
		if got := errorReason(t, err); got != reason {
			t.Errorf("reason = %q, want %q", got, reason)
		}
		if err.Message() == "" {
			t.Errorf("%s: empty message", reason)
		}
	}
}

// An error without an ErrorDetail did not come from the daemon's handlers: a
// proxy, the Connect runtime or an interceptor produced it. A wire error was
// received in a response; the others the client's own runtime made up.
func TestFromConnectErrorMapsCodesWithoutDetail(t *testing.T) {
	cases := []struct {
		code connect.Code
		want error
		wire bool
	}{
		{code: connect.CodeInvalidArgument, want: state.ErrInvalid, wire: true},
		// The client reports a response it cannot decompress or unmarshal as
		// InvalidArgument: the request was not at fault.
		{code: connect.CodeInvalidArgument, want: state.ErrUnavailable},
		// The client's own read limit.
		{code: connect.CodeResourceExhausted, want: state.ErrInvalid},
		{code: connect.CodeResourceExhausted, want: state.ErrInvalid, wire: true},
		{code: connect.CodeUnauthenticated, want: state.ErrIncompatible},
		// A reverse proxy answers 404 (Unimplemented) while the daemon
		// container is down: that is not an incompatible daemon.
		{code: connect.CodeUnimplemented, want: state.ErrUnavailable},
		{code: connect.CodeInternal, want: state.ErrUnavailable},
		{code: connect.CodeNotFound, want: state.ErrUnavailable},
		{code: connect.CodePermissionDenied, want: state.ErrUnavailable},
		{code: connect.CodeUnknown, want: state.ErrUnavailable},
		{code: connect.CodeAlreadyExists, want: state.ErrUnavailable},
		{code: connect.CodeFailedPrecondition, want: state.ErrUnavailable},
		{code: connect.CodeAborted, want: state.ErrUnavailable},
		{code: connect.CodeOutOfRange, want: state.ErrUnavailable},
		{code: connect.CodeUnavailable, want: state.ErrUnavailable},
		{code: connect.CodeDataLoss, want: state.ErrUnavailable},
	}
	sentinels := []error{
		state.ErrStale, state.ErrInvalid, state.ErrNotFound,
		state.ErrUnavailable, state.ErrIncompatible, state.ErrEpochChanged,
	}
	for _, tc := range cases {
		newError := connect.NewError
		if tc.wire {
			newError = connect.NewWireError
		}
		got := FromConnectError(newError(tc.code, errors.New("proxy SECRET-TEXT")))
		for _, s := range sentinels {
			if is := errors.Is(got, s); is != errors.Is(tc.want, s) {
				t.Errorf("%v (wire %t): errors.Is(%v, %v) = %t, want %v", tc.code, tc.wire, got, s, is, tc.want)
			}
		}
		if strings.Contains(got.Error(), "SECRET-TEXT") {
			t.Errorf("%v (wire %t): result carries the original text: %q", tc.code, tc.wire, got)
		}
	}
}
