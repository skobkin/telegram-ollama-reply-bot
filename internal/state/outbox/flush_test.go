package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

func TestOutboxFlushKeepsOrderBehindQueue(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// C arrives while B, the last entry, is in flight: the queue is
		// empty then, but the flush still runs.
		entered, release := make(chan struct{}), make(chan struct{})
		store := newFakeStore(func(_ context.Context, _ int, msg state.Message) (state.AppendResult, error) {
			if msg.MessageID == 2 {
				close(entered)
				<-release
			}

			return stored()
		})
		h := newHarness(t, store, state.Unavailable)
		h.box.Start(t.Context())
		mustAppend(t, h.box, msgID(1), state.AppendQueued)
		mustAppend(t, h.box, msgID(2), state.AppendQueued)

		h.setSource(state.Available)
		<-entered
		mustAppend(t, h.box, msgID(3), state.AppendQueued)
		close(release)
		synctest.Wait()

		assertIDs(t, store, 1, 2, 3)
		if st := h.box.QueueStats(); st.Depth != 0 || st.Flushed != 3 {
			t.Fatalf("QueueStats() = %+v, want 3 flushed", st)
		}
		if got := h.box.Status().State; got != state.Available {
			t.Fatalf("Status() = %v, want available", got)
		}
	})
}

func TestOutboxAvailableOnlyAfterFlush(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		store := newFakeStore(func(context.Context, int, state.Message) (state.AppendResult, error) {
			<-gate

			return stored()
		})
		h := newHarness(t, store, state.Unavailable)
		h.box.Start(t.Context())
		mustAppend(t, h.box, msgID(1), state.AppendQueued)
		mustAppend(t, h.box, msgID(2), state.AppendQueued)
		changed := h.box.Changed()

		h.setSource(state.Available)
		synctest.Wait()
		for i := range 2 {
			if got := h.box.Status().State; got != state.Unavailable || isClosed(changed) {
				t.Fatalf("after %d stored: Status() = %v, changed closed %v; want unavailable, open", i, got, isClosed(changed))
			}
			gate <- struct{}{}
			synctest.Wait()
		}

		if got := h.box.Status().State; got != state.Available || !isClosed(changed) {
			t.Fatalf("after the flush: Status() = %v, changed closed %v; want available, closed", got, isClosed(changed))
		}
	})
}

func TestOutboxSingleFailedAppendReopensQuickly(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// The retry waits at the gate so the test sees the outbox closed.
		gate := make(chan struct{})
		store := newFakeStore(func(_ context.Context, n int, _ state.Message) (state.AppendResult, error) {
			if n == 0 {
				return state.AppendResult{}, state.ErrUnavailable
			}
			<-gate

			return stored()
		})
		h := newHarness(t, store, state.Available)
		h.box.Start(t.Context())
		synctest.Wait()

		mustAppend(t, h.box, msgID(1), state.AppendQueued)
		changed := h.box.Changed()
		if got := h.box.Status().State; got != state.Unavailable {
			t.Fatalf("Status() after the failed append = %v, want unavailable", got)
		}
		close(gate)

		select {
		case <-changed:
		case <-time.After(2 * time.Second):
			t.Fatal("the outbox did not reopen within 2s")
		}
		if got := h.box.Status().State; got != state.Available {
			t.Fatalf("Status() = %v, want available", got)
		}
		assertIDs(t, store, 1, 1)
	})
}

