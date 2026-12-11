package app

import (
	"errors"
	"log/slog"

	"github.com/getsentry/sentry-go"

	psqlite "telegram-ollama-reply-bot/internal/persistence/sqlite"
)

// nonRootUID is the uid and gid the container image runs the bot as.
const nonRootUID = 10001

// warnIfRoot logs a warning when the process runs as root. Images before
// 0.35.0 ran as root, so an install that still sets `user: "0:0"` (or owns
// its data volume as root) keeps working, but should migrate. The effective
// uid source is injected for tests.
func warnIfRoot(logger *slog.Logger, geteuid func() int) {
	if geteuid() != 0 {
		return
	}

	logger.Warn("the bot runs as root; running it as uid/gid 10001 is recommended: "+
		"chown the data volume to 10001:10001 and remove the `user:` override from the Compose file",
		"uid", geteuid(), "recommended_uid", nonRootUID)
}

// captureException reports an error to Sentry; tests replace it.
var captureException = func(err error) { sentry.CaptureException(err) }

// reportStoreOpenFailure logs a failed store open and reports it to Sentry,
// except for an unwritable store: that is an operator environment error (the
// message names the fix), not something to triage as a bug.
func reportStoreOpenFailure(logger *slog.Logger, err error) {
	logger.Error("failed to initialize persistent store", "error", err)
	if errors.Is(err, psqlite.ErrStoreNotWritable) {
		return
	}
	captureException(err)
}
