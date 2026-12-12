package app

import (
	"log/slog"
	"sync/atomic"
	"time"

	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/telegram/adminalert"
)

// The alert keys of the history service (docs/specs/admin_alerts.md).
const (
	alertHistorydUnavailable  adminalert.Key = "historyd.unavailable"
	alertHistorydIncompatible adminalert.Key = "historyd.incompatible"
	alertHistorydEpochChanged adminalert.Key = "historyd.epoch_changed"
)

// The constant texts of the history service alerts.
const (
	historydUnavailableTitle  = "History service unreachable"
	historydUnavailableHint   = "The bot is paused: it reads no new messages, and commands (including /stats) wait until the history service answers again."
	historydIncompatibleTitle = "History service rejects the bot"
	historydIncompatibleHint  = "The bot is paused. Check STATE__REMOTE__AUTH_TOKEN and that the bot and historyd versions use the same protocol."
	historydEpochChangedTitle = "History service restarted"
	historydEpochChangedHint  = "Conversation history and the image cache were reset."
)

// historyAlertSpecs are the specs of the history service alerts.
func historyAlertSpecs() []adminalert.Spec {
	return []adminalert.Spec{
		{
			Key:               alertHistorydUnavailable,
			Kind:              adminalert.KindIncident,
			Title:             historydUnavailableTitle,
			Hint:              historydUnavailableHint,
			Grace:             2 * time.Minute,
			ResolveHold:       adminalert.DefaultResolveHold,
			UpdateLossWarning: true,
		},
		{
			Key:               alertHistorydIncompatible,
			Kind:              adminalert.KindIncident,
			Title:             historydIncompatibleTitle,
			Hint:              historydIncompatibleHint,
			ResolveHold:       adminalert.DefaultResolveHold,
			UpdateLossWarning: true,
		},
		{
			Key:      alertHistorydEpochChanged,
			Kind:     adminalert.KindEvent,
			Title:    historydEpochChangedTitle,
			Hint:     historydEpochChangedHint,
			Cooldown: 10 * time.Minute,
		},
	}
}

// registerHistoryAlerts registers the history service alerts with a.
func registerHistoryAlerts(a *adminalert.Alerter) error {
	for _, spec := range historyAlertSpecs() {
		if err := a.Register(spec); err != nil {
			return err
		}
	}

	return nil
}

// hasAlertRecipients reports whether ids holds an administrator an alert can
// be sent to (a positive ID).
func hasAlertRecipients(ids []int64) bool {
	for _, id := range ids {
		if id > 0 {
			return true
		}
	}

	return false
}

// historyAlerts turns the history service's availability changes and
// restarts into logs, Sentry messages and admin alerts.
type historyAlerts struct {
	alerter *adminalert.Alerter
	logger  *slog.Logger
	// capture sends a constant message to Sentry.
	capture func(string)
	// shuttingDown is set by beginShutdown.
	shuttingDown atomic.Bool
}

// beginShutdown quiets the pauses: from now on the daemon going away is
// expected (it may stop together with the bot), so onChange only logs it at
// INFO. It is idempotent and safe from any goroutine.
func (h *historyAlerts) beginShutdown() {
	h.shuttingDown.Store(true)
}

// onChange is the monitor's OnChange. A pause raises its own incident before
// it resolves the other one, so an open incident never disappears in between.
// Once shutdown began, a pause is logged at INFO and nothing else; a recovery
// still resolves.
func (h *historyAlerts) onChange(prev, next state.AvailabilityStatus) {
	if next.State != state.Available && h.shuttingDown.Load() {
		h.logger.Info("history service paused during shutdown",
			"state", next.State.String(), "previous_state", prev.State.String(), "since", next.Since)

		return
	}
	switch next.State {
	case state.Unavailable:
		h.logger.Error("history service unavailable, the bot is paused",
			"since", next.Since, "previous_state", prev.State.String())
		h.capture("historyd unavailable")
		h.alerter.Raise(alertHistorydUnavailable, adminalert.Fields{Since: next.Since})
		h.alerter.Resolve(alertHistorydIncompatible)
	case state.Incompatible:
		h.logger.Error("history service rejects the bot, the bot is paused",
			"since", next.Since, "previous_state", prev.State.String())
		h.capture("historyd rejects the bot")
		h.alerter.Raise(alertHistorydIncompatible, adminalert.Fields{Since: next.Since})
		h.alerter.Resolve(alertHistorydUnavailable)
	case state.Available:
		h.logger.Info("history service available again",
			"previous_state", prev.State.String(), "paused_since", prev.Since)
		h.alerter.Resolve(alertHistorydUnavailable)
		h.alerter.Resolve(alertHistorydIncompatible)
	}
}

// onEpochChange is the client's restart hook; the client logs the restart
// and the backend reports it to Sentry.
func (h *historyAlerts) onEpochChange() {
	h.alerter.Notify(alertHistorydEpochChanged)
}
