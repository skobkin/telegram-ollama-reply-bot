package bot

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net"
	"os"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/support/errreport"

	"github.com/getsentry/sentry-go"
	t "github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"
)

// handlerDrainTimeout bounds how long shutdown waits for the update handlers
// to return after they were cancelled. A handler stuck in a call that ignores
// its context would otherwise hold the process until the container runtime
// kills it, skipping every later shutdown step (statistics flush, store
// close, Sentry flush).
//
// Sizing: cancelled handlers normally return at once. The longest steps that
// do not follow the cancellation are the preview cleanup of a failing turn:
// previewFinalizeJoinTimeout (5.5 s, the bounded join of the preview worker)
// followed by previewDeleteTimeout (3 s, the best-effort delete that runs on
// a detached context.Background deadline). Together 8.5 s, above the ~8 s
// the plan allowed for, so the constant is that bound plus a 1.5 s margin.
// TestHandlerDrainTimeoutCoversPreviewCleanup keeps the three in step.
const handlerDrainTimeout = 10 * time.Second

// remoteRecordDrainMargin is what the drain adds to the history record budget
// with the remote backend (see drainTimeout).
const remoteRecordDrainMargin = 4 * time.Second

// drainTimeout is the shutdown wait for handlers: the field set by tests, or
// the default. With the remote history backend a cancelled handler can still
// spend the whole record budget (state.RecordBudget: 2 × STATE__REMOTE__TIMEOUT
// + 1 s) recording a message Telegram already confirmed, so the wait covers
// that budget plus a margin: max(10 s, 2 × STATE__REMOTE__TIMEOUT + 5 s).
func (b *Bot) drainTimeout() time.Duration {
	if b.handlerDrainTimeout > 0 {
		return b.handlerDrainTimeout
	}
	if record := state.RecordBudget(b.history, 0); record > 0 {
		return max(handlerDrainTimeout, record+remoteRecordDrainMargin)
	}

	return handlerDrainTimeout
}

// countRunningHandlers is the first middleware of the route chain, so it
// wraps every update's whole processing. The count is only what the shutdown
// warning reports when the drain deadline passes.
func (b *Bot) countRunningHandlers(ctx *th.Context, update t.Update) error {
	b.runningHandlers.Add(1)
	defer b.runningHandlers.Add(-1)

	return ctx.Next(update)
}

// stopHandlers stops update handling and waits for the running handlers for
// at most the drain timeout, then lets shutdown go on without them. The wait
// uses a fresh context: the bot context is already cancelled here, and telego
// returns at once from a done context without waiting for anyone.
func (b *Bot) stopHandlers(logger *slog.Logger, bh *th.BotHandler) {
	logger.Info("stopping bot handler")

	deadline := b.drainTimeout()
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()

	err := bh.StopWithContext(ctx)
	switch {
	case err == nil:
	case errors.Is(err, context.DeadlineExceeded):
		// Handlers that outlive this point see closing stores and a stopped
		// event dispatcher; their expected failures are logged quietly.
		b.shuttingDown.Store(true)
		// A count only: no update content, chat or user identifiers.
		logger.Warn("update handlers still running after the shutdown deadline",
			"running", b.runningHandlers.Load(),
			"deadline", deadline)
	default:
		logger.Error("cannot stop bot handler", "error", err)
		sentry.CaptureException(err)
	}
}

// isShutdownError reports whether err is a cancellation or a closed-resource
// failure, the outcomes expected from a handler that outlives the shutdown
// steps after it.
func isShutdownError(err error) bool {
	return errreport.IsContextError(err) ||
		errors.Is(err, sql.ErrConnDone) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, os.ErrClosed) ||
		// database/sql keeps this error unexported.
		(err != nil && strings.Contains(err.Error(), "sql: database is closed"))
}

// reportError logs a handler failure at ERROR and reports it to Sentry, as
// every call site did on its own. Once a handler outlived the shutdown
// deadline, cancellation and closed-resource errors are the expected end of
// that handler: they are logged at DEBUG and not reported.
func (b *Bot) reportError(logger *slog.Logger, msg string, err error, attrs ...any) {
	args := append([]any{"error", err}, attrs...)
	if b.shuttingDown.Load() && isShutdownError(err) {
		logger.Debug(msg, append(args, "reason", "shutting down")...)

		return
	}

	logger.Error(msg, args...)
	errreport.Capture(err)
}

// handleUpdateError is the bot handler's error hook, replacing telego's
// default (an ERROR log through the telego logger) with the same record,
// except that after the shutdown deadline a closed-resource or cancellation
// error of a late handler is logged at DEBUG.
func (b *Bot) handleUpdateError(_ *th.Context, update t.Update, err error) {
	if b.shuttingDown.Load() && isShutdownError(err) {
		b.logger.Debug("update failed while shutting down", "update_id", update.UpdateID, "error", err)

		return
	}

	b.api.Logger().Errorf("Error processing update %d, err: %s", update.UpdateID, err)
}

// DrainTimeout is how long shutdown waits for in-flight work to wind down
// (see drainTimeout). The app aligns the wait for scheduled task runs with it.
func (b *Bot) DrainTimeout() time.Duration {
	return b.drainTimeout()
}

// MarkShuttingDown tells the bot that work it started outlives the shutdown
// (the app gave up waiting for a scheduled task run), so the cancellation and
// closed-resource errors of that work are expected and are not reported.
func (b *Bot) MarkShuttingDown() {
	b.shuttingDown.Store(true)
}
