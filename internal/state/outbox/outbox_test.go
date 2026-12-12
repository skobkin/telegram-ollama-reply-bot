package outbox

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/memory"
	"telegram-ollama-reply-bot/internal/state/statetest"
)

func TestOutboxDirectWhenAvailable(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, newFakeStore(nil), state.Available)
		h.box.Start(t.Context())
		synctest.Wait()

		mustAppend(t, h.box, msgID(1), state.AppendStored)

		assertIDs(t, h.store, 1)
		if got := h.box.QueueStats(); got != (Stats{}) {
			t.Fatalf("QueueStats() = %+v, want zero", got)
		}
		if got := h.box.Status().State; got != state.Available {
			t.Fatalf("Status() = %v, want available", got)
		}
	})
}

func TestOutboxQueuesWhileSourceUnavailable(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, newFakeStore(nil), state.Unavailable)
		since := h.src.Status().Since
		h.box.Start(t.Context())
		time.Sleep(time.Minute)
		synctest.Wait()

		mustAppend(t, h.box, msgID(1), state.AppendQueued)

		assertIDs(t, h.store)
		if got := h.box.Status(); got != (state.AvailabilityStatus{State: state.Unavailable, Since: since}) {
			t.Fatalf("Status() = %+v, want unavailable since %v", got, since)
		}
		st := h.box.QueueStats()
		if st.Depth != 1 || st.Queued != 1 || st.Bytes <= 256 {
			t.Fatalf("QueueStats() = %+v, want one queued entry of more than 256 bytes", st)
		}
	})
}

func TestOutboxQueuesFailedAppendWithID(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store := newFakeStore(func(_ context.Context, n int, _ state.Message) (state.AppendResult, error) {
			if n == 0 {
				return state.AppendResult{}, state.ErrUnavailable
			}

			return stored()
		})
		h := newHarness(t, store, state.Available)
		start := time.Now()
		time.Sleep(time.Minute)

		mustAppend(t, h.box, msgID(5), state.AppendQueued)

		if got := h.box.Status(); got.State != state.Unavailable || !got.Since.After(start) {
			t.Fatalf("Status() = %+v, want unavailable since now", got)
		}
		if st := h.box.QueueStats(); st.Depth != 1 || st.Queued != 1 || st.Lost != 0 {
			t.Fatalf("QueueStats() = %+v, want one queued entry", st)
		}

		h.box.Start(t.Context())
		synctest.Wait()

		assertIDs(t, store, 5, 5)
		if st := h.box.QueueStats(); st.Depth != 0 || st.Flushed != 1 {
			t.Fatalf("QueueStats() = %+v, want the entry flushed", st)
		}
	})
}

func TestOutboxIDZeroQueuedOnlyWhenNotSent(t *testing.T) {
	t.Parallel()

	for _, notApplied := range []bool{true, false} {
		t.Run("not applied "+map[bool]string{true: "yes", false: "no"}[notApplied], func(t *testing.T) {
			t.Parallel()

			store := newFakeStore(func(context.Context, int, state.Message) (state.AppendResult, error) {
				return state.AppendResult{}, state.ErrUnavailable
			})
			h := newHarness(t, store, state.Available, func(c *Config) {
				c.NotApplied = func(err error) bool { return errors.Is(err, state.ErrUnavailable) && notApplied }
			})

			got, err := h.box.AppendMessage(t.Context(), testScope, msgID(0))
			st := h.box.QueueStats()
			if notApplied {
				if err != nil || got.Status != state.AppendQueued {
					t.Fatalf("AppendMessage = %v, %v; want AppendQueued", got.Status, err)
				}
				if st.Depth != 1 || st.Lost != 0 {
					t.Fatalf("QueueStats() = %+v, want one queued entry", st)
				}

				return
			}
			if !errors.Is(err, state.ErrUnavailable) {
				t.Fatalf("AppendMessage error = %v, want ErrUnavailable", err)
			}
			if st.Depth != 0 || st.Queued != 0 || st.Lost != 1 {
				t.Fatalf("QueueStats() = %+v, want nothing queued and one lost", st)
			}
			if h.logs.count(slog.LevelWarn) != 1 {
				t.Fatalf("WARN records = %d, want 1", h.logs.count(slog.LevelWarn))
			}
		})
	}
}

func TestOutboxOverflowDropsOldest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{"entries", func(c *Config) { c.MaxEntries = 3 }},
		// Every entry is 256 bytes plus its four bytes of text.
		{"bytes", func(c *Config) { c.MaxBytes = 3*260 + 100 }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, newFakeStore(nil), state.Unavailable, tc.mutate)
				h.box.Start(t.Context())
				for id := 1; id <= 5; id++ {
					mustAppend(t, h.box, msgID(id), state.AppendQueued)
				}
				if st := h.box.QueueStats(); st.Depth != 3 || st.Dropped != 2 || st.Queued != 5 || st.Bytes != 3*260 {
					t.Fatalf("QueueStats() = %+v, want 3 entries of 260 bytes, 2 dropped, 5 queued", st)
				}

				h.setSource(state.Available)
				synctest.Wait()

				assertIDs(t, h.store, 3, 4, 5)
				if got := h.logs.count(slog.LevelWarn); got != 1 {
					t.Fatalf("WARN records = %d, want 1", got)
				}
				if v, ok := h.logs.attr(slog.LevelWarn, "history outbox dropped its oldest entries", "dropped"); !ok || v.Int64() != 2 {
					t.Fatalf("overflow WARN dropped = %v (found %v), want 2", v, ok)
				}
			})
		})
	}
}

func TestOutboxContractWhenIdle(t *testing.T) {
	t.Parallel()

	statetest.RunConversationStoreTests(t, func(t *testing.T, limits statetest.Limits) state.ConversationStore {
		t.Helper()

		inner := memory.New(memory.Config{
			HistoryMaxBytes:   limits.HistoryMaxBytes,
			HistoryStreamsMax: limits.HistoryStreamsMax,
		}, slog.New(slog.NewJSONHandler(io.Discard, nil))).Conversations()
		box := New(Config{
			Store:      inner,
			Source:     state.AlwaysAvailable(),
			NotApplied: func(error) bool { return false },
			Logger:     slog.New(slog.NewJSONHandler(io.Discard, nil)),
		})
		ctx, cancel := context.WithCancel(context.Background())
		box.Start(ctx)
		t.Cleanup(func() {
			box.Close(context.Background())
			cancel()
		})

		return box
	})
}

type boundedStore struct {
	*fakeStore
	timeout time.Duration
}

func (s boundedStore) OperationTimeout() time.Duration { return s.timeout }

func TestOutboxForwardsOperationTimeout(t *testing.T) {
	t.Parallel()

	const base = 3 * time.Second
	inner := boundedStore{fakeStore: newFakeStore(nil), timeout: 5 * time.Second}
	box := New(Config{Store: inner, Source: state.AlwaysAvailable()})
	if got, want := state.RecordBudget(box, base), state.RecordBudget(inner, base); got != want || got == base {
		t.Fatalf("RecordBudget(outbox) = %v, want %v (the inner store's)", got, want)
	}

	plain := New(Config{Store: newFakeStore(nil), Source: state.AlwaysAvailable()})
	if got := state.RecordBudget(plain, base); got != base {
		t.Fatalf("RecordBudget(outbox of an unbounded store) = %v, want %v", got, base)
	}
}
