package bot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"telegram-ollama-reply-bot/internal/state"

	tg "github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"
)

// gateLogRecorder keeps the records logged through it.
type gateLogRecorder struct {
	mu      sync.Mutex
	records []slog.Record
}

func (l *gateLogRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (l *gateLogRecorder) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, r.Clone())

	return nil
}

func (l *gateLogRecorder) WithAttrs([]slog.Attr) slog.Handler { return l }

func (l *gateLogRecorder) WithGroup(string) slog.Handler { return l }

// matching returns the records with the level and message.
func (l *gateLogRecorder) matching(level slog.Level, msg string) []slog.Record {
	l.mu.Lock()
	defer l.mu.Unlock()

	var out []slog.Record
	for _, r := range l.records {
		if r.Level == level && r.Message == msg {
			out = append(out, r)
		}
	}

	return out
}

// count returns how many records have the level.
func (l *gateLogRecorder) count(level slog.Level) int {
	l.mu.Lock()
	defer l.mu.Unlock()

	n := 0
	for _, r := range l.records {
		if r.Level == level {
			n++
		}
	}

	return n
}

func recordAttr(r slog.Record, key string) (slog.Value, bool) {
	var found slog.Value
	ok := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == key {
			found, ok = a.Value, true

			return false
		}

		return true
	})

	return found, ok
}

// gateHarness runs an update gate over a plain channel inside a synctest
// bubble.
type gateHarness struct {
	gate   *updateGate
	in     chan tg.Update
	cell   *state.AvailabilityCell
	logs   *gateLogRecorder
	cancel context.CancelFunc
	done   chan struct{}
}

func startGateHarness(t *testing.T, initial state.Availability, in chan tg.Update) *gateHarness {
	t.Helper()

	cell := state.NewAvailabilityCell(state.AvailabilityStatus{State: initial, Since: time.Now()})
	logs := &gateLogRecorder{}
	gate := newUpdateGate(in, cell, slog.New(logs))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		gate.run(ctx)
	}()
	// Let the gate see the initial state before the test changes it.
	synctest.Wait()

	return &gateHarness{gate: gate, in: in, cell: cell, logs: logs, cancel: cancel, done: done}
}

func (h *gateHarness) set(s state.Availability) {
	h.cell.Set(state.AvailabilityStatus{State: s, Since: time.Now()})
}

// stop cancels the gate, closes its input like telego does after a
// cancellation, and waits until the output is closed and run returned.
func (h *gateHarness) stop(t *testing.T) {
	t.Helper()

	h.cancel()
	close(h.in)
	for range h.gate.updates() {
	}
	<-h.done
}

// tryReceive reports the update the gate is offering once every goroutine in
// the bubble is blocked, if any.
func tryReceive(t *testing.T, out <-chan tg.Update) (tg.Update, bool) {
	t.Helper()

	synctest.Wait()
	select {
	case u, ok := <-out:
		if !ok {
			t.Fatal("gate output closed unexpectedly")
		}

		return u, true
	default:
		return tg.Update{}, false
	}
}

func mustReceive(t *testing.T, out <-chan tg.Update) tg.Update {
	t.Helper()

	u, ok := tryReceive(t, out)
	if !ok {
		t.Fatal("gate delivered nothing")
	}

	return u
}

func mustNotReceive(t *testing.T, out <-chan tg.Update) {
	t.Helper()

	if u, ok := tryReceive(t, out); ok {
		t.Fatalf("gate delivered update %d", u.UpdateID)
	}
}

func outputClosed(out <-chan tg.Update) bool {
	select {
	case _, ok := <-out:
		return !ok
	default:
		return false
	}
}

func messageUpdate(id int, date int64) tg.Update {
	return tg.Update{UpdateID: id, Message: &tg.Message{
		MessageID: id,
		Date:      date,
		Chat:      tg.Chat{ID: 1, Type: tg.ChatTypePrivate},
	}}
}

func hasReleaseSignal(u tg.Update) bool {
	return releaseSignalFrom(u.Context()) != nil
}

func TestUpdateGateForwardsWhileAvailable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := startGateHarness(t, state.Available, make(chan tg.Update, 3))
		defer h.stop(t)

		for id := 1; id <= 3; id++ {
			h.in <- messageUpdate(id, 0)
		}
		for id := 1; id <= 3; id++ {
			u := mustReceive(t, h.gate.updates())
			if u.UpdateID != id {
				t.Fatalf("update %d delivered, want %d", u.UpdateID, id)
			}
			if hasReleaseSignal(u) {
				t.Fatalf("update %d carries a release signal without a pause", id)
			}
		}
	})
}

