package historyd

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
)

// Server limits (docs/specs/volatile_history_service.md, "Limits and error
// details").
const (
	// MaxRequestBytes bounds one request message.
	MaxRequestBytes = 4 << 20
	// MaxResponseBytes bounds one response message. A larger response is a
	// ResourceExhausted error, never a truncated read.
	MaxResponseBytes = 16 << 20
	// RequestTimeout is the ceiling on every request context; a shorter
	// client deadline stays shorter.
	RequestTimeout = 30 * time.Second
)

// responseLimit rejects a unary response larger than MaxResponseBytes with
// ResourceExhausted/RESPONSE_TOO_LARGE. connect.WithSendMaxBytes is the
// backstop; this check runs first so the error carries its reason.
func responseLimit() connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			res, err := next(ctx, req)
			if err != nil || res == nil {
				return res, err
			}
			if m, ok := res.Any().(proto.Message); ok && proto.Size(m) > MaxResponseBytes {
				return nil, newReasonError(connect.CodeResourceExhausted, ReasonResponseTooLarge)
			}

			return res, nil
		}
	}
}

// panicRecovery turns a panic, in the gate or in an RPC handler, into
// Internal/INTERNAL with the constant message. The panic value may carry
// request content: it is neither logged nor sent; the log line names the RPC
// and counts the panics.
type panicRecovery struct {
	logger *slog.Logger
	count  atomic.Int64
}

func (p *panicRecovery) record(ctx context.Context, rpc string) *connect.Error {
	p.logger.ErrorContext(ctx, "historyd rpc panicked", "rpc", rpc, "panics", p.count.Add(1))

	return newReasonError(connect.CodeInternal, ReasonInternal)
}
