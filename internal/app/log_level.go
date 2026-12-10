package app

import (
	"context"
	"log/slog"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// levelSetter changes the process log level (logging.Manager).
type levelSetter interface {
	SetLevel(raw string) error
}

// followLogLevel applies the stored log level now and returns the hook that
// applies every later change of the log_level setting at once, logging the
// admin who made it. When the settings cannot be read, the boot level stays
// with a warning. The caller installs the hook with OnGlobalSettingChanged.
func followLogLevel(ctx context.Context, admin *adminconfig.Service, levels levelSetter, logger *slog.Logger) func(context.Context, string, string, int64) {
	runtime, err := admin.ResolveRuntime(ctx)
	if err != nil {
		logger.Warn("cannot read the stored log level, keeping the boot level", "error", err)
	} else if err := levels.SetLevel(runtime.LogLevel); err != nil {
		logger.Warn("stored log level is not usable, keeping the boot level", "error", err)
	}

	return func(_ context.Context, field, value string, actorID int64) {
		if field != "log_level" {
			return
		}
		// The change is logged at INFO under whichever of the two levels
		// shows it: before a switch to a quieter level, after a switch to a
		// more verbose one.
		quieter := value == adminconfig.LogLevelWarn || value == adminconfig.LogLevelError
		if quieter {
			logger.Info("log level changed", "level", value, "actor_id", actorID)
		}
		if err := levels.SetLevel(value); err != nil {
			logger.Warn("log level change not applied", "error", err, "actor_id", actorID)

			return
		}
		if !quieter {
			logger.Info("log level changed", "level", value, "actor_id", actorID)
		}
	}
}