// An update received while available is delivered even when the source
// changes before the handler takes it.
func TestUpdateGateDeliversReceivedUpdateAfterPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := startGateHarness(t, state.Available, make(chan tg.Update, 1))
		defer h.stop(t)

		h.in <- messageUpdate(1, 0)
		synctest.Wait()
		h.set(state.Unavailable)

		if u := mustReceive(t, h.gate.updates()); u.UpdateID != 1 {
			t.Fatalf("update %d delivered, want 1", u.UpdateID)
		}
	})
}

func TestUpdateGateHoldsWhileUnavailable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := startGateHarness(t, state.Unavailable, make(chan tg.Update, 1))
		defer h.stop(t)

		h.in <- messageUpdate(1, 0)
		time.Sleep(time.Hour)
		mustNotReceive(t, h.gate.updates())
		if len(h.in) != 1 {
			t.Fatal("the gate received an update while unavailable")
		}

		h.set(state.Incompatible)
		mustNotReceive(t, h.gate.updates())

		h.set(state.Available)
		u := mustReceive(t, h.gate.updates())
		if u.UpdateID != 1 {
			t.Fatalf("update %d delivered, want 1", u.UpdateID)
		}
		markUpdateRecorded(u.Context())
	})
}

func TestUpdateGateClosesOnlyWhenUpstreamCloses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := startGateHarness(t, state.Unavailable, make(chan tg.Update))

		time.Sleep(24 * time.Hour)
		synctest.Wait()
		if outputClosed(h.gate.updates()) {
			t.Fatal("output closed while the upstream is open")
		}

		// A paused gate does not receive, so it sees the close only after
		// recovery (spec §5).
		close(h.in)
		synctest.Wait()
		if outputClosed(h.gate.updates()) {
			t.Fatal("output closed while the gate was paused")
		}

		h.set(state.Available)
		synctest.Wait()
		if !outputClosed(h.gate.updates()) {
			t.Fatal("output still open after the upstream closed")
		}
		<-h.done
		h.cancel()
	})
}

func TestUpdateGateShutdownWhileGated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := make(chan tg.Update)
		cell := state.NewAvailabilityCell(state.AvailabilityStatus{State: state.Unavailable})
		gate := newUpdateGate(in, cell, slog.New(slog.NewTextHandler(io.Discard, nil)))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			gate.run(ctx)
		}()

		// The sender behaves like telego's polling loop: it gives up the
		// send on cancellation and then closes the channel.
		var sent atomic.Bool
		go func() {
			defer close(in)
			select {
			case in <- messageUpdate(1, 0):
				sent.Store(true)
			case <-ctx.Done():
			}
		}()

		synctest.Wait()
		if sent.Load() {
			t.Fatal("the gate received an update while unavailable")
		}

		cancel()
		var delivered []int
		for u := range gate.updates() {
			delivered = append(delivered, u.UpdateID)
		}
		<-done
		if len(delivered) != 0 {
			t.Fatalf("delivered %v after shutdown", delivered)
		}
	})
}

// fakePollingAPI answers getUpdates like the Bot API: the first call gets a
// one-update batch, later calls an empty one. It records every offset.
type fakePollingAPI struct {
	mu      sync.Mutex
	offsets []int
}

func (f *fakePollingAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if !strings.HasSuffix(r.URL.Path, "/getUpdates") {
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)

		return
	}

	var params struct {
		Offset int `json:"offset"`
	}
	_ = json.NewDecoder(r.Body).Decode(&params)
	f.mu.Lock()
	f.offsets = append(f.offsets, params.Offset)
	first := len(f.offsets) == 1
	f.mu.Unlock()

	if first {
		_, _ = io.WriteString(w, `{"ok":true,"result":[{"update_id":100,"message":{"message_id":1,"date":1,"chat":{"id":1,"type":"private"},"text":"x"}}]}`)

		return
	}
	select {
	case <-r.Context().Done():
	case <-time.After(20 * time.Millisecond):
	}
	_, _ = io.WriteString(w, `{"ok":true,"result":[]}`)
}

func (f *fakePollingAPI) seen() []int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.offsets)
}