func TestOutboxOnCommittedAfterStore(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var (
			mu     sync.Mutex
			events []string
		)
		record := func(e string) {
			mu.Lock()
			defer mu.Unlock()
			events = append(events, e)
		}
		store := newFakeStore(func(_ context.Context, _ int, msg state.Message) (state.AppendResult, error) {
			record("store " + msg.Text)

			return stored()
		})
		h := newHarness(t, store, state.Available)
		h.box.SetOnCommitted(func(_ context.Context, scope state.ConversationScope, msg state.Message) {
			if scope != testScope {
				t.Errorf("first callback scope = %+v, want %+v", scope, testScope)
			}
			record("first " + msg.Text + " re " + msg.ReplyTo.Text)
		})
		h.box.Start(t.Context())
		synctest.Wait()

		direct := msgID(1)
		direct.Text = "direct"
		mustAppend(t, h.box, direct, state.AppendStored)

		h.setSource(state.Unavailable)
		synctest.Wait()
		queued := msgID(2)
		queued.Text = "queued"
		queued.ReplyTo = &state.Message{MessageID: 1, Text: "quoted"}
		mustAppend(t, h.box, queued, state.AppendQueued)
		// The entry is the outbox's own copy.
		queued.ReplyTo.Text = "changed by the caller"
		h.setSource(state.Available)
		synctest.Wait()

		h.box.SetOnCommitted(func(_ context.Context, _ state.ConversationScope, msg state.Message) {
			record("second " + msg.Text)
		})
		h.setSource(state.Unavailable)
		synctest.Wait()
		later := msgID(3)
		later.Text = "later"
		mustAppend(t, h.box, later, state.AppendQueued)
		h.setSource(state.Available)
		synctest.Wait()

		mu.Lock()
		defer mu.Unlock()
		want := []string{"store direct", "store queued", "first queued re quoted", "store later", "second later"}
		if !slices.Equal(events, want) {
			t.Fatalf("events = %q, want %q", events, want)
		}
	})
}

func TestOutboxFollowsSourceWithEmptyQueue(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, newFakeStore(nil), state.Available)
		h.box.Start(t.Context())
		synctest.Wait()

		time.Sleep(time.Minute)
		h.setSource(state.Unavailable)
		synctest.Wait()
		if got, want := h.box.Status(), h.src.Status(); got != want {
			t.Fatalf("Status() = %+v, want the source's %+v", got, want)
		}

		time.Sleep(time.Minute)
		h.setSource(state.Incompatible)
		synctest.Wait()
		if got, want := h.box.Status(), h.src.Status(); got != want {
			t.Fatalf("Status() = %+v, want the source's %+v", got, want)
		}

		h.setSource(state.Available)
		synctest.Wait()
		if got := h.box.Status().State; got != state.Available {
			t.Fatalf("Status() = %v, want available", got)
		}
		assertIDs(t, h.store)
	})
}

func TestOutboxSourceChangedBeforeStart(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, newFakeStore(nil), state.Available)
		time.Sleep(time.Minute)
		h.setSource(state.Unavailable)

		h.box.Start(t.Context())
		synctest.Wait()

		if got, want := h.box.Status(), h.src.Status(); got != want {
			t.Fatalf("Status() = %+v, want the source's %+v", got, want)
		}
	})
}

func TestOutboxDropsEntryThatNeverStores(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store := newFakeStore(func(_ context.Context, _ int, msg state.Message) (state.AppendResult, error) {
			if msg.MessageID == 1 {
				return state.AppendResult{}, state.ErrUnavailable
			}

			return stored()
		})
		h := newHarness(t, store, state.Unavailable)
		h.box.Start(t.Context())
		mustAppend(t, h.box, msgID(1), state.AppendQueued)
		mustAppend(t, h.box, msgID(2), state.AppendQueued)

		h.setSource(state.Available)
		time.Sleep(time.Minute)
		synctest.Wait()

		assertIDs(t, store, 1, 1, 1, 1, 1, 2)
		if st := h.box.QueueStats(); st.Lost != 1 || st.Flushed != 1 || st.Depth != 0 {
			t.Fatalf("QueueStats() = %+v, want 1 lost, 1 flushed", st)
		}
		if got := h.box.Status().State; got != state.Available {
			t.Fatalf("Status() = %v, want available", got)
		}
		if got := h.logs.count(slog.LevelError); got != 1 {
			t.Fatalf("ERROR records = %d, want 1", got)
		}
	})
}

