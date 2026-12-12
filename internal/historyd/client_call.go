package historyd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"telegram-ollama-reply-bot/internal/state"
)

// callKind says how call treats the epoch pin, transient errors and an
// EPOCH_CHANGED rejection (docs/specs/history_service_integration.md §3).
//
//	kind                 checks/fails pin  binds pin  retries  resent after EPOCH_CHANGED
//	callRead             yes               yes        yes      if the pin is unbound
//	callWriteIdempotent  no                yes        yes      yes
//	callWriteOnce        no                yes        no       yes
//	callCommit           yes               no         no       never
//	callPlainRead        no                no         yes      yes
//	callPlain            no                no         no       yes
//
// A resend is safe for every kind that allows it because the gate rejects a
// wrong epoch before the handler runs.
type callKind int

const (
	// callRead is a history read: Overview, ReadTail, ReadRange,
	// GetMessages, GetMessageWindow, ListReplies, ScanBackward, Search,
	// SearchURLs.
	callRead callKind = iota
	// callWriteIdempotent is a write that is safe to repeat: AppendMessage
	// with a message ID, SetMessageReactions, SetBotReaction.
	callWriteIdempotent
	// callWriteOnce is a write that must not be repeated after it may have
	// run: AppendMessage without a message ID, RememberSearchURLs, Reset,
	// ResetChat.
	callWriteOnce
	// callCommit is SetEarlierSummary: it must land on the epoch the turn
	// read from.
	callCommit
	// callPlainRead is a read outside the turn's history: conversation
	// Stats and the image cache reads.
	callPlainRead
	// callPlain is image Set, Health and Hello.
	callPlain
)

func (k callKind) checksPin() bool { return k == callRead || k == callCommit }

func (k callKind) bindsPin() bool {
	return k == callRead || k == callWriteIdempotent || k == callWriteOnce
}

func (k callKind) retries() bool {
	return k == callRead || k == callWriteIdempotent || k == callPlainRead
}

func (k callKind) plain() bool { return k == callPlainRead || k == callPlain }

// resends reports whether an EPOCH_CHANGED rejection may be resent once.
func (k callKind) resends(pin *state.EpochPin) bool {
	switch k {
	case callCommit:
		return false
	case callRead:
		return pin.Epoch() == ""
	default:
		return true
	}
}

// maxAttempts bounds the attempts of a retried call; an EPOCH_CHANGED resend
// is not one.
const maxAttempts = 3

// helloRPC is the one RPC sent without an epoch header.
const helloRPC = "Hello"

// healthRPC is the liveness probe.
const healthRPC = "Health"

// Errors for a context error the caller did not cause: the client's own
// budget ran out, or the request was canceled under a live caller.
var (
	errRemoteTimeout  = fmt.Errorf("historyd: timeout: %w", state.ErrUnavailable)
	errRemoteCanceled = fmt.Errorf("historyd: request canceled: %w", state.ErrUnavailable)
)

// NotSent reports that err is a failed client call whose request certainly
// never reached the daemon: the call's transport cause holds a *net.OpError of
// a dial or a *net.DNSError. Nothing else qualifies: a reset or EOF on a reused
// connection, a timeout, a Hello error (it drops the cause), nil and foreign
// errors are all false. It is only meaningful for a call that is sent once
// (callWriteOnce, callPlain), as a retried call may have failed on an attempt
// after an earlier one was sent.
func NotSent(err error) bool {
	var ce *callError
	if !errors.As(err, &ce) || ce.cause == nil {
		return false
	}
	var dns *net.DNSError
	if errors.As(ce.cause, &dns) {
		return true
	}
	var op *net.OpError

	return errors.As(ce.cause, &op) && op.Op == "dial"
}

// callError is a failed call's mapped error plus what only Hello reports: the
// Connect code and, on a transport failure, the cause. Its text and its
// errors.Is chain are those of the mapped error alone.
type callError struct {
	err   error
	code  connect.Code
	cause error
}

func (e *callError) Error() string { return e.err.Error() }

func (e *callError) Unwrap() error { return e.err }

