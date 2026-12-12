package app

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/historyd"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/telegram/adminalert"
	"telegram-ollama-reply-bot/internal/telegram/bot"
)

func TestStateErrorKind(t *testing.T) {
	t.Parallel()

	wrap := func(err error) error { return fmt.Errorf("historyd: stats: %w", err) }
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"deadline", wrap(context.DeadlineExceeded), "timeout"},
		{"incompatible", wrap(state.ErrIncompatible), "incompatible"},
		{"epoch changed", wrap(state.ErrEpochChanged), "epoch_changed"},
		{"unavailable", wrap(state.ErrUnavailable), "unavailable"},
		{"incompatible before unavailable", errors.Join(wrap(state.ErrUnavailable), wrap(state.ErrIncompatible)), "incompatible"},
		{"canceled", wrap(context.Canceled), "error"},
		{"other", errors.New("something broke"), "error"},
	}
	for _, tt := range tests {
		if got := stateErrorKind(tt.err); got != tt.want {
			t.Errorf("%s: stateErrorKind(%v) = %q, want %q", tt.name, tt.err, got, tt.want)
		}
	}
}

// liveTestSources returns sources over backend with fixed gate, old-message
// and alert values.
func liveTestSources(backend stateBackend, gate bot.GateStats, alerts adminalert.Snapshot) liveStatusSources {
	return liveStatusSources{
		backend:    backend,
		gate:       func() bot.GateStats { return gate },
		oldSkipped: func() int64 { return 5 },
		alerts:     func() adminalert.Snapshot { return alerts },
	}
}

func openLiveTestBackend(t *testing.T, url string, hooks stateHooks) stateBackend {
	t.Helper()

	logs, _ := newStateTestLogs(t)
	backend, err := openStateStores(t.Context(), remoteStateConfig(url), logs, quickHelloPolicy(), hooks)
	if err != nil {
		t.Fatalf("openStateStores: %v", err)
	}
	t.Cleanup(func() { closeStateBackend(t, backend) })

	return backend
}

func appendLiveTestMessage(t *testing.T, conversations state.ConversationStore, id int) {
	t.Helper()

	message := state.Message{ChatID: stateTestScope.ChatID, TopicID: stateTestScope.TopicID, MessageID: id, Name: "Alice", Text: "hello"}
	if _, err := conversations.AppendMessage(t.Context(), stateTestScope, message); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
}

