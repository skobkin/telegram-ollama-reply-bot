package app

import (
	"context"
	"log/slog"
	"sync"

	"telegram-ollama-reply-bot/internal/httpserver"

	"github.com/getsentry/sentry-go"
)

// serveHTTP binds the listener, so that a bind failure is a startup error,
// and serves it in the background until stop is called or ctx is canceled.
// stop cancels the server's own context, waits for the graceful shutdown to
// finish and is safe to call more than once.
func serveHTTP(ctx context.Context, server *httpserver.Server, logger *slog.Logger) (stop func(), err error) {
	if err := server.Listen(); err != nil {
		return func() {}, err
	}

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)

		// A serve error after startup has nowhere to go but the log; the
		// health check then reports the bot as unreachable.
		if err := server.Run(runCtx); err != nil {
			logger.Error("http listener stopped with error", "error", err)
			sentry.CaptureException(err)
		}
	}()

	var once sync.Once

	return func() {
		once.Do(cancel)
		<-done
	}, nil
}
