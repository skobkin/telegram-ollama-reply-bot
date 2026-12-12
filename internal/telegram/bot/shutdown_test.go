package bot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"

	ta "github.com/mymmrac/telego/telegoapi"
	th "github.com/mymmrac/telego/telegohandler"

	tg "github.com/mymmrac/telego"
	_ "modernc.org/sqlite"
)

const oneGroupMessageUpdate = `[{"update_id":1,"message":{"message_id":1,"date":1,` +
	`"chat":{"id":-100,"type":"supergroup"},"from":{"id":5,"is_bot":false,"first_name":"U"},"text":"hello"}}]`

// updateOnceThenIdle serves one update on the first getUpdates and keeps
// later polls open until the bot's context ends, like an idle long poll.
func updateOnceThenIdle() pollingCallerFunc {
	var served atomic.Bool

	return func(ctx context.Context) (*ta.Response, error) {
		if served.CompareAndSwap(false, true) {
			return &ta.Response{Ok: true, Result: []byte(oneGroupMessageUpdate)}, nil
		}
		<-ctx.Done()

		return nil, ctx.Err()
	}
}

// handlerRoute is an admin UI that registers one handler for every message,
// ahead of the ephemeral-state middlewares, so a test controls how long an
// update is processed.
type handlerRoute struct{ handle th.Handler }

func (r handlerRoute) RegisterRoutes(bh *th.BotHandler, _ int64, _ th.Predicate) {
	bh.Handle(r.handle, th.AnyMessage())
}

func (handlerRoute) SyncCommandMenus(context.Context) {}

func (handlerRoute) IsAdminInput(tg.Message) bool { return false }

// shutdownHarness runs a bot whose single update is held in a test-controlled
// handler.
type shutdownHarness struct {
	bot     *Bot
	cancel  context.CancelFunc
	logs    *safeBuffer
	entered chan struct{}
	release chan struct{}
	handled chan struct{}
	done    <-chan error

	releaseOnce *sync.Once
}

// newShutdownHarness starts Run with one update in flight. The handler waits
// for release and then returns handlerErr, ignoring cancellation like a stuck
// call would.
func newShutdownHarness(t *testing.T, drain time.Duration, handlerErr error) *shutdownHarness {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	h := &shutdownHarness{
		cancel:  cancel,
		logs:    &safeBuffer{},
		entered: make(chan struct{}),
		release: make(chan struct{}),
		handled: make(chan struct{}),
	}
	h.bot = newRunTestBot(ctx, t, updateOnceThenIdle())
	h.bot.logger = slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.bot.handlerDrainTimeout = drain
	h.bot.SetAdminUI(handlerRoute{handle: func(*th.Context, tg.Update) error {
		defer close(h.handled)
		close(h.entered)
		<-h.release

		return handlerErr
	}})

	done := make(chan error, 1)
	go func() { done <- h.bot.Run() }()
	h.done = done

	// Never leave the handler blocked, whatever the test outcome.
	h.releaseOnce = &sync.Once{}
	t.Cleanup(h.releaseHandler)

	select {
	case <-h.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the update never reached the handler")
	}

	return h
}

func (h *shutdownHarness) releaseHandler() { h.releaseOnce.Do(func() { close(h.release) }) }