func (f *fakePollingAPI) waitFor(t *testing.T, cond func([]int) bool) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for {
		offsets := f.seen()
		if cond(offsets) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("offsets %v never met the condition", offsets)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// startPausedPolling runs real telego long polling without a buffer into a
// paused gate and waits until the first batch was fetched.
func startPausedPolling(t *testing.T) (*fakePollingAPI, *updateGate, *state.AvailabilityCell, context.CancelFunc) {
	t.Helper()

	api := &fakePollingAPI{}
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)

	bot, err := tg.NewBot("1:"+strings.Repeat("A", 35), tg.WithAPIServer(server.URL), tg.WithDiscardLogger())
	if err != nil {
		t.Fatalf("NewBot: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	updates, err := bot.UpdatesViaLongPolling(ctx, &tg.GetUpdatesParams{Timeout: 1}, tg.WithLongPollingBuffer(0))
	if err != nil {
		t.Fatalf("UpdatesViaLongPolling: %v", err)
	}

	cell := state.NewAvailabilityCell(state.AvailabilityStatus{State: state.Unavailable})
	gate := newUpdateGate(updates, cell, slog.New(slog.NewTextHandler(io.Discard, nil)))
	go gate.run(ctx)

	api.waitFor(t, func(o []int) bool { return len(o) >= 1 })
	// Give a gate that wrongly receives time to let telego poll again.
	time.Sleep(200 * time.Millisecond)
	if offsets := api.seen(); len(offsets) != 1 {
		t.Fatalf("getUpdates offsets %v while paused, want only the first call", offsets)
	}

	return api, gate, cell, cancel
}

func awaitClosed(t *testing.T, out <-chan tg.Update) []tg.Update {
	t.Helper()

	var delivered []tg.Update
	timeout := time.After(10 * time.Second)
	for {
		select {
		case u, ok := <-out:
			if !ok {
				return delivered
			}
			delivered = append(delivered, u)
		case <-timeout:
			t.Fatal("gate output never closed")
		}
	}
}

// Telego advances the offset before it sends and polls again as soon as the
// last update of a batch is taken. A paused gate must leave the batch
// unconfirmed, so Telegram redelivers it after a restart.
func TestUpdateGateDoesNotConfirmWhilePaused(t *testing.T) {
	t.Run("shutdown while paused", func(t *testing.T) {
		api, gate, _, cancel := startPausedPolling(t)

		cancel()
		if delivered := awaitClosed(t, gate.updates()); len(delivered) != 0 {
			t.Fatalf("delivered %d updates after shutdown", len(delivered))
		}
		if offsets := api.seen(); slices.Contains(offsets, 101) {
			t.Fatalf("getUpdates offsets %v confirmed the held batch", offsets)
		}
	})

	t.Run("released after recovery", func(t *testing.T) {
		api, gate, cell, cancel := startPausedPolling(t)

		cell.Set(state.AvailabilityStatus{State: state.Available})
		select {
		case u := <-gate.updates():
			if u.UpdateID != 100 {
				t.Fatalf("update %d delivered, want 100", u.UpdateID)
			}
			markUpdateRecorded(u.Context())
		case <-time.After(10 * time.Second):
			t.Fatal("held update never delivered")
		}
		api.waitFor(t, func(o []int) bool { return slices.Contains(o, 101) })

		cancel()
		awaitClosed(t, gate.updates())
	})
}

func TestGateStatsCountsClosures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if got := (&Bot{}).GateStats(); got != (GateStats{}) {
			t.Fatalf("GateStats before Run = %+v, want zero", got)
		}

		h := startGateHarness(t, state.Available, make(chan tg.Update))
		defer h.stop(t)
		b := &Bot{}
		b.gate.Store(h.gate)

		synctest.Wait()
		if got := b.GateStats(); got != (GateStats{}) {
			t.Fatalf("GateStats while open = %+v, want zero", got)
		}

		closedAt := time.Now()
		h.set(state.Unavailable)
		synctest.Wait()
		got := b.GateStats()
		if got.Closures != 1 || !got.ClosedSince.Equal(closedAt) || got.ClosedFor != 0 {
			t.Fatalf("GateStats while closed = %+v, want one closure since %v", got, closedAt)
		}

		time.Sleep(90 * time.Second)
		h.set(state.Available)
		synctest.Wait()
		got = b.GateStats()
		if got.Closures != 1 || got.ClosedFor != 90*time.Second || !got.ClosedSince.IsZero() {
			t.Fatalf("GateStats after reopening = %+v, want one closure of 90s", got)
		}

		paused := h.logs.matching(slog.LevelInfo, "update intake paused")
		resumed := h.logs.matching(slog.LevelInfo, "update intake resumed")
		if len(paused) != 1 || len(resumed) != 1 {
			t.Fatalf("paused/resumed INFO = %d/%d, want 1/1", len(paused), len(resumed))
		}
		if held, ok := recordAttr(resumed[0], "held_for"); !ok || held.Duration() != 90*time.Second {
			t.Fatalf("held_for = %v, want 90s", held)
		}
	})
}