func TestLiveStatusMemoryBackend(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{State: config.StateConfig{Backend: config.StateBackendMemory}}
	logs, _ := newStateTestLogs(t)
	backend, err := openStateStores(t.Context(), cfg, logs, quickHelloPolicy(), stateHooks{})
	if err != nil {
		t.Fatalf("openStateStores: %v", err)
	}
	defer closeStateBackend(t, backend)

	appendLiveTestMessage(t, backend.conversations, 1)
	appendLiveTestMessage(t, backend.conversations, 2)
	if err := backend.images.Set(t.Context(), &state.ImageMeta{FileUniqueID: "image-1"}, "a cat"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	gateCalled := false
	src := liveTestSources(backend, bot.GateStats{}, adminalert.Snapshot{})
	src.gate = func() bot.GateStats {
		gateCalled = true

		return bot.GateStats{}
	}
	live := newLiveStatus(src)(t.Context())

	h := live.History
	if h == nil {
		t.Fatal("no history block")
	}
	if h.Backend != "memory" || h.Availability.State != "available" || !h.Availability.Since.IsZero() {
		t.Fatalf("history = %+v, want memory, available, no since", h)
	}
	if h.Conversations == nil || h.Conversations.Messages != 2 || h.Conversations.Streams != 1 || h.ConversationsError != "" {
		t.Fatalf("conversations = %+v, %q, want 2 messages", h.Conversations, h.ConversationsError)
	}
	if h.ImageCache == nil || h.ImageCache.Entries != 1 || h.ImageCacheError != "" {
		t.Fatalf("image cache = %+v, %q, want 1 entry", h.ImageCache, h.ImageCacheError)
	}
	if h.Daemon != nil || h.Gate != nil || h.Outbox != nil {
		t.Fatalf("daemon, gate, outbox = %+v, %+v, %+v, want nil", h.Daemon, h.Gate, h.Outbox)
	}
	if gateCalled {
		t.Error("the memory backend read the gate")
	}
	if h.OldMessagesSkipped != 5 {
		t.Errorf("old messages skipped = %d, want 5", h.OldMessagesSkipped)
	}
	if live.Alerts == nil || live.Alerts.Open == nil || len(live.Alerts.Open) != 0 {
		t.Fatalf("alerts = %+v, want an empty non-nil open list", live.Alerts)
	}
}

func TestLiveStatusRemoteBackend(t *testing.T) {
	t.Parallel()

	daemon := newStateTestDaemon(t)
	backend := openLiveTestBackend(t, daemon.url, stateHooks{})
	if backend.backend != config.StateBackendRemote || backend.client == nil || backend.epochChanges == nil {
		t.Fatalf("remote backend = %q, client %v, epoch changes %v", backend.backend, backend.client, backend.epochChanges)
	}
	appendLiveTestMessage(t, backend.conversations, 1)
	if err := backend.images.Set(t.Context(), &state.ImageMeta{FileUniqueID: "image-1"}, "a cat"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	closedSince := time.Date(2026, 12, 11, 10, 0, 0, 999, time.FixedZone("X", 3600))
	gate := bot.GateStats{Closures: 3, ClosedFor: 1500 * time.Millisecond, ClosedSince: closedSince, CatchUpUpdates: 4}
	alertSince := time.Date(2026, 12, 11, 9, 0, 0, 5000, time.FixedZone("Y", -7200))
	alerts := adminalert.Snapshot{
		Open: []adminalert.IncidentInfo{{Key: "historyd.unavailable", Since: alertSince, Notified: true}},
		Counters: adminalert.Counters{
			Raised: 1, Resolved: 2, Events: 3, Sent: 4, SendFailures: 5, Undelivered: 6,
		},
	}
	live := newLiveStatus(liveTestSources(backend, gate, alerts))(t.Context())

	h := live.History
	if h == nil || h.Backend != "remote" || h.Availability.State != "available" {
		t.Fatalf("history = %+v, want remote and available", h)
	}
	status := backend.availability.Status()
	if want := statistics.LiveTime(status.Since); h.Availability.Since != want || want.IsZero() {
		t.Errorf("availability since = %v, want %v", h.Availability.Since, want)
	}
	if h.Conversations == nil || h.Conversations.Messages != 1 || h.ConversationsError != "" {
		t.Errorf("conversations = %+v, %q, want the daemon's one message", h.Conversations, h.ConversationsError)
	}
	if h.ImageCache == nil || h.ImageCache.Entries != 1 || h.ImageCacheError != "" {
		t.Errorf("image cache = %+v, %q, want the daemon's one entry", h.ImageCache, h.ImageCacheError)
	}

	d := h.Daemon
	if d == nil {
		t.Fatal("no daemon block")
	}
	if want := daemon.epoch[:8]; d.Epoch != want || backend.client.Epoch() != daemon.epoch {
		t.Errorf("daemon epoch = %q, want %q", d.Epoch, want)
	}
	if d.Uptime == "" || d.BuildVersion != "daemon-test-build" || d.Error != "" || d.EpochChanges != 0 {
		t.Errorf("daemon = %+v", d)
	}
	if got := backend.monitor.Stats().ObservedFailures; d.ObservedFailures != got {
		t.Errorf("observed failures = %d, want %d", d.ObservedFailures, got)
	}

	wantGate := statistics.GateTotals{Closures: 3, ClosedTotal: "2s", ClosedSince: statistics.LiveTime(closedSince), CatchUpUpdates: 4}
	if h.Gate == nil || *h.Gate != wantGate {
		t.Errorf("gate = %+v, want %+v", h.Gate, wantGate)
	}
	if h.Outbox == nil || h.Outbox.Depth != 0 {
		t.Errorf("outbox = %+v, want an empty queue", h.Outbox)
	}
	if h.OldMessagesSkipped != 5 {
		t.Errorf("old messages skipped = %d, want 5", h.OldMessagesSkipped)
	}

	wantAlerts := statistics.AlertsStatus{
		Open:   []statistics.OpenAlert{{Key: "historyd.unavailable", Since: statistics.LiveTime(alertSince), Notified: true}},
		Raised: 1, Resolved: 2, Events: 3, Sent: 4, SendFailures: 5, Undelivered: 6,
	}
	if live.Alerts == nil || !reflect.DeepEqual(*live.Alerts, wantAlerts) {
		t.Errorf("alerts = %+v, want %+v", live.Alerts, wantAlerts)
	}
}

// blockingConversations is a conversation store whose Stats waits for its
// context to end.
type blockingConversations struct{ state.ConversationStore }

func (blockingConversations) Stats(ctx context.Context) (state.ConversationStats, error) {
	<-ctx.Done()

	return state.ConversationStats{}, fmt.Errorf("conversation-secret-text: %w", ctx.Err())
}

// blockingImages is an image store whose Stats waits for its context to end.
type blockingImages struct{ state.ImageStore }

func (blockingImages) Stats(ctx context.Context) (state.ImageStats, error) {
	<-ctx.Done()

	return state.ImageStats{}, fmt.Errorf("image-secret-text: %w", ctx.Err())
}

// failingImages is an image store whose Stats fails as unavailable.
type failingImages struct{ state.ImageStore }

func (failingImages) Stats(context.Context) (state.ImageStats, error) {
	return state.ImageStats{}, fmt.Errorf("image-secret-text: %w", state.ErrUnavailable)
}

// The memory backend path runs the same bounded store reads as the remote
// one, so fake stores in a memory-shaped backend exercise the bound without
// a network inside the bubble. With both reads blocked, returning at exactly
// 2 s pins the one shared deadline: a deadline per call would take 4 s.
func TestLiveStatusStoreErrorKinds(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		images     state.ImageStore
		wantImages string
	}{
		{"both reads block", blockingImages{}, "timeout"},
		{"image cache unavailable", failingImages{}, "unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				backend := stateBackend{
					backend:       config.StateBackendMemory,
					conversations: blockingConversations{},
					images:        tt.images,
					availability:  state.AlwaysAvailable(),
					close:         func() {},
				}

				start := time.Now()
				live := newLiveStatus(liveTestSources(backend, bot.GateStats{}, adminalert.Snapshot{}))(t.Context())
				if elapsed := time.Since(start); elapsed != liveStatusTimeout || liveStatusTimeout != 2*time.Second {
					t.Fatalf("the provider returned after %v, want 2s", elapsed)
				}

				h := live.History
				if h.ConversationsError != "timeout" || h.Conversations != nil {
					t.Errorf("conversations = %+v, %q, want timeout", h.Conversations, h.ConversationsError)
				}
				if h.ImageCacheError != tt.wantImages || h.ImageCache != nil {
					t.Errorf("image cache = %+v, %q, want %s", h.ImageCache, h.ImageCacheError, tt.wantImages)
				}
				doc := statistics.StatusJSON(statistics.GeneralSnapshot{}, live)
				for _, secret := range []string{"conversation-secret-text", "image-secret-text"} {
					if strings.Contains(doc, secret) {
						t.Errorf("%q leaked into %s", secret, doc)
					}
				}
			})
		})
	}
}

