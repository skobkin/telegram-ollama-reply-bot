package logging

import (
	"io"
	"log/slog"
	"os"

	"telegram-ollama-reply-bot/internal/support/secretscrub"
)

// Options configures logger construction and global default replacement.
type Options struct {
	Level      string
	Writer     io.Writer
	SetDefault bool
	// Scrubber, when non-nil, wraps every handler so registered secret
	// values are replaced in messages and attributes before they reach any
	// writer. The manager keeps the scrubber across Configure calls, so
	// runtime logger reconfiguration never drops scrubbing.
	Scrubber *secretscrub.Scrubber
}

func buildLogger(opts Options, level slog.Leveler, scrubber *secretscrub.Scrubber) *slog.Logger {
	return slog.New(buildHandler(opts, level, scrubber))
}

func buildHandler(opts Options, level slog.Leveler, scrubber *secretscrub.Scrubber) slog.Handler {
	writer := opts.Writer
	if writer == nil {
		writer = os.Stdout
	}

	var handler slog.Handler = slog.NewJSONHandler(writer, &slog.HandlerOptions{
		Level: level,
	})

	if scrubber != nil {
		handler = newScrubHandler(scrubber, handler)
	}

	return handler
}