func TestUpdateGateCatchUpSerializes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := startGateHarness(t, state.Unavailable, make(chan tg.Update, 3))
		defer h.stop(t)

		old := time.Now().Add(-time.Minute).Unix()
		for id := 1; id <= 3; id++ {
			h.in <- messageUpdate(id, old)
		}
		time.Sleep(time.Minute)
		h.set(state.Available)

		first := mustReceive(t, h.gate.updates())
		if first.UpdateID != 1 || !hasReleaseSignal(first) {
			t.Fatalf("first delivery = update %d (signal %v), want 1 with a signal", first.UpdateID, hasReleaseSignal(first))
		}
		mustNotReceive(t, h.gate.updates())

		markUpdateRecorded(first.Context())
		for id := 2; id <= 3; id++ {
			u := mustReceive(t, h.gate.updates())
			if u.UpdateID != id || !hasReleaseSignal(u) {
				t.Fatalf("delivery = update %d (signal %v), want %d with a signal", u.UpdateID, hasReleaseSignal(u), id)
			}
			if id < 3 {
				mustNotReceive(t, h.gate.updates())
			}
			markUpdateRecorded(u.Context())
		}

		synctest.Wait()
		if got := h.gate.stats().CatchUpUpdates; got != 3 {
			t.Fatalf("CatchUpUpdates = %d, want 3", got)
		}
		if n := h.logs.count(slog.LevelWarn); n != 0 {
			t.Fatalf("WARN records = %d, want none", n)
		}
	})
}

func TestUpdateGateCatchUpStepTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := startGateHarness(t, state.Unavailable, make(chan tg.Update, 2))
		defer h.stop(t)

		h.in <- messageUpdate(1, 0)
		h.in <- messageUpdate(2, 0)
		h.set(state.Available)

		if u := mustReceive(t, h.gate.updates()); u.UpdateID != 1 {
			t.Fatalf("update %d delivered, want 1", u.UpdateID)
		}
		time.Sleep(catchUpStepTimeout - time.Second)
		mustNotReceive(t, h.gate.updates())

		time.Sleep(time.Second)
		u := mustReceive(t, h.gate.updates())
		if u.UpdateID != 2 {
			t.Fatalf("update %d delivered, want 2", u.UpdateID)
		}
		markUpdateRecorded(u.Context())

		if n := h.logs.count(slog.LevelWarn); n != 1 {
			t.Fatalf("WARN records = %d, want 1", n)
		}
		warns := h.logs.matching(slog.LevelWarn, "catch-up update not recorded in time")
		if len(warns) != 1 {
			t.Fatal("missing the step timeout WARN")
		}
		if id, ok := recordAttr(warns[0], "update_id"); !ok || id.Int64() != 1 {
			t.Fatalf("update_id = %v, want 1", id)
		}
	})
}

// assertGateEndsAfterCancel checks the shutdown of a gate whose context was
// just cancelled while it was busy with an update: it stops delivering at once
// but, like today, drains the input, so run returns and the output closes only
// when the upstream closes. An update arriving after the cancel is consumed and
// never delivered. No timer can fire here: the bubble clock does not advance
// while the test only waits for the gate to block.
func assertGateEndsAfterCancel(t *testing.T, h *gateHarness) {
	t.Helper()

	h.cancel()
	synctest.Wait()
	select {
	case <-h.done:
		t.Fatal("run returned while the upstream is still open")
	default:
	}

	h.in <- messageUpdate(99, 0)
	synctest.Wait()
	if len(h.in) != 0 {
		t.Fatal("the gate did not drain an update sent after the cancel")
	}
	// The output is unbuffered: a receive succeeds only if the gate is still
	// sending, which after the cancel would be a delivery.
	mustNotReceive(t, h.gate.updates())

	close(h.in)
	synctest.Wait()
	select {
	case <-h.done:
	default:
		t.Fatal("run did not return after the upstream closed")
	}
	if !outputClosed(h.gate.updates()) {
		t.Fatal("output still open after the upstream closed")
	}
}