// Only failures made while the source is available count toward
// maxFlushAttempts, within one availability period: failures spread over
// several outages (one at each onset, before the monitor notices) do not drop
// a good head entry.
func TestOutboxAttemptsResetWhenSourceLeaves(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const outages = maxFlushAttempts + 1
		store := newFakeStore(func(_ context.Context, n int, _ state.Message) (state.AppendResult, error) {
			if n < outages {
				return state.AppendResult{}, state.ErrUnavailable
			}

			return stored()
		})
		h := newHarness(t, store, state.Unavailable)
		h.box.Start(t.Context())
		mustAppend(t, h.box, msgID(1), state.AppendQueued)
		mustAppend(t, h.box, msgID(2), state.AppendQueued)

		for range outages {
			h.setSource(state.Available)
			synctest.Wait()
			h.setSource(state.Unavailable)
			synctest.Wait()
		}
		h.setSource(state.Available)
		synctest.Wait()

		want := make([]int, 0, outages+2)
		for range outages + 1 {
			want = append(want, 1)
		}
		assertIDs(t, store, append(want, 2)...)
		if st := h.box.QueueStats(); st.Lost != 0 || st.Flushed != 2 || st.Depth != 0 {
			t.Fatalf("QueueStats() = %+v, want 2 flushed, none lost", st)
		}
	})
}

// ErrEpochChanged on a flush (the daemon restarted twice inside one call) is
// retried like an unavailable store, not dropped as rejected.
func TestOutboxRetriesEpochChanged(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store := newFakeStore(func(_ context.Context, n int, _ state.Message) (state.AppendResult, error) {
			if n == 0 {
				return state.AppendResult{}, fmt.Errorf("historyd: %w", state.ErrEpochChanged)
			}

			return stored()
		})
		h := newHarness(t, store, state.Unavailable)
		h.box.Start(t.Context())
		mustAppend(t, h.box, msgID(1), state.AppendQueued)
		mustAppend(t, h.box, msgID(2), state.AppendQueued)

		h.setSource(state.Available)
		time.Sleep(time.Minute)
		synctest.Wait()

		assertIDs(t, store, 1, 1, 2)
		if st := h.box.QueueStats(); st.Lost != 0 || st.Flushed != 2 || st.Depth != 0 {
			t.Fatalf("QueueStats() = %+v, want 2 flushed, none lost", st)
		}
		if got := h.logs.count(slog.LevelError); got != 0 {
			t.Fatalf("ERROR records = %d, want 0", got)
		}
	})
}

func TestOutboxWorkerCtxCancelKeepsQueue(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		entered := make(chan struct{})
		store := newFakeStore(func(ctx context.Context, n int, _ state.Message) (state.AppendResult, error) {
			if n == 0 {
				close(entered)
				<-ctx.Done()

				return state.AppendResult{}, ctx.Err()
			}

			return stored()
		})
		h := newHarness(t, store, state.Unavailable)
		ctx, cancel := context.WithCancel(t.Context())
		h.box.Start(ctx)
		mustAppend(t, h.box, msgID(1), state.AppendQueued)
		mustAppend(t, h.box, msgID(2), state.AppendQueued)

		h.setSource(state.Available)
		<-entered
		cancel()
		synctest.Wait()

		if st := h.box.QueueStats(); st.Lost != 0 || st.Depth != 2 {
			t.Fatalf("QueueStats() after cancel = %+v, want 2 queued, none lost", st)
		}

		flushed, lost := h.box.Close(context.Background())
		if flushed != 2 || lost != 0 {
			t.Fatalf("Close() = %d, %d; want 2, 0", flushed, lost)
		}
		assertIDs(t, store, 1, 1, 2)
	})
}

func TestOutboxDropsInvalidEntry(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store := newFakeStore(func(_ context.Context, _ int, msg state.Message) (state.AppendResult, error) {
			if msg.MessageID == 1 {
				return state.AppendResult{}, state.ErrInvalid
			}

			return stored()
		})
		h := newHarness(t, store, state.Unavailable)
		h.box.Start(t.Context())
		mustAppend(t, h.box, msgID(1), state.AppendQueued)
		mustAppend(t, h.box, msgID(2), state.AppendQueued)

		h.setSource(state.Available)
		synctest.Wait()

		assertIDs(t, store, 1, 2)
		if st := h.box.QueueStats(); st.Lost != 1 || st.Flushed != 1 || st.Depth != 0 {
			t.Fatalf("QueueStats() = %+v, want 1 lost, 1 flushed", st)
		}
		if v, ok := h.logs.attr(slog.LevelError, "history outbox dropped an entry the store rejected", "message_id"); !ok || v.Int64() != 1 {
			t.Fatalf("ERROR message_id = %v (found %v), want 1", v, ok)
		}
	})
}