func TestLiveStatusWhilePaused(t *testing.T) {
	t.Parallel()

	daemon := newStateTestDaemon(t)
	daemon.unavailable.Store(1 << 40)
	backend := openLiveTestBackend(t, daemon.url, stateHooks{
		Intervals: historyd.MonitorIntervals{Recovery: time.Hour, Health: time.Hour},
	})
	if got := backend.monitor.Status().State; got != state.Unavailable {
		t.Fatalf("monitor = %v, want unavailable", got)
	}

	closedSince := time.Now().Add(-time.Minute)
	requests := daemon.requests.Load()
	failures := backend.monitor.Stats().ObservedFailures
	live := newLiveStatus(liveTestSources(backend, bot.GateStats{Closures: 1, ClosedSince: closedSince}, adminalert.Snapshot{}))(t.Context())

	if got := daemon.requests.Load(); got != requests {
		t.Errorf("the provider sent %d requests while paused", got-requests)
	}
	if got := backend.monitor.Stats().ObservedFailures; got != failures {
		t.Errorf("observed failures went from %d to %d", failures, got)
	}
	h := live.History
	if h.Availability.State != "unavailable" || h.Availability.Since.IsZero() {
		t.Errorf("availability = %+v, want unavailable with a since", h.Availability)
	}
	if h.ConversationsError != "unavailable" || h.ImageCacheError != "unavailable" || h.Conversations != nil || h.ImageCache != nil {
		t.Errorf("stores = %+v %q, %+v %q, want unavailable", h.Conversations, h.ConversationsError, h.ImageCache, h.ImageCacheError)
	}
	if h.Daemon == nil || h.Daemon.Error != "unavailable" || h.Daemon.Uptime != "" || h.Daemon.BuildVersion != "" {
		t.Errorf("daemon = %+v, want unavailable", h.Daemon)
	}
	if h.Daemon != nil && h.Daemon.ObservedFailures != failures {
		t.Errorf("daemon observed failures = %d, want %d", h.Daemon.ObservedFailures, failures)
	}
	if h.Gate == nil || h.Gate.ClosedSince != statistics.LiveTime(closedSince) || h.Gate.Closures != 1 {
		t.Errorf("gate = %+v, want the gate func's closure", h.Gate)
	}
	if h.Outbox == nil {
		t.Error("no outbox block")
	}
}