// Cancelling while the gate waits for a released update to be recorded does
// not wait for the signal or the step timeout.
func TestUpdateGateCancelDuringCatchUpWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := startGateHarness(t, state.Unavailable, make(chan tg.Update, 2))

		h.in <- messageUpdate(1, 0)
		h.in <- messageUpdate(2, 0)
		h.set(state.Available)

		u := mustReceive(t, h.gate.updates())
		if u.UpdateID != 1 || !hasReleaseSignal(u) {
			t.Fatalf("delivery = update %d (signal %v), want 1 with a signal", u.UpdateID, hasReleaseSignal(u))
		}
		// The gate now waits for update 1 to be recorded.
		mustNotReceive(t, h.gate.updates())

		assertGateEndsAfterCancel(t, h)
	})
}

// Cancelling while the gate holds an update nobody takes does not leave the
// send blocked.
func TestUpdateGateCancelWhileSendBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := startGateHarness(t, state.Available, make(chan tg.Update, 1))

		h.in <- messageUpdate(1, 0)
		synctest.Wait()
		if len(h.in) != 0 {
			t.Fatal("the gate did not take the update")
		}

		assertGateEndsAfterCancel(t, h)
	})
}

func TestUpdateGateFreshUpdateEndsCatchUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := startGateHarness(t, state.Unavailable, make(chan tg.Update, 3))
		defer h.stop(t)

		time.Sleep(time.Minute)
		reopenedAt := time.Now()
		h.set(state.Available)
		synctest.Wait()

		h.in <- messageUpdate(1, reopenedAt.Add(2*time.Second).Unix())
		u := mustReceive(t, h.gate.updates())
		if u.UpdateID != 1 || !hasReleaseSignal(u) {
			t.Fatalf("update dated 2s after reopening: %d (signal %v), want serialized", u.UpdateID, hasReleaseSignal(u))
		}
		markUpdateRecorded(u.Context())

		h.in <- tg.Update{UpdateID: 2, MessageReaction: &tg.MessageReactionUpdated{
			Chat: tg.Chat{ID: 1, Type: tg.ChatTypePrivate},
			Date: reopenedAt.Add(catchUpClockMargin).Unix(),
		}}
		h.in <- messageUpdate(3, 0)
		for id := 2; id <= 3; id++ {
			u := mustReceive(t, h.gate.updates())
			if u.UpdateID != id || hasReleaseSignal(u) {
				t.Fatalf("delivery = update %d (signal %v), want %d without a signal", u.UpdateID, hasReleaseSignal(u), id)
			}
		}

		ended := h.logs.matching(slog.LevelInfo, "update catch-up finished")
		if len(ended) != 1 {
			t.Fatalf("catch-up finished INFO = %d, want 1", len(ended))
		}
		if n, ok := recordAttr(ended[0], "serialized_updates"); !ok || n.Int64() != 1 {
			t.Fatalf("serialized_updates = %v, want 1", n)
		}
	})
}

func TestUpdateGateNoCatchUpWithoutPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := make(chan tg.Update, 3)
		gate := newUpdateGate(in, state.AlwaysAvailable(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			gate.run(ctx)
		}()

		for id := 1; id <= 3; id++ {
			in <- messageUpdate(id, 1)
		}
		for id := 1; id <= 3; id++ {
			u := mustReceive(t, gate.updates())
			if u.UpdateID != id || hasReleaseSignal(u) {
				t.Fatalf("delivery = update %d (signal %v), want %d without a signal", u.UpdateID, hasReleaseSignal(u), id)
			}
		}
		if got := gate.stats(); got != (GateStats{}) {
			t.Fatalf("stats = %+v, want zero", got)
		}

		close(in)
		synctest.Wait()
		if !outputClosed(gate.updates()) {
			t.Fatal("output still open after the upstream closed")
		}
		<-done
		cancel()
	})
}

// withTestReleaseSignal attaches a release signal to update's context the way
// the gate does during catch-up.
func withTestReleaseSignal(update tg.Update) (tg.Update, *releaseSignal) {
	sig := newReleaseSignal()

	return update.WithContext(context.WithValue(update.Context(), releaseSignalKey{}, sig)), sig
}