func TestOutboxFlushRetriesWithBackoff(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store := newFakeStore(func(_ context.Context, n int, _ state.Message) (state.AppendResult, error) {
			if n < 2 {
				return state.AppendResult{}, state.ErrUnavailable
			}

			return stored()
		})
		h := newHarness(t, store, state.Unavailable)
		h.box.Start(t.Context())
		mustAppend(t, h.box, msgID(1), state.AppendQueued)

		start := time.Now()
		h.setSource(state.Available)
		time.Sleep(time.Minute)
		synctest.Wait()

		times := store.callTimes()
		want := []time.Duration{0, time.Second, 3 * time.Second}
		if len(times) != len(want) {
			t.Fatalf("store calls at %v, want %d calls", times, len(want))
		}
		for i, at := range times {
			if got := at.Sub(start); got != want[i] {
				t.Fatalf("call %d after %v, want %v", i, got, want[i])
			}
		}
		if st := h.box.QueueStats(); st.Flushed != 1 || st.Depth != 0 {
			t.Fatalf("QueueStats() = %+v, want the entry flushed", st)
		}
	})
}

func TestOutboxIncompatibleWaitsForSourceChange(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store := newFakeStore(func(_ context.Context, n int, _ state.Message) (state.AppendResult, error) {
			if n == 0 {
				return state.AppendResult{}, state.ErrIncompatible
			}

			return stored()
		})
		h := newHarness(t, store, state.Unavailable)
		h.box.Start(t.Context())
		mustAppend(t, h.box, msgID(1), state.AppendQueued)

		h.setSource(state.Available)
		time.Sleep(time.Hour)
		synctest.Wait()
		assertIDs(t, store, 1)

		h.setSource(state.Incompatible)
		synctest.Wait()
		h.setSource(state.Available)
		synctest.Wait()
		assertIDs(t, store, 1, 1)
		if st := h.box.QueueStats(); st.Flushed != 1 || st.Lost != 0 {
			t.Fatalf("QueueStats() = %+v, want the entry flushed", st)
		}
	})
}

// A context error from the store while the worker's own context is live (the
// store's call bound ran out) is a failed flush like ErrUnavailable: it counts
// toward maxFlushAttempts, and an entry without a message ID is dropped at
// once, as the daemon may have stored it.
func TestOutboxCountsContextErrorWhileWorkerLive(t *testing.T) {
	t.Parallel()

	t.Run("message ID", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			store := newFakeStore(func(_ context.Context, _ int, msg state.Message) (state.AppendResult, error) {
				if msg.MessageID == 1 {
					return state.AppendResult{}, fmt.Errorf("call bound: %w", context.DeadlineExceeded)
				}

				return stored()
			})
			h := newHarness(t, store, state.Unavailable)
			h.box.Start(t.Context())
			mustAppend(t, h.box, msgID(1), state.AppendQueued)
			mustAppend(t, h.box, msgID(2), state.AppendQueued)

			h.setSource(state.Available)
			time.Sleep(time.Minute)
			synctest.Wait()

			assertIDs(t, store, 1, 1, 1, 1, 1, 2)
			if st := h.box.QueueStats(); st.Lost != 1 || st.Flushed != 1 || st.Depth != 0 {
				t.Fatalf("QueueStats() = %+v, want 1 lost, 1 flushed", st)
			}
			if v, ok := h.logs.attr(slog.LevelError, "history outbox dropped an entry the store never took", "attempts"); !ok || v.Int64() != maxFlushAttempts {
				t.Fatalf("ERROR attempts = %v (found %v), want %d", v, ok, maxFlushAttempts)
			}
		})
	})

	t.Run("no message ID", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			store := newFakeStore(func(_ context.Context, _ int, msg state.Message) (state.AppendResult, error) {
				if msg.MessageID == 0 {
					return state.AppendResult{}, context.DeadlineExceeded
				}

				return stored()
			})
			h := newHarness(t, store, state.Unavailable)
			h.box.Start(t.Context())
			mustAppend(t, h.box, msgID(0), state.AppendQueued)
			mustAppend(t, h.box, msgID(2), state.AppendQueued)

			h.setSource(state.Available)
			time.Sleep(time.Minute)
			synctest.Wait()

			assertIDs(t, store, 0, 2)
			if st := h.box.QueueStats(); st.Lost != 1 || st.Flushed != 1 || st.Depth != 0 {
				t.Fatalf("QueueStats() = %+v, want 1 lost, 1 flushed", st)
			}
			if _, ok := h.logs.attr(slog.LevelWarn, warnIDZeroMayBeStored, "chat_id"); !ok {
				t.Fatalf("no WARN %q", warnIDZeroMayBeStored)
			}
		})
	})
}

