package app

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/historyd"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/outbox"
	"telegram-ollama-reply-bot/internal/telegram/adminalert"

	tg "github.com/mymmrac/telego"
)

// fakeAlertSender records the sent alert texts.
type fakeAlertSender struct {
	mu    sync.Mutex
	texts []string
}

func (s *fakeAlertSender) SendMessage(_ context.Context, params *tg.SendMessageParams) (*tg.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.texts = append(s.texts, params.Text)

	return &tg.Message{MessageID: len(s.texts), Chat: tg.Chat{ID: params.ChatID.ID}}, nil
}

func (s *fakeAlertSender) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.texts...)
}

// captureRecorder records the Sentry messages.
type captureRecorder struct {
	mu       sync.Mutex
	messages []string
}

func (c *captureRecorder) capture(message string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.messages = append(c.messages, message)
}

func (c *captureRecorder) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return append([]string(nil), c.messages...)
}

type historyAlertsFixture struct {
	alerts   historyAlerts
	alerter  *adminalert.Alerter
	sender   *fakeAlertSender
	captures *captureRecorder
	log      *stateTestLog
}

func newHistoryAlertsFixture(t *testing.T, adminIDs ...int64) historyAlertsFixture {
	t.Helper()

	logs, output := newStateTestLogs(t)
	sender := &fakeAlertSender{}
	alerter, err := adminalert.New(adminalert.Config{
		Sender:   sender,
		AdminIDs: adminIDs,
		Logger:   logs.Logger("telegram/adminalert"),
	})
	if err != nil {
		t.Fatalf("adminalert.New: %v", err)
	}
	t.Cleanup(alerter.Close)
	if err := registerHistoryAlerts(alerter); err != nil {
		t.Fatalf("registerHistoryAlerts: %v", err)
	}
	captures := &captureRecorder{}

	return historyAlertsFixture{
		alerts:   historyAlerts{alerter: alerter, logger: logs.Logger("app"), capture: captures.capture},
		alerter:  alerter,
		sender:   sender,
		captures: captures,
		log:      output,
	}
}

// openIncident returns the snapshot entry of key.
func openIncident(s adminalert.Snapshot, key adminalert.Key) (adminalert.IncidentInfo, bool) {
	for _, info := range s.Open {
		if info.Key == key {
			return info, true
		}
	}

	return adminalert.IncidentInfo{}, false
}

// requireRaised fails unless key is open and not in its resolve hold.
func requireRaised(t *testing.T, s adminalert.Snapshot, key adminalert.Key) adminalert.IncidentInfo {
	t.Helper()

	info, open := openIncident(s, key)
	if !open || info.Resolving {
		t.Fatalf("%s = %+v (open %v), want raised; snapshot %+v", key, info, open, s)
	}

	return info
}

// requireNotRaised fails when key is open and not in its resolve hold.
func requireNotRaised(t *testing.T, s adminalert.Snapshot, key adminalert.Key) {
	t.Helper()

	if info, open := openIncident(s, key); open && !info.Resolving {
		t.Fatalf("%s is raised: %+v", key, info)
	}
}

func TestHistoryAlertsUnavailableRaisesWithSince(t *testing.T) {
	t.Parallel()

	f := newHistoryAlertsFixture(t)
	since := time.Now().Add(-time.Minute).Truncate(time.Second)

	f.alerts.onChange(state.AvailabilityStatus{}, state.AvailabilityStatus{State: state.Unavailable, Since: since})

	info := requireRaised(t, f.alerter.Snapshot(), alertHistorydUnavailable)
	if !info.Since.Equal(since) {
		t.Fatalf("since = %v, want %v", info.Since, since)
	}
	requireNotRaised(t, f.alerter.Snapshot(), alertHistorydIncompatible)
	if got := f.captures.all(); len(got) != 1 || got[0] != "historyd unavailable" {
		t.Fatalf("captures = %q", got)
	}
	if records := f.log.records(t, "history service unavailable, the bot is paused"); len(records) != 1 || records[0]["level"] != "ERROR" {
		t.Fatalf("unavailable records = %v", records)
	}
}

