package app

import (
	"context"
	"log/slog"
	"sync"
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
}

// onChange is the monitor's OnChange. A pause raises its own incident before
// it resolves the other one, so an open incident never disappears in between.
func (h historyAlerts) onChange(prev, next state.AvailabilityStatus) {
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
func (h historyAlerts) onEpochChange() {
	h.alerter.Notify(alertHistorydEpochChanged)
}

// historyFlushBudget bounds the outbox's final flush.
const historyFlushBudget = 3 * time.Second

// stopFunc adapts a function to the dispatcher's Stop.
type stopFunc func()

func (f stopFunc) Stop() { f() }

// historyShutdown stops what Run creates around the history backend, in
// order: the outbox's final flush, the monitor, the alerter, then the event
// dispatcher and the stores. Run fills it in as it creates them and defers
// close, so an early return stops whatever exists; nil members are skipped.
type historyShutdown struct {
	logger     *slog.Logger
	dispatcher interface{ Stop() }
	alerter    *adminalert.Alerter
	backend    stateBackend
	// flushBudget bounds the final flush; zero means historyFlushBudget.
	flushBudget time.Duration

	stopOnce, closeOnce sync.Once
}

// stopHistory flushes the outbox, stops the monitor and closes the alerter,
// once. ctx is the app context, usually canceled by now: the flush runs on a
// live copy bounded by the flush budget.
func (s *historyShutdown) stopHistory(ctx context.Context) {
	s.stopOnce.Do(func() {
		if box := s.backend.outbox; box != nil {
			budget := s.flushBudget
			if budget <= 0 {
				budget = historyFlushBudget
			}
			flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), budget)
			flushed, lost := box.Close(flushCtx)
			cancel()
			level := slog.LevelInfo
			if lost > 0 {
				level = slog.LevelWarn
			}
			s.logger.Log(ctx, level, "history outbox closed", "flushed", flushed, "lost", lost)
		}
		if s.backend.monitor != nil {
			s.backend.monitor.Stop()
		}
		if s.alerter != nil {
			s.alerter.Close()
		}
	})
}

// close runs stopHistory, then stops the dispatcher and closes the stores,
// once.
func (s *historyShutdown) close(ctx context.Context) {
	s.closeOnce.Do(func() {
		s.stopHistory(ctx)
		if s.dispatcher != nil {
			s.dispatcher.Stop()
		}
		if s.backend.close != nil {
			s.backend.close()
		}
	})
}
