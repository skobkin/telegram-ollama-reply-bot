package app

import (
	"log/slog"

	"telegram-ollama-reply-bot/internal/config"
)

// warnAboutUnreadEnv logs, in one line and by name only, every set
// environment variable under the bot's prefixes that the configuration does
// not read: a retired setting that now lives in the admin menu, or a typo.
func warnAboutUnreadEnv(environ []string, logger *slog.Logger) {
	unread := config.UnreadEnvVars(environ)
	if len(unread) == 0 {
		return
	}

	logger.Warn(
		"environment variables are set but not read: remove them; retired settings live in the admin menu now (see UPGRADE.md)",
		"variables", unread,
	)
}
