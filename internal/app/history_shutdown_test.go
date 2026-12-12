package app

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/historyd"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/outbox"
)

// stopFunc adapts a function to the dispatcher's Stop.
type stopFunc func()

func (f stopFunc) Stop() { f() }

// recordingStore records the context of each append.
type recordingStore struct {
	state.ConversationStore

	mu      sync.Mutex
	ctxErrs []error
	bounded []bool
}

func (s *recordingStore) AppendMessage(ctx context.Context, _ state.ConversationScope, _ state.Message) (state.AppendResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, hasDeadline := ctx.Deadline()
	s.ctxErrs = append(s.ctxErrs, ctx.Err())
	s.bounded = append(s.bounded, hasDeadline)

	return state.AppendResult{Status: state.AppendStored}, nil
}

func TestShutdownFlushUsesLiveContext(t *testing.T) {
	t.Parallel()

	store := &recordingStore{}
	source := state.NewAvailabilityCell(state.AvailabilityStatus{State: state.Unavailable, Since: time.Now()})
	box := outbox.New(outbox.Config{Store: store, Source: source, Logger: slog.New(slog.DiscardHandler)})
	scope := state.ConversationScope{ChatID: -1001}
	if result, err := box.AppendMessage(t.Context(), scope, state.Message{ChatID: -1001, MessageID: 5, Text: "queued"}); err != nil || result.Status != state.AppendQueued {
		t.Fatalf("AppendMessage = %+v, %v, want queued", result, err)
	}
	source.Set(state.AvailabilityStatus{State: state.Available, Since: time.Now()})

	logs, output := newStateTestLogs(t)
	var dispatcherStops int
	var storesClosed int
	shutdown := &historyShutdown{
		logger:      logs.Logger("app"),
		dispatcher:  stopFunc(func() { dispatcherStops++ }),
		backend:     stateBackend{outbox: box, close: func() { storesClosed++ }},
		alerter:     newHistoryAlertsFixture(t).alerter,
		flushBudget: time.Second,
	}

	// The app context is already canceled when the shutdown runs.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	shutdown.stopHistory(ctx)
	shutdown.close(ctx) // idempotent with the explicit path

	store.mu.Lock()
	ctxErrs, bounded := store.ctxErrs, store.bounded
	store.mu.Unlock()
	if len(ctxErrs) != 1 || ctxErrs[0] != nil || !bounded[0] {
		t.Fatalf("flush contexts: errors %v, bounded %v; want one live, bounded call", ctxErrs, bounded)
	}
	records := output.records(t, "history outbox closed")
	if len(records) != 1 || records[0]["flushed"] != float64(1) || records[0]["lost"] != float64(0) {
		t.Fatalf("close records = %v", records)
	}
	if dispatcherStops != 1 || storesClosed != 1 {
		t.Fatalf("dispatcher stops = %d, store closes = %d, want 1 each", dispatcherStops, storesClosed)
	}
	if got := box.QueueStats().Depth; got != 0 {
		t.Fatalf("depth = %d after the flush", got)
	}
}

// An early return before the stores exist must not panic.
func TestHistoryShutdownPartial(t *testing.T) {
	t.Parallel()

	stops := 0
	shutdown := &historyShutdown{logger: slog.New(slog.DiscardHandler), dispatcher: stopFunc(func() { stops++ })}
	shutdown.close(t.Context())
	shutdown.close(t.Context())
	if stops != 1 {
		t.Fatalf("dispatcher stops = %d, want 1", stops)
	}

	var empty historyShutdown
	empty.close(t.Context())
}