func TestLiveStatusDaemonDown(t *testing.T) {
	t.Parallel()

	daemon := newStateTestDaemon(t)
	hostPort := strings.TrimPrefix(daemon.url, "http://")
	url := "http://historyd:" + stateTestPassword + "@" + hostPort
	backend := openLiveTestBackend(t, url, stateHooks{
		Intervals: historyd.MonitorIntervals{Recovery: time.Hour, Health: time.Hour},
	})
	epoch := backend.client.Epoch()
	if epoch == "" {
		t.Fatal("the client has no epoch after the startup hello")
	}

	daemon.unavailable.Store(1 << 40)
	if got := backend.monitor.Status().State; got != state.Available {
		t.Fatalf("monitor = %v, want available", got)
	}
	live := newLiveStatus(liveTestSources(backend, bot.GateStats{}, adminalert.Snapshot{}))(t.Context())

	d := live.History.Daemon
	if d == nil || d.Error != "unavailable" || d.Epoch != epoch[:8] || d.BuildVersion != "" || d.Uptime != "" {
		t.Fatalf("daemon = %+v, want unavailable with epoch %q", d, epoch[:8])
	}
	doc := statistics.StatusJSON(statistics.GeneralSnapshot{}, live)
	for _, secret := range []string{stateTestPassword, hostPort} {
		if strings.Contains(doc, secret) {
			t.Errorf("%q leaked into %s", secret, doc)
		}
	}
}

func TestLiveStatusDaemonRestart(t *testing.T) {
	t.Parallel()

	daemon := newStateTestDaemon(t)
	var hookCalls atomic.Int64
	backend := openLiveTestBackend(t, daemon.url, stateHooks{OnEpochChange: func() { hookCalls.Add(1) }})
	provider := newLiveStatus(liveTestSources(backend, bot.GateStats{}, adminalert.Snapshot{}))

	first := provider(t.Context()).History.Daemon
	if first == nil || first.Epoch != daemon.epoch[:8] || first.EpochChanges != 0 {
		t.Fatalf("first daemon block = %+v, want epoch %q", first, daemon.epoch[:8])
	}

	daemon.restart(t)
	second := provider(t.Context()).History.Daemon
	if second == nil || second.Epoch != daemon.epoch[:8] || second.EpochChanges != 1 || second.Error != "" {
		t.Fatalf("second daemon block = %+v, want epoch %q and one change", second, daemon.epoch[:8])
	}
	if got := hookCalls.Load(); got != 1 {
		t.Fatalf("OnEpochChange calls = %d, want 1", got)
	}
}
