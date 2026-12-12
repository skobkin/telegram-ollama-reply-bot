package bot

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"telegram-ollama-reply-bot/internal/state"

	t "github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"
)

// catchUpStepTimeout bounds how long catch-up waits for one released update
// to be recorded before it lets the next one through.
const catchUpStepTimeout = 30 * time.Second

// catchUpClockMargin is how much later than the reopening an update must be
// dated to count as fresh. It absorbs a bot clock running behind Telegram's.
const catchUpClockMargin = 5 * time.Second

// GateStats are the update gate's counters.
type GateStats struct {
	// Closures counts the times the gate closed.
	Closures int64
	// ClosedFor is the total time of the closures that ended.
	ClosedFor time.Duration
	// ClosedSince is when the current closure began; zero while open.
	ClosedSince time.Time
	// CatchUpUpdates counts the updates released one at a time after a
	// closure.
	CatchUpUpdates int64
}

// updateGate sits between telego's long polling channel and the bot handler
// (docs/specs/history_service_integration.md §5). While the history source
// is not available it does not receive at all: with an unbuffered polling
// channel telego then blocks on its first send, and the batch stays
// unconfirmed until it is taken. After a closure the backlog is released one
// update at a time, each waiting until it is recorded, so history keeps
// Telegram's order.
type updateGate struct {
	in     <-chan t.Update
	out    chan t.Update
	src    state.AvailabilitySource
	logger *slog.Logger

	mu       sync.Mutex
	counters GateStats
}

func newUpdateGate(in <-chan t.Update, src state.AvailabilitySource, logger *slog.Logger) *updateGate {
	return &updateGate{in: in, out: make(chan t.Update), src: src, logger: logger}
}

// updates is the gate's output, closed only after the input closed.
func (g *updateGate) updates() <-chan t.Update { return g.out }

// stats returns a snapshot of the counters.
func (g *updateGate) stats() GateStats {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.counters
}

// catchUp is the serialized release after a closure.
type catchUp struct {
	active     bool
	reopenedAt time.Time
	serialized int64
}

// run forwards updates until the input closes, then closes the output. When
// ctx ends it stops delivering and drains the input until it closes: telego
// closes it after its own context ends.
func (g *updateGate) run(ctx context.Context) {
	defer close(g.out)

	if !g.forward(ctx) {
		for range g.in {
		}
	}
}

// forward reports true when the input closed and false when ctx ended.
func (g *updateGate) forward(ctx context.Context) bool {
	var c catchUp
	for {
		changed := g.src.Changed()
		if s := g.src.Status().State; s != state.Available {
			g.pause(s)
			select {
			case <-changed:
				continue
			case <-ctx.Done():
				return false
			}
		}
		if reopenedAt, reopened := g.resume(); reopened {
			c.active = true
			c.reopenedAt = reopenedAt
		}

		select {
		case update, ok := <-g.in:
			if !ok {
				return true
			}
			// Received while available: it is delivered even if the source
			// changes now; its writes are covered by the outbox.
			if !g.deliver(ctx, update, &c) {
				return false
			}
		case <-changed:
		case <-ctx.Done():
			return false
		}
	}
}

// deliver hands update to the handler, serialized while catching up. It
// reports false when ctx ended.
func (g *updateGate) deliver(ctx context.Context, update t.Update, c *catchUp) bool {
	if !c.active {
		return g.send(ctx, update)
	}
	// updateDate has whole-second precision while reopenedAt does not, and
	// Unix truncates the threshold: an update up to 1 s short of the margin
	// can count as fresh. Harmless: the margin is only a guard against clock
	// skew.
	if updateDate(update) >= c.reopenedAt.Add(catchUpClockMargin).Unix() {
		g.logger.Info("update catch-up finished", "serialized_updates", c.serialized)
		*c = catchUp{}

		return g.send(ctx, update)
	}

	sig := newReleaseSignal()
	if !g.send(ctx, update.WithContext(context.WithValue(update.Context(), releaseSignalKey{}, sig))) {
		return false
	}
	c.serialized++
	g.mu.Lock()
	g.counters.CatchUpUpdates++
	g.mu.Unlock()

	timer := time.NewTimer(catchUpStepTimeout)
	defer timer.Stop()
	select {
	case <-sig.done:
	case <-timer.C:
		g.logger.Warn("catch-up update not recorded in time",
			"update_id", update.UpdateID, "timeout", catchUpStepTimeout)
	case <-ctx.Done():
		return false
	}

	return true
}

func (g *updateGate) send(ctx context.Context, update t.Update) bool {
	select {
	case g.out <- update:
		return true
	case <-ctx.Done():
		return false
	}
}

// pause records the start of a closure; a gate already closed stays as is.
func (g *updateGate) pause(s state.Availability) {
	g.mu.Lock()
	if !g.counters.ClosedSince.IsZero() {
		g.mu.Unlock()

		return
	}
	g.counters.Closures++
	g.counters.ClosedSince = time.Now()
	g.mu.Unlock()

	g.logger.Info("update intake paused", "availability", s.String())
}

// resume ends a closure and returns when it ended; it reports false when the
// gate was open.
func (g *updateGate) resume() (time.Time, bool) {
	g.mu.Lock()
	if g.counters.ClosedSince.IsZero() {
		g.mu.Unlock()

		return time.Time{}, false
	}
	now := time.Now()
	held := now.Sub(g.counters.ClosedSince)
	g.counters.ClosedFor += held
	g.counters.ClosedSince = time.Time{}
	g.mu.Unlock()

	g.logger.Info("update intake resumed", "held_for", held)

	return now, true
}

// updateDate is the update's Unix date, or zero for updates without one.
func updateDate(update t.Update) int64 {
	switch {
	case update.Message != nil:
		return update.Message.Date
	case update.MessageReaction != nil:
		return update.MessageReaction.Date
	default:
		return 0
	}
}

type releaseSignalKey struct{}

// releaseSignal tells the gate that a catch-up update was recorded.
type releaseSignal struct {
	once sync.Once
	done chan struct{}
}

func newReleaseSignal() *releaseSignal { return &releaseSignal{done: make(chan struct{})} }

func (s *releaseSignal) release() { s.once.Do(func() { close(s.done) }) }

func releaseSignalFrom(ctx context.Context) *releaseSignal {
	s, _ := ctx.Value(releaseSignalKey{}).(*releaseSignal)

	return s
}

// releaseUpdate runs right after countRunningHandlers, before any route can
// end the chain. The handler context does not derive
// from the update's, so it copies a catch-up release signal into it, and it
// releases the signal when the chain returns for updates that never reach the
// history append.
func releaseUpdate(ctx *th.Context, update t.Update) error {
	sig := releaseSignalFrom(update.Context())
	if sig == nil {
		return ctx.Next(update)
	}
	defer sig.release()

	return ctx.WithValue(releaseSignalKey{}, sig).Next(update)
}

// markUpdateRecorded releases the catch-up signal carried by ctx, if any. It
// is idempotent.
func markUpdateRecorded(ctx context.Context) {
	if sig := releaseSignalFrom(ctx); sig != nil {
		sig.release()
	}
}

// SetAvailability wires the history availability source the update gate
// follows (app wiring, before Run). Nil means always available.
func (b *Bot) SetAvailability(src state.AvailabilitySource) {
	b.availability = src
}

// GateStats returns the update gate's counters; zero before Run.
func (b *Bot) GateStats() GateStats {
	gate := b.gate.Load()
	if gate == nil {
		return GateStats{}
	}

	return gate.stats()
}