func awaitLog(t *testing.T, logs *safeBuffer, want string) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(logs.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("log never contained %q:\n%s", want, logs.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A handler that ignores cancellation must not hold shutdown: Run returns
// after the drain deadline, says how many handlers were left, and reports
// nothing to Sentry.
func TestRunStopsWaitingForAHandlerThatIgnoresCancellation(t *testing.T) {
	counter := bindSentryEventCounter(t)
	const drain = 200 * time.Millisecond
	h := newShutdownHarness(t, drain, nil)

	started := time.Now()
	h.cancel()
	if err := awaitRun(t, h.done); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	if elapsed := time.Since(started); elapsed < drain {
		t.Fatalf("Run returned after %v, before the %v deadline: the handler was still running", elapsed, drain)
	}

	logs := h.logs.String()
	if !strings.Contains(logs, `level=WARN msg="update handlers still running after the shutdown deadline" running=1 deadline=200ms`) {
		t.Fatalf("missing the shutdown warning with the handler count:\n%s", logs)
	}
	if strings.Contains(logs, "level=ERROR") {
		t.Fatalf("shutdown logged at ERROR:\n%s", logs)
	}
	if got := counter.events.Load(); got != 0 {
		t.Fatalf("%d Sentry events, want 0", got)
	}
	if !h.bot.shuttingDown.Load() {
		t.Fatal("the shutting-down flag was not set")
	}
	if got := h.bot.runningHandlers.Load(); got != 1 {
		t.Fatalf("running handlers = %d, want 1", got)
	}

	h.releaseHandler()
	<-h.handled
	deadline := time.Now().Add(10 * time.Second)
	for h.bot.runningHandlers.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the released handler never left the running count")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The handler that outlives the deadline fails on a closed store: that is
// the expected end of it, not an ERROR.
func TestLateHandlerFailureAfterShutdownIsQuiet(t *testing.T) {
	counter := bindSentryEventCounter(t)
	h := newShutdownHarness(t, 100*time.Millisecond, fmt.Errorf("resolve chat: %w", errors.New("sql: database is closed")))

	h.cancel()
	if err := awaitRun(t, h.done); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	h.releaseHandler()

	awaitLog(t, h.logs, `level=DEBUG msg="update failed while shutting down"`)
	if strings.Contains(h.logs.String(), "level=ERROR") {
		t.Fatalf("a late handler logged at ERROR:\n%s", h.logs.String())
	}
	if got := counter.events.Load(); got != 0 {
		t.Fatalf("%d Sentry events, want 0", got)
	}
}

// With handlers that return, the drain is not waited out and nothing is
// reported.
func TestRunShutdownWithFinishedHandlersDoesNotWaitForTheDeadline(t *testing.T) {
	counter := bindSentryEventCounter(t)
	// A deadline far beyond awaitRun's bound: waiting it out fails the test.
	h := newShutdownHarness(t, time.Minute, nil)
	h.releaseHandler()
	<-h.handled

	h.cancel()
	if err := awaitRun(t, h.done); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}

	if strings.Contains(h.logs.String(), "still running") {
		t.Fatalf("unexpected shutdown warning:\n%s", h.logs.String())
	}
	if h.bot.shuttingDown.Load() {
		t.Fatal("the shutting-down flag was set although every handler returned")
	}
	if got := counter.events.Load(); got != 0 {
		t.Fatalf("%d Sentry events, want 0", got)
	}
}

func TestHandlerDrainTimeoutDefault(t *testing.T) {
	if got := (&Bot{}).drainTimeout(); got != handlerDrainTimeout {
		t.Fatalf("default drain = %v, want %v", got, handlerDrainTimeout)
	}
	if got := (&Bot{handlerDrainTimeout: time.Second}).drainTimeout(); got != time.Second {
		t.Fatalf("overridden drain = %v, want 1s", got)
	}
}

// boundedHistory is a history store with an RPC timeout, like the remote
// backend.
type boundedHistory struct {
	state.ConversationStore
	timeout time.Duration
}

func (h boundedHistory) OperationTimeout() time.Duration { return h.timeout }

// With the remote backend the wait covers the record budget of a message
// Telegram already confirmed (2 × timeout + 1 s) plus a margin, and never
// drops below the default.
func TestHandlerDrainTimeoutCoversTheRemoteRecordBudget(t *testing.T) {
	tests := []struct {
		timeout time.Duration
		want    time.Duration
	}{
		{timeout: time.Second, want: handlerDrainTimeout},
		{timeout: 5 * time.Second, want: 15 * time.Second},
		{timeout: 10 * time.Second, want: 25 * time.Second},
	}
	for _, tc := range tests {
		b := &Bot{history: boundedHistory{timeout: tc.timeout}}
		got := b.drainTimeout()
		if got != tc.want {
			t.Errorf("timeout %v: drain = %v, want %v", tc.timeout, got, tc.want)
		}
		if record := state.RecordBudget(b.history, 0); got <= record {
			t.Errorf("timeout %v: drain %v does not outlast the record budget %v", tc.timeout, got, record)
		}
	}
}

// The wait must outlast the longest step a cancelled handler still performs
// that does not follow the cancellation: the preview worker join followed by
// the delete on a detached deadline.
func TestHandlerDrainTimeoutCoversPreviewCleanup(t *testing.T) {
	if floor := previewFinalizeJoinTimeout + previewDeleteTimeout; handlerDrainTimeout <= floor {
		t.Fatalf("handlerDrainTimeout %v does not cover the preview cleanup of %v", handlerDrainTimeout, floor)
	}
}

func TestReportErrorSilencesShutdownErrorsOnlyAfterTheDeadline(t *testing.T) {
	boom := errors.New("backend exploded")

	tests := []struct {
		name         string
		shuttingDown bool
		err          error
		wantError    bool
	}{
		{"closed database while running", false, errors.New("sql: database is closed"), true},
		{"closed database late", true, fmt.Errorf("load: %w", errors.New("sql: database is closed")), false},
		{"closed connection late", true, fmt.Errorf("load: %w", sql.ErrConnDone), false},
		{"closed network late", true, fmt.Errorf("send: %w", net.ErrClosed), false},
		{"cancellation late", true, fmt.Errorf("send: %w", context.Canceled), false},
		{"genuine failure late", true, boom, true},
		{"genuine failure running", false, boom, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			counter := bindSentryEventCounter(t)
			logs := &safeBuffer{}
			logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			b := &Bot{}
			b.shuttingDown.Store(tt.shuttingDown)

			b.reportError(logger, "step failed", tt.err, "chat_id", 7)

			out := logs.String()
			if got := strings.Contains(out, "level=ERROR"); got != tt.wantError {
				t.Fatalf("ERROR logged = %v, want %v:\n%s", got, tt.wantError, out)
			}
			if !strings.Contains(out, "chat_id=7") {
				t.Fatalf("attributes lost:\n%s", out)
			}
			wantEvents := int32(0)
			if tt.wantError && !errors.Is(tt.err, context.Canceled) {
				wantEvents = 1
			}
			if got := counter.events.Load(); got != wantEvents {
				t.Fatalf("%d Sentry events, want %d", got, wantEvents)
			}
		})
	}
}

// A closed database returns errors instead of panicking, so the store the
// shutdown closes under a late handler cannot crash it.
func TestClosedDatabaseFailsWithAnErrorInsteadOfPanicking(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+t.TempDir()+"/closed.db")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	_, err = db.ExecContext(context.Background(), "SELECT 1")
	if err == nil {
		t.Fatal("a closed database accepted a statement")
	}
	if !isShutdownError(err) {
		t.Fatalf("closed database error %q is not recognized as a shutdown error", err)
	}
}

// The app marks the bot as shutting down when it gives up waiting for a
// scheduled task run, so the run's closed-store errors are not reported.
func TestMarkShuttingDownSilencesLateShutdownErrors(t *testing.T) {
	counter := bindSentryEventCounter(t)
	logs := &safeBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	b := &Bot{}
	closed := errors.New("sql: database is closed")

	b.reportError(logger, "before", closed)
	b.MarkShuttingDown()
	b.reportError(logger, "after", closed)

	out := logs.String()
	if !strings.Contains(out, "level=ERROR msg=before") || strings.Contains(out, "level=ERROR msg=after") {
		t.Fatalf("only the error before the mark is reported at ERROR:\n%s", out)
	}
	if got := counter.events.Load(); got != 1 {
		t.Fatalf("%d Sentry events, want 1", got)
	}
}
