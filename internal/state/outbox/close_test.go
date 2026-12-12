package outbox

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

func TestOutboxCloseFlushesThenCountsLost(t *testing.T) {
	t.Parallel()

	t.Run("source available", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			// No worker runs, so the final flush stores the entries.
			h := newHarness(t, newFakeStore(nil), state.Unavailable)
			mustAppend(t, h.box, msgID(1), state.AppendQueued)
			mustAppend(t, h.box, msgID(2), state.AppendQueued)
			h.setSource(state.Available)

			flushed, lost := h.box.Close(context.Background())

			assertIDs(t, h.store, 1, 2)
			if flushed != 2 || lost != 0 {
				t.Fatalf("Close() = %d, %d; want 2, 0", flushed, lost)
			}
			if st := h.box.QueueStats(); st.Flushed != 2 || st.Lost != 0 || st.Depth != 0 {
				t.Fatalf("QueueStats() = %+v, want 2 flushed", st)
			}
		})
	})

	t.Run("source unavailable", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, newFakeStore(nil), state.Unavailable)
			h.box.Start(t.Context())
			mustAppend(t, h.box, msgID(1), state.AppendQueued)
			mustAppend(t, h.box, msgID(2), state.AppendQueued)

			flushed, lost := h.box.Close(context.Background())

			assertIDs(t, h.store)
			if flushed != 0 || lost != 2 {
				t.Fatalf("Close() = %d, %d; want 0, 2", flushed, lost)
			}
			if st := h.box.QueueStats(); st.Lost != 2 || st.Depth != 0 || st.Bytes != 0 {
				t.Fatalf("QueueStats() = %+v, want 2 lost and an empty queue", st)
			}
			if v, ok := h.logs.attr(slog.LevelWarn, "history outbox closed with entries left", "lost"); !ok || v.Int64() != 2 {
				t.Fatalf("close WARN lost = %v (found %v), want 2", v, ok)
			}
		})
	})

	t.Run("context expires mid-flush", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			store := newFakeStore(func(ctx context.Context, n int, _ state.Message) (state.AppendResult, error) {
				if n == 0 {
					return stored()
				}
				<-ctx.Done()

				return state.AppendResult{}, ctx.Err()
			})
			h := newHarness(t, store, state.Unavailable)
			mustAppend(t, h.box, msgID(1), state.AppendQueued)
			mustAppend(t, h.box, msgID(2), state.AppendQueued)
			mustAppend(t, h.box, msgID(3), state.AppendQueued)
			h.setSource(state.Available)

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			flushed, lost := h.box.Close(ctx)

			assertIDs(t, store, 1, 2)
			if flushed != 1 || lost != 2 {
				t.Fatalf("Close() = %d, %d; want 1, 2", flushed, lost)
			}
			if st := h.box.QueueStats(); st.Flushed != 1 || st.Lost != 2 {
				t.Fatalf("QueueStats() = %+v, want 1 flushed, 2 lost", st)
			}
		})
	})

	t.Run("second close", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, newFakeStore(nil), state.Unavailable)
		mustAppend(t, h.box, msgID(1), state.AppendQueued)
		if flushed, lost := h.box.Close(context.Background()); flushed != 0 || lost != 1 {
			t.Fatalf("first Close() = %d, %d; want 0, 1", flushed, lost)
		}
		if flushed, lost := h.box.Close(context.Background()); flushed != 0 || lost != 0 {
			t.Fatalf("second Close() = %d, %d; want 0, 0", flushed, lost)
		}
	})
}

func TestOutboxAfterCloseAppendsDirectly(t *testing.T) {
	t.Parallel()

	store := newFakeStore(func(_ context.Context, n int, _ state.Message) (state.AppendResult, error) {
		if n == 1 {
			return state.AppendResult{}, state.ErrUnavailable
		}

		return stored()
	})
	h := newHarness(t, store, state.Unavailable)
	h.box.Close(context.Background())

	mustAppend(t, h.box, msgID(1), state.AppendStored)
	if _, err := h.box.AppendMessage(t.Context(), testScope, msgID(2)); !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("AppendMessage after Close error = %v, want ErrUnavailable", err)
	}
	assertIDs(t, store, 1, 2)
	if st := h.box.QueueStats(); st.Queued != 0 || st.Depth != 0 {
		t.Fatalf("QueueStats() = %+v, want nothing queued", st)
	}
}