func (s *releaseSignal) isReleased() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func TestReleaseUpdateReleasesOnReturn(t *testing.T) {
	bh, err := th.NewBotHandler(nil, make(chan tg.Update))
	if err != nil {
		t.Fatalf("NewBotHandler: %v", err)
	}
	update, sig := withTestReleaseSignal(messageUpdate(1, 0))

	var releasedInChain, signalInHandler bool
	bh.Use(releaseUpdate)
	bh.Handle(func(ctx *th.Context, _ tg.Update) error {
		releasedInChain = sig.isReleased()
		signalInHandler = releaseSignalFrom(ctx) == sig

		return nil
	})

	if err := bh.BaseGroup().HandleUpdate(context.Background(), nil, update); err != nil {
		t.Fatalf("HandleUpdate: %v", err)
	}
	if releasedInChain {
		t.Fatal("signal released before the chain returned")
	}
	if !signalInHandler {
		t.Fatal("the handler context does not carry the signal")
	}
	if !sig.isReleased() {
		t.Fatal("signal not released when the chain returned")
	}

	// An update without a signal passes through.
	if err := bh.BaseGroup().HandleUpdate(context.Background(), nil, messageUpdate(2, 0)); err != nil {
		t.Fatalf("HandleUpdate: %v", err)
	}
}

type unrelatedKey struct{}

// markUpdateRecorded on a context without a signal is a no-op: it does not
// panic and leaves the gate's counters alone.
func TestMarkUpdateRecordedWithoutSignal(t *testing.T) {
	gate := newUpdateGate(make(chan tg.Update), state.AlwaysAvailable(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	before := gate.stats()

	markUpdateRecorded(context.Background())
	markUpdateRecorded(context.WithValue(context.Background(), unrelatedKey{}, "unrelated"))

	if got := gate.stats(); got != before {
		t.Fatalf("stats = %+v after markUpdateRecorded, want %+v", got, before)
	}
}

// appendProbeStore notes whether the update's signal was still held when the
// message was appended.
type appendProbeStore struct {
	state.ConversationStore
	sig              *releaseSignal
	releasedAtAppend atomic.Bool
	appended         atomic.Bool
}

func (s *appendProbeStore) AppendMessage(ctx context.Context, scope state.ConversationScope, msg state.Message) (state.AppendResult, error) {
	s.appended.Store(true)
	s.releasedAtAppend.Store(s.sig.isReleased())

	return s.ConversationStore.AppendMessage(ctx, scope, msg)
}

func TestChatHistoryMarksRecorded(t *testing.T) {
	update, sig := withTestReleaseSignal(tg.Update{UpdateID: 5, Message: &tg.Message{
		MessageID: 5,
		Date:      1,
		Chat:      tg.Chat{ID: 100500, Type: tg.ChatTypePrivate},
		From:      &tg.User{ID: 7},
		Text:      "hello",
	}})
	store := &appendProbeStore{ConversationStore: newMemoryConversationStore(), sig: sig}
	testBot := &Bot{
		ctx:     context.Background(),
		logger:  reactionTestLogger(),
		history: store,
	}

	bh, err := th.NewBotHandler(nil, make(chan tg.Update))
	if err != nil {
		t.Fatalf("NewBotHandler: %v", err)
	}
	var releasedAtNext bool
	bh.Use(releaseUpdate)
	bh.Use(testBot.chatHistory)
	bh.Handle(func(*th.Context, tg.Update) error {
		releasedAtNext = sig.isReleased()

		return nil
	})

	if err := bh.BaseGroup().HandleUpdate(context.Background(), nil, update); err != nil {
		t.Fatalf("HandleUpdate: %v", err)
	}
	if !store.appended.Load() {
		t.Fatal("the message was not appended")
	}
	if store.releasedAtAppend.Load() {
		t.Fatal("signal released before the append")
	}
	if !releasedAtNext {
		t.Fatal("signal still held when the next handler ran")
	}
}

// Run serves updates through the gate: with no source set it uses an always
// available one and polling failure detection keeps working.
func TestRunUsesTheUpdateGate(t *testing.T) {
	bot := newRunTestBot(context.Background(), t, &callRecorder{})
	bot.SetAvailability(nil)

	done := make(chan error, 1)
	go func() { done <- bot.Run() }()
	if err := awaitRun(t, done); !errors.Is(err, ErrPollingStopped) {
		t.Fatalf("Run = %v, want ErrPollingStopped", err)
	}
	if bot.gate.Load() == nil {
		t.Fatal("Run did not install the update gate")
	}
}