// call sends msg through fn under the client's budget and the caller's epoch
// pin, as kind says. retried reports that a transient retry happened (an
// EPOCH_CHANGED resend is not one), so an AlreadyPresent answer can be told
// from the echo of an earlier attempt.
//
// Errors are state sentinels with constant text, or context.Canceled and
// context.DeadlineExceeded when the caller caused them. A deadline is the
// caller's when its own deadline was the binding one or has passed; the
// client's budget running out is ErrUnavailable.
//
// The final outcome is reported once to the client's observer (Client.observe),
// not once per attempt. A pin failure raised before anything is sent is the
// caller's turn failing, not the daemon, and is not reported.
func call[Req, Res any](
	ctx context.Context,
	c *Client,
	name string,
	kind callKind,
	fn func(context.Context, *connect.Request[Req]) (*connect.Response[Res], error),
	msg *Req,
) (res *Res, retried bool, err error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	reported := true
	defer func() {
		if reported {
			c.observe(name, err)
		}
	}()
	pin := state.EpochPinFrom(ctx)
	if kind.checksPin() {
		if err := pin.Err(); err != nil {
			reported = false

			return nil, false, err
		}
	}
	msg, ok := any(repairUTF8(any(msg).(proto.Message))).(*Req)
	if !ok {
		panic("historyd: repairUTF8 changed the message type")
	}

	callerDeadline, hasDeadline := ctx.Deadline()
	callerBound := hasDeadline && !callerDeadline.After(time.Now().Add(c.timeout))
	opCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	resent := false
	for attempt := 1; ; {
		sent := c.Epoch()
		if kind.checksPin() {
			if bound := pin.Epoch(); bound != "" && bound != sent {
				pin.Fail(errRemoteEpochChanged)
				reported = false

				return nil, retried, errRemoteEpochChanged
			}
		}
		req := connect.NewRequest(msg)
		c.setHeaders(req.Header(), sent, name != helloRPC)
		out, err := fn(opCtx, req)
		if err == nil {
			if kind.bindsPin() && !pin.Bind(sent) && kind.checksPin() {
				pin.Fail(errRemoteEpochChanged)

				return nil, retried, errRemoteEpochChanged
			}

			return out.Msg, retried, nil
		}

		code := connect.CodeOf(err)
		c.logger.DebugContext(ctx, "historyd call failed", "rpc", name, "code", code.String())
		mapped := classifyError(ctx, err, callerBound, hasDeadline, callerDeadline)
		if errors.Is(mapped, context.Canceled) || errors.Is(mapped, context.DeadlineExceeded) {
			return nil, retried, mapped
		}
		failed := &callError{err: mapped, code: code, cause: transportCause(err)}

		switch {
		case errors.Is(mapped, state.ErrEpochChanged):
			daemon := metaEpoch(err)
			c.adoptEpoch(ctx, sent, daemon)
			if daemon != "" && !resent && kind.resends(pin) {
				resent = true

				continue
			}
			if kind.checksPin() {
				pin.Fail(mapped)
			}

			return nil, retried, failed
		case errors.Is(mapped, state.ErrIncompatible):
			if !kind.plain() {
				pin.Fail(mapped)
			}

			return nil, retried, failed
		}

		if !kind.retries() || !errors.Is(mapped, state.ErrUnavailable) || attempt >= maxAttempts {
			return nil, retried, failed
		}
		pause := c.retryPauses[attempt-1]
		if deadline, ok := opCtx.Deadline(); ok && time.Until(deadline) <= pause {
			return nil, retried, failed
		}
		if !sleep(opCtx, pause) {
			if err := ctx.Err(); err != nil {
				return nil, retried, err
			}

			return nil, retried, failed
		}
		attempt++
		retried = true
	}
}

// setHeaders sets the gate headers; the epoch only when known and wanted.
func (c *Client) setHeaders(h http.Header, epoch string, withEpoch bool) {
	h.Set(headerAuthorization, bearerPrefix+c.token)
	h.Set(HeaderProtocol, protocolHeader)
	if withEpoch && epoch != "" {
		h.Set(HeaderEpoch, epoch)
	}
}

// classifyError maps a call error to the storage vocabulary. Which deadline
// was binding decides a DeadlineExceeded, local or from the wire (the daemon
// enforces Connect-Timeout-Ms and can answer first), not ctx.Err() at the
// moment of the answer. A Canceled is the caller's only when its context is
// done.
func classifyError(ctx context.Context, err error, callerBound, hasDeadline bool, callerDeadline time.Time) error {
	mapped := FromConnectError(err)
	switch {
	case errors.Is(mapped, context.DeadlineExceeded):
		if callerBound || (hasDeadline && !time.Now().Before(callerDeadline)) {
			return context.DeadlineExceeded
		}

		return errRemoteTimeout
	case errors.Is(mapped, context.Canceled):
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}

		return errRemoteCanceled
	}

	return mapped
}

// metaEpoch returns the daemon epoch an error response carried, or "".
func metaEpoch(err error) string {
	var ce *connect.Error
	if !errors.As(err, &ce) {
		return ""
	}

	return ce.Meta().Get(HeaderEpoch)
}

// transportCause returns the cause of a failure the client raised itself
// (connection refused, no such host, its own deadline), or nil for an error
// the server sent. Connect v1.21.1 usually replaces the *url.Error of a
// failed http.Client.Do with its inner error already; when a *url.Error is
// left anywhere in the chain, only its inner error is kept, because the URL
// may hold a password.
func transportCause(err error) error {
	var ce *connect.Error
	if !errors.As(err, &ce) || connect.IsWireError(ce) {
		return nil
	}
	cause := ce.Unwrap()
	var ue *url.Error
	if errors.As(cause, &ue) {
		return ue.Err
	}

	return cause
}

// sleep waits for d; false when ctx ends first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