// waitUntil polls cond for up to 5 seconds.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// SIGTERM while paused: the daemon comes back during the drain, the monitor
// and the worker still run, so the queued message is stored before the final
// flush and nothing is lost.
func TestShutdownStoresMessageWhenDaemonReturnsDuringDrain(t *testing.T) {
	t.Parallel()

	daemon := newStateTestDaemon(t)
	daemon.unavailable.Store(1 << 40)
	logs, output := newStateTestLogs(t)
	f := newHistoryAlertsFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	context.AfterFunc(ctx, f.alerts.beginShutdown)

	backend, err := openStateStores(ctx, remoteStateConfig(daemon.url), logs, quickHelloPolicy(), stateHooks{
		OnChange:  f.alerts.onChange,
		Intervals: historyd.MonitorIntervals{Recovery: 10 * time.Millisecond, Health: time.Hour},
	})
	if err != nil {
		t.Fatalf("openStateStores: %v", err)
	}
	shutdown := &historyShutdown{logger: logs.Logger("app"), alerter: f.alerter, backend: backend}
	defer shutdown.close(context.Background())

	message := state.Message{ChatID: stateTestScope.ChatID, TopicID: stateTestScope.TopicID, MessageID: 1, Name: "Alice", Text: "queued while paused"}
	if result, err := backend.conversations.AppendMessage(t.Context(), stateTestScope, message); err != nil || result.Status != state.AppendQueued {
		t.Fatalf("AppendMessage while paused = %+v, %v, want queued", result, err)
	}

	cancel() // the shutdown signal; the handlers drain from here
	daemon.unavailable.Store(0)
	box := backend.outbox
	waitUntil(t, "the outbox is drained", func() bool { return box.QueueStats().Depth == 0 })
	shutdown.close(ctx)

	if stats := box.QueueStats(); stats.Flushed != 1 || stats.Lost != 0 {
		t.Fatalf("QueueStats() = %+v, want 1 flushed and none lost", stats)
	}
	requireRetained(t, daemon.stores.Conversations(), "queued while paused")

	// The final flush found nothing; the totals show the drain-time flush.
	records := output.records(t, "history outbox closed")
	if len(records) != 1 {
		t.Fatalf("close records = %v", records)
	}
	record := records[0]
	if record["level"] != "INFO" || record["flushed"] != float64(0) || record["lost"] != float64(0) {
		t.Fatalf("close record = %v", record)
	}
	totals, _ := record["totals"].(map[string]any)
	want := map[string]any{"queued": float64(1), "flushed": float64(1), "dropped": float64(0), "lost": float64(0)}
	for key, value := range want {
		if totals[key] != value {
			t.Errorf("close totals %s = %v, want %v (record %v)", key, totals[key], value, record)
		}
	}
}

// The daemon stopping together with the bot is seen, as the monitor still
// watches during the drain, but raises nothing; after the cleanup the monitor
// sends no more probes.
func TestShutdownStopsProbing(t *testing.T) {
	t.Parallel()

	const interval = 20 * time.Millisecond
	daemon := newStateTestDaemon(t)
	logs, _ := newStateTestLogs(t)
	f := newHistoryAlertsFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	begun := make(chan struct{})
	context.AfterFunc(ctx, func() {
		f.alerts.beginShutdown()
		close(begun)
	})

	backend, err := openStateStores(ctx, remoteStateConfig(daemon.url), logs, quickHelloPolicy(), stateHooks{
		OnChange:  f.alerts.onChange,
		Intervals: historyd.MonitorIntervals{Recovery: interval, Health: interval},
	})
	if err != nil {
		t.Fatalf("openStateStores: %v", err)
	}
	shutdown := &historyShutdown{logger: logs.Logger("app"), alerter: f.alerter, backend: backend}
	defer shutdown.close(context.Background())

	cancel()
	<-begun
	daemon.unavailable.Store(1 << 40)
	waitUntil(t, "the monitor sees the daemon gone", func() bool {
		return backend.monitor.Status().State == state.Unavailable
	})
	probes := daemon.requests.Load()
	waitUntil(t, "the monitor probes during the drain", func() bool { return daemon.requests.Load() >= probes+2 })
	if got := f.captures.all(); len(got) != 0 {
		t.Fatalf("captures = %q, want none during the shutdown", got)
	}
	if raised := f.alerter.Snapshot().Counters.Raised; raised != 0 {
		t.Fatalf("raised = %d, want none during the shutdown", raised)
	}

	shutdown.close(ctx)
	// Stop cancels a probe in flight, which the server may still count after
	// close returns: take the baseline once the count held for one interval.
	after := daemon.requests.Load()
	waitUntil(t, "the request count settles after the cleanup", func() bool {
		time.Sleep(interval)
		now := daemon.requests.Load()
		settled := now == after
		after = now

		return settled
	})
	time.Sleep(3 * interval)
	if got := daemon.requests.Load(); got != after {
		t.Fatalf("requests grew from %d to %d after the cleanup", after, got)
	}
}
