package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"telegram-ollama-reply-bot/internal/telegram/adminalert"
)

// historyFlushBudget bounds the outbox's final flush.
const historyFlushBudget = 3 * time.Second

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
// live copy bounded by the flush budget. The monitor has watched the daemon
// through the drain, so the flush decides on a current availability.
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
			// The totals show what the worker flushed during the drain too.
			totals := box.QueueStats()
			s.logger.Log(ctx, level, "history outbox closed", "flushed", flushed, "lost", lost,
				slog.Group("totals",
					"queued", totals.Queued, "flushed", totals.Flushed,
					"dropped", totals.Dropped, "lost", totals.Lost))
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
