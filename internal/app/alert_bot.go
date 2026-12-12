package app

import (
	"time"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/execution"
	"telegram-ollama-reply-bot/internal/logging"
	"telegram-ollama-reply-bot/internal/support/secretscrub"
	"telegram-ollama-reply-bot/internal/telegram/adminalert"
	"telegram-ollama-reply-bot/internal/telegram/bot"
	"telegram-ollama-reply-bot/internal/telegram/transport"

	"github.com/getsentry/sentry-go"
	tg "github.com/mymmrac/telego"
)

// newAlertBot returns the Telegram client of the admin alerts. It has its own
// HTTP client, connection and health, never the polling ones, so a stuck
// polling connection cannot hold an alert back (docs/specs/admin_alerts.md).
func newAlertBot(token string, logs *logging.Manager) (*tg.Bot, error) {
	health := transport.NewPollingHealth(logs.Logger("telegram/adminalert/transport"), bot.PollRequestTimeout)

	return tg.NewBot(token,
		tg.WithLogger(bot.NewLogger(logs.Logger("telegram/adminalert").With("source", "telego"), token)),
		tg.WithHTTPClient(transport.NewHTTPClient(health)),
	)
}

// captureSentryMessage sends a constant message to Sentry.
func captureSentryMessage(message string) {
	sentry.CaptureMessage(message)
}

// newHistoryAlerter builds the admin alerter: messages are scrubbed, alerts
// that reach nobody and reminders go to Sentry, and every sent alert is a
// MessageSent event like any other bot message.
func newHistoryAlerter(cfg *config.Config, scrubber *secretscrub.Scrubber, logs *logging.Manager, events execution.Dispatcher) (*adminalert.Alerter, error) {
	sender, err := newAlertBot(cfg.Bot.Telegram.Token, logs)
	if err != nil {
		return nil, err
	}

	return adminalert.New(adminalert.Config{
		Sender:   sender,
		AdminIDs: cfg.Bot.AdminIDs,
		Logger:   logs.Logger("telegram/adminalert"),
		Scrub:    scrubber.Scrub,
		OnUndelivered: func(key adminalert.Key) {
			captureSentryMessage("admin alert reached no administrator: " + string(key))
		},
		OnReminder: func(key adminalert.Key, _ time.Duration) {
			captureSentryMessage("admin alert still open: " + string(key))
		},
		OnSent: func(chatID int64, messageID int) {
			events.Publish(execution.MessageSent{
				RunContext: execution.RunContext{ChatID: chatID},
				At:         time.Now(),
				MessageID:  messageID,
			})
		},
	})
}