func TestHistoryAlertsIncompatibleReplacesUnavailable(t *testing.T) {
	t.Parallel()

	f := newHistoryAlertsFixture(t)
	unavailable := state.AvailabilityStatus{State: state.Unavailable, Since: time.Now()}
	f.alerts.onChange(state.AvailabilityStatus{}, unavailable)
	f.alerts.onChange(unavailable, state.AvailabilityStatus{State: state.Incompatible, Since: time.Now()})

	snapshot := f.alerter.Snapshot()
	requireRaised(t, snapshot, alertHistorydIncompatible)
	requireNotRaised(t, snapshot, alertHistorydUnavailable)
	if got := f.captures.all(); len(got) != 2 || got[1] != "historyd rejects the bot" {
		t.Fatalf("captures = %q", got)
	}
	if records := f.log.records(t, "history service rejects the bot, the bot is paused"); len(records) != 1 || records[0]["level"] != "ERROR" {
		t.Fatalf("incompatible records = %v", records)
	}

	// The incompatible incident is raised before the unavailable one is
	// resolved, so there is no moment without an open incident.
	var order []string
	for _, line := range strings.Split(strings.TrimSpace(f.log.String()), "\n") {
		switch {
		case strings.Contains(line, `"msg":"alert raised"`) && strings.Contains(line, `"key":"historyd.incompatible"`):
			order = append(order, "raise incompatible")
		case strings.Contains(line, `"msg":"alert resolving"`) && strings.Contains(line, `"key":"historyd.unavailable"`):
			order = append(order, "resolve unavailable")
		}
	}
	if len(order) != 2 || order[0] != "raise incompatible" {
		t.Fatalf("order = %q, want the raise first: %s", order, f.log)
	}
}

func TestHistoryAlertsRecoveryResolvesBoth(t *testing.T) {
	t.Parallel()

	for _, from := range []state.Availability{state.Unavailable, state.Incompatible} {
		t.Run(from.String(), func(t *testing.T) {
			t.Parallel()

			f := newHistoryAlertsFixture(t)
			paused := state.AvailabilityStatus{State: from, Since: time.Now()}
			f.alerts.onChange(state.AvailabilityStatus{}, paused)
			f.alerts.onChange(paused, state.AvailabilityStatus{State: state.Available, Since: time.Now()})

			snapshot := f.alerter.Snapshot()
			requireNotRaised(t, snapshot, alertHistorydUnavailable)
			requireNotRaised(t, snapshot, alertHistorydIncompatible)
			if records := f.log.records(t, "history service available again"); len(records) != 1 || records[0]["level"] != "INFO" {
				t.Fatalf("recovery records = %v", records)
			}
			if got := f.captures.all(); len(got) != 1 {
				t.Fatalf("captures = %q, want only the outage", got)
			}
		})
	}
}

func TestHistoryAlertsEpochChangeNotifies(t *testing.T) {
	t.Parallel()

	f := newHistoryAlertsFixture(t, 42)
	f.alerts.onEpochChange()

	if got := f.alerter.Snapshot().Counters.Events; got != 1 {
		t.Fatalf("events = %d, want 1", got)
	}
	deadline := time.Now().Add(10 * time.Second)
	for len(f.sender.sent()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the epoch change was not sent")
		}
		time.Sleep(time.Millisecond)
	}
	text := f.sender.sent()[0]
	for _, want := range []string{historydEpochChangedTitle, historydEpochChangedHint} {
		if !strings.Contains(text, want) {
			t.Errorf("message %q does not contain %q", text, want)
		}
	}
}

