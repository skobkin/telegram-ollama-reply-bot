package outbox

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

var testScope = state.ConversationScope{ChatID: 42, TopicID: 7}

// appendFunc scripts one store call: n is the 0-based index of the call.
type appendFunc func(ctx context.Context, n int, msg state.Message) (state.AppendResult, error)

// fakeStore is a ConversationStore whose AppendMessage follows a script and
// records every call; the other methods are not used by the outbox.
type fakeStore struct {
	state.ConversationStore

	mu     sync.Mutex
	calls  []state.Message
	times  []time.Time
	script appendFunc
}

func newFakeStore(script appendFunc) *fakeStore { return &fakeStore{script: script} }

func (f *fakeStore) AppendMessage(ctx context.Context, _ state.ConversationScope, msg state.Message) (state.AppendResult, error) {
	f.mu.Lock()
	n := len(f.calls)
	f.calls = append(f.calls, msg)
	f.times = append(f.times, time.Now())
	script := f.script
	f.mu.Unlock()

	if script == nil {
		return state.AppendResult{Status: state.AppendStored}, nil
	}

	return script(ctx, n, msg)
}

// ids returns the message IDs of the store calls in call order.
func (f *fakeStore) ids() []int {
	f.mu.Lock()
	defer f.mu.Unlock()

	ids := make([]int, 0, len(f.calls))
	for _, msg := range f.calls {
		ids = append(ids, msg.MessageID)
	}

	return ids
}

func (f *fakeStore) callTimes() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.times)
}

func stored() (state.AppendResult, error) {
	return state.AppendResult{Status: state.AppendStored}, nil
}

// logRecorder keeps the records logged through it.
type logRecorder struct {
	mu      sync.Mutex
	records []slog.Record
}

func (l *logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (l *logRecorder) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, r.Clone())

	return nil
}

func (l *logRecorder) WithAttrs([]slog.Attr) slog.Handler { return l }

func (l *logRecorder) WithGroup(string) slog.Handler { return l }

// count returns how many records have the level.
func (l *logRecorder) count(level slog.Level) int {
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

// attr returns the value of key in the first record with the level and
// message, and whether such a record exists.
func (l *logRecorder) attr(level slog.Level, msg, key string) (slog.Value, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	for _, r := range l.records {
		if r.Level != level || r.Message != msg {
			continue
		}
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

	return slog.Value{}, false
}

type harness struct {
	store *fakeStore
	src   *state.AvailabilityCell
	logs  *logRecorder
	box   *Outbox
}

// newHarness builds an outbox over store with a source cell holding initial.
// The outbox is closed at cleanup, so its worker ends inside a synctest
// bubble.
func newHarness(t *testing.T, store *fakeStore, initial state.Availability, mutate ...func(*Config)) *harness {
	t.Helper()
	h := &harness{
		store: store,
		src:   state.NewAvailabilityCell(state.AvailabilityStatus{State: initial, Since: time.Now()}),
		logs:  &logRecorder{},
	}
	cfg := Config{
		Store:      store,
		Source:     h.src,
		NotApplied: func(error) bool { return false },
		Logger:     slog.New(h.logs),
	}
	for _, m := range mutate {
		m(&cfg)
	}
	h.box = New(cfg)
	t.Cleanup(func() { h.box.Close(context.Background()) })

	return h
}

func (h *harness) setSource(a state.Availability) {
	h.src.Set(state.AvailabilityStatus{State: a, Since: time.Now()})
}

func msgID(id int) state.Message {
	return state.Message{ChatID: testScope.ChatID, TopicID: testScope.TopicID, MessageID: id, Text: "text"}
}

func mustAppend(t *testing.T, box *Outbox, msg state.Message, want state.AppendStatus) {
	t.Helper()
	got, err := box.AppendMessage(t.Context(), testScope, msg)
	if err != nil {
		t.Fatalf("AppendMessage(%d): %v", msg.MessageID, err)
	}
	if got.Status != want {
		t.Fatalf("AppendMessage(%d) = %v, want %v", msg.MessageID, got.Status, want)
	}
}

func assertIDs(t *testing.T, store *fakeStore, want ...int) {
	t.Helper()
	if got := store.ids(); !slices.Equal(got, want) {
		t.Fatalf("store calls = %v, want %v", got, want)
	}
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