// After the head entry is dropped at maxFlushAttempts, the next entry starts
// from the first retry pause, as after a stored entry.
func TestOutboxPauseResetsAfterHeadDrop(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var (
			mu    sync.Mutex
			twoAt []time.Time
		)
		store := newFakeStore(func(_ context.Context, _ int, msg state.Message) (state.AppendResult, error) {
			if msg.MessageID == 1 {
				return state.AppendResult{}, state.ErrUnavailable
			}
			mu.Lock()
			defer mu.Unlock()
			twoAt = append(twoAt, time.Now())
			if len(twoAt) == 1 {
				return state.AppendResult{}, state.ErrUnavailable
			}

			return stored()
		})
		h := newHarness(t, store, state.Unavailable)
		h.box.Start(t.Context())
		mustAppend(t, h.box, msgID(1), state.AppendQueued)
		mustAppend(t, h.box, msgID(2), state.AppendQueued)

		h.setSource(state.Available)
		time.Sleep(time.Minute)
		synctest.Wait()

		assertIDs(t, store, 1, 1, 1, 1, 1, 2, 2)
		mu.Lock()
		defer mu.Unlock()
		if got := twoAt[1].Sub(twoAt[0]); got != flushRetryPause {
			t.Fatalf("first retry of the next entry after %v, want %v", got, flushRetryPause)
		}
		if st := h.box.QueueStats(); st.Lost != 1 || st.Flushed != 1 || st.Depth != 0 {
			t.Fatalf("QueueStats() = %+v, want 1 lost, 1 flushed", st)
		}
	})
}

// A queued entry without a message ID is dropped on a failure that may have
// applied it; on ErrEpochChanged the daemon restarted and rejected it, and the
// WARN says so.
func TestOutboxFlushDropsMaybeAppliedIDZero(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		err      error
		warn     string
		notWarns string
	}{
		{"unavailable", fmt.Errorf("historyd: %w", state.ErrUnavailable), warnIDZeroMayBeStored, warnIDZeroRejected},
		{"epoch changed", fmt.Errorf("historyd: %w", state.ErrEpochChanged), warnIDZeroRejected, warnIDZeroMayBeStored},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				store := newFakeStore(func(_ context.Context, _ int, msg state.Message) (state.AppendResult, error) {
					if msg.MessageID == 0 {
						return state.AppendResult{}, tc.err
					}

					return stored()
				})
				h := newHarness(t, store, state.Unavailable)
				h.box.Start(t.Context())
				mustAppend(t, h.box, msgID(0), state.AppendQueued)
				mustAppend(t, h.box, msgID(2), state.AppendQueued)

				h.setSource(state.Available)
				time.Sleep(time.Minute)
				synctest.Wait()

				assertIDs(t, store, 0, 2)
				if st := h.box.QueueStats(); st.Lost != 1 || st.Flushed != 1 || st.Depth != 0 {
					t.Fatalf("QueueStats() = %+v, want 1 lost, 1 flushed", st)
				}
				if got := h.logs.count(slog.LevelWarn); got != 1 {
					t.Fatalf("WARN records = %d, want 1", got)
				}
				if _, ok := h.logs.attr(slog.LevelWarn, tc.warn, "chat_id"); !ok {
					t.Fatalf("no WARN %q", tc.warn)
				}
				if _, ok := h.logs.attr(slog.LevelWarn, tc.notWarns, "chat_id"); ok {
					t.Fatalf("unexpected WARN %q", tc.notWarns)
				}
			})
		})
	}
}

const (
	warnIDZeroMayBeStored = "history outbox dropped an entry without a message ID: the daemon may have stored it"
	warnIDZeroRejected    = "history outbox dropped an entry without a message ID: the daemon restarted and rejected it"
)