func TestHistoryAlertSpecs(t *testing.T) {
	t.Parallel()

	want := []adminalert.Spec{
		{
			Key:               "historyd.unavailable",
			Kind:              adminalert.KindIncident,
			Title:             "History service unreachable",
			Hint:              "The bot is paused: it reads no new messages, and commands (including /stats) wait until the history service answers again.",
			Grace:             2 * time.Minute,
			ResolveHold:       adminalert.DefaultResolveHold,
			UpdateLossWarning: true,
		},
		{
			Key:               "historyd.incompatible",
			Kind:              adminalert.KindIncident,
			Title:             "History service rejects the bot",
			Hint:              "The bot is paused. Check STATE__REMOTE__AUTH_TOKEN and that the bot and historyd versions use the same protocol.",
			ResolveHold:       adminalert.DefaultResolveHold,
			UpdateLossWarning: true,
		},
		{
			Key:      "historyd.epoch_changed",
			Kind:     adminalert.KindEvent,
			Title:    "History service restarted",
			Hint:     "Conversation history and the image cache were reset.",
			Cooldown: 10 * time.Minute,
		},
	}
	got := historyAlertSpecs()
	if len(got) != len(want) {
		t.Fatalf("specs = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("spec %d = %+v, want %+v", i, got[i], want[i])
		}
	}

	// registerHistoryAlerts registers exactly these: each is taken already.
	alerter, err := adminalert.New(adminalert.Config{Sender: &fakeAlertSender{}, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("adminalert.New: %v", err)
	}
	defer alerter.Close()
	if err := registerHistoryAlerts(alerter); err != nil {
		t.Fatalf("registerHistoryAlerts: %v", err)
	}
	for _, spec := range want {
		if err := alerter.Register(spec); err == nil {
			t.Errorf("%s was not registered", spec.Key)
		}
	}
}

// A paused start whose daemon answers at once must not message anyone: the
// incident ends inside its grace.
func TestPausedStartRaisesThenResolves(t *testing.T) {
	t.Parallel()

	f := newHistoryAlertsFixture(t, 42)
	daemon := newStateTestDaemon(t)
	client, err := historyd.NewClient(historyd.ClientConfig{
		BaseURL: daemon.url,
		Token:   stateTestToken,
		Timeout: 5 * time.Second,
		Logger:  slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close()

	monitor := historyd.NewMonitor(historyd.MonitorConfig{
		Client:    client,
		Initial:   state.AvailabilityStatus{State: state.Unavailable, Since: time.Now()},
		Logger:    slog.New(slog.DiscardHandler),
		OnChange:  f.alerts.onChange,
		Intervals: historyd.MonitorIntervals{Recovery: time.Millisecond, Health: time.Hour},
	})
	monitor.Start(t.Context())
	deadline := time.Now().Add(10 * time.Second)
	for monitor.Stats().Changes < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("monitor changes = %d, want 2", monitor.Stats().Changes)
		}
		time.Sleep(time.Millisecond)
	}
	// Stop joins the probe goroutine, so the second OnChange has returned.
	monitor.Stop()

	snapshot := f.alerter.Snapshot()
	if snapshot.Counters.Raised != 1 {
		t.Fatalf("raised = %d, want 1", snapshot.Counters.Raised)
	}
	requireNotRaised(t, snapshot, alertHistorydUnavailable)
	if info, open := openIncident(snapshot, alertHistorydUnavailable); open && info.Notified {
		t.Fatalf("the paused start was notified: %+v", info)
	}

	// Close ends the hold: the incident ends silently.
	f.alerter.Close()
	if open := f.alerter.Snapshot().Open; len(open) != 0 {
		t.Fatalf("open incidents after close = %+v", open)
	}
	if sent := f.sender.sent(); len(sent) != 0 {
		t.Fatalf("sent %q, want nothing", sent)
	}
}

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

func TestHasAlertRecipients(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		ids  []int64
		want bool
	}{
		{nil, false},
		{[]int64{-100, 0}, false},
		{[]int64{-100, 7}, true},
	} {
		if got := hasAlertRecipients(tc.ids); got != tc.want {
			t.Errorf("hasAlertRecipients(%v) = %v, want %v", tc.ids, got, tc.want)
		}
	}
}

func TestNewAlertBot(t *testing.T) {
	t.Parallel()

	logs, output := newStateTestLogs(t)
	const token = "123456:test-token-ABCDEFGHIJKLMNOPQRSTUVWX"
	alertBot, err := newAlertBot(token, logs)
	if err != nil || alertBot == nil {
		t.Fatalf("newAlertBot: %v", err)
	}
	if _, err := newAlertBot("not a token", logs); !errors.Is(err, tg.ErrInvalidToken) {
		t.Fatalf("newAlertBot with a malformed token: %v, want ErrInvalidToken", err)
	}
	if strings.Contains(output.String(), token) {
		t.Fatal("the token leaked into the log")
	}
}
