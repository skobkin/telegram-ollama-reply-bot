package historyd

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1/historydv1connect"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/memory"
)

// newEpochServer builds a Server over fresh memory stores with testToken and
// the given epoch: a daemon instance after a restart.
func newEpochServer(t *testing.T, epoch string) *Server {
	t.Helper()
	stores := memory.New(memory.Config{}, discardLogger())
	svc := NewService(stores.Conversations(), stores.Images(), ServiceOptions{Epoch: epoch, Logger: discardLogger()})
	srv, err := NewServer(svc, ServerConfig{Token: testToken, Logger: discardLogger()})
	if err != nil {
		t.Fatal(err)
	}

	return srv
}

// testDaemon serves a swappable Server behind a hook that can fail, delay or
// inspect requests, and counts every request it receives.
type testDaemon struct {
	t        *testing.T
	requests atomic.Int64
	url      string

	mu      sync.Mutex
	handler http.Handler
	hook    func(w http.ResponseWriter, r *http.Request, n int64) bool
}

func newTestDaemon(t *testing.T) *testDaemon {
	t.Helper()
	d := &testDaemon{t: t, handler: newEpochServer(t, testEpoch).Handler()}
	hs := httptest.NewServer(d)
	t.Cleanup(hs.Close)
	d.url = hs.URL

	return d
}

func (d *testDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n := d.requests.Add(1)
	d.mu.Lock()
	hook := d.hook
	d.mu.Unlock()
	if hook != nil && hook(w, r, n) {
		return
	}
	// Read after the hook: it may have swapped the daemon.
	d.mu.Lock()
	h := d.handler
	d.mu.Unlock()
	h.ServeHTTP(w, r)
}

// setHook installs hook; it handles a request by returning true. n counts
// the requests since the last resetCount.
func (d *testDaemon) setHook(hook func(w http.ResponseWriter, r *http.Request, n int64) bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.hook = hook
}

// swap replaces the daemon with a new instance of the given epoch and
// returns the old handler.
func (d *testDaemon) swap(epoch string) http.Handler {
	next := newEpochServer(d.t, epoch).Handler()
	d.mu.Lock()
	defer d.mu.Unlock()
	old := d.handler
	d.handler = next

	return old
}

func (d *testDaemon) resetCount() { d.requests.Store(0) }

func (d *testDaemon) count() int64 { return d.requests.Load() }

func newTestClient(t *testing.T, url string, mod func(*ClientConfig)) *Client {
	t.Helper()
	cfg := ClientConfig{BaseURL: url, Token: testToken, Timeout: 5 * time.Second, Logger: discardLogger()}
	if mod != nil {
		mod(&cfg)
	}
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)

	return c
}

// helloClient returns a client for d that has learned the epoch, with the
// request count reset.
func helloClient(t *testing.T, d *testDaemon, mod func(*ClientConfig)) *Client {
	t.Helper()
	c := newTestClient(t, d.url, mod)
	if _, err := c.Hello(t.Context()); err != nil {
		t.Fatalf("Hello: %v", err)
	}
	d.resetCount()

	return c
}

func overview(ctx context.Context, c *Client) error {
	_, _, err := call(ctx, c, "Overview", callRead, c.history.Overview, &historydv1.OverviewRequest{Scope: testScope})

	return err
}

func appendWithID(ctx context.Context, c *Client, id int64) error {
	msg := &historydv1.AppendMessageRequest{Scope: testScope, Message: &historydv1.Message{
		ChatId: testScope.GetChatId(), MessageId: id, Text: "hello", Name: "n",
	}}
	_, _, err := call(ctx, c, "AppendMessage", callWriteIdempotent, c.history.AppendMessage, msg)

	return err
}

func reject503(w http.ResponseWriter, _ *http.Request, _ int64) bool {
	http.Error(w, "unavailable", http.StatusServiceUnavailable)

	return true
}

func TestNewClientValidates(t *testing.T) {
	t.Parallel()

	good := ClientConfig{BaseURL: "http://historyd:8080", Token: testToken, Timeout: time.Second}
	tests := map[string]func(*ClientConfig){
		"empty url":        func(c *ClientConfig) { c.BaseURL = "" },
		"empty token":      func(c *ClientConfig) { c.Token = "" },
		"zero timeout":     func(c *ClientConfig) { c.Timeout = 0 },
		"negative timeout": func(c *ClientConfig) { c.Timeout = -time.Second },
		"other scheme":     func(c *ClientConfig) { c.BaseURL = "ftp://historyd" },
		"empty host":       func(c *ClientConfig) { c.BaseURL = "http://" },
		"unparseable url":  func(c *ClientConfig) { c.BaseURL = "http://[::1" },
	}
	for name, mod := range tests {
		cfg := good
		mod(&cfg)
		if _, err := NewClient(cfg); err == nil {
			t.Errorf("%s: NewClient succeeded", name)
		}
	}
	c, err := NewClient(good)
	if err != nil {
		t.Fatalf("NewClient(good): %v", err)
	}
	defer c.Close()
	if got := c.Epoch(); got != "" {
		t.Fatalf("Epoch() before Hello = %q", got)
	}
}

func TestClientSendsGateHeaders(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	var mu sync.Mutex
	headers := map[string]http.Header{}
	d.setHook(func(_ http.ResponseWriter, r *http.Request, _ int64) bool {
		mu.Lock()
		defer mu.Unlock()
		headers[r.URL.Path] = r.Header.Clone()

		return false
	})
	c := newTestClient(t, d.url, nil)
	info, err := c.Hello(t.Context())
	if err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if info.Epoch != testEpoch || c.Epoch() != testEpoch {
		t.Fatalf("Hello epoch %q, client epoch %q, want %q", info.Epoch, c.Epoch(), testEpoch)
	}
	if err := c.Health(t.Context()); err != nil {
		t.Fatalf("Health: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	hello := headers[historydv1connect.SystemServiceHelloProcedure]
	health := headers[historydv1connect.SystemServiceHealthProcedure]
	for name, h := range map[string]http.Header{"Hello": hello, "Health": health} {
		if got := h.Get("Authorization"); got != "Bearer "+testToken {
			t.Errorf("%s Authorization = %q", name, got)
		}
		if got := h.Get(HeaderProtocol); got != testProtocol {
			t.Errorf("%s protocol = %q", name, got)
		}
	}
	if v := hello.Values(HeaderEpoch); len(v) != 0 {
		t.Errorf("Hello carried an epoch header %q", v)
	}
	if got := health.Get(HeaderEpoch); got != testEpoch {
		t.Errorf("Health epoch = %q, want %q", got, testEpoch)
	}
}

func TestClientRetriesTransientReads(t *testing.T) {
	t.Parallel()

	t.Run("passes on the third attempt", func(t *testing.T) {
		t.Parallel()
		d := newTestDaemon(t)
		var logs bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		c := helloClient(t, d, func(cfg *ClientConfig) { cfg.Logger = logger })
		d.setHook(func(w http.ResponseWriter, r *http.Request, n int64) bool {
			return n <= 2 && reject503(w, r, n)
		})
		if err := overview(t.Context(), c); err != nil {
			t.Fatalf("Overview: %v", err)
		}
		if got := d.count(); got != 3 {
			t.Fatalf("requests = %d, want 3", got)
		}
		if got := strings.Count(logs.String(), "rpc=Overview code=unavailable"); got != 2 {
			t.Fatalf("DEBUG lines for the failed attempts = %d, want 2:\n%s", got, logs.String())
		}
	})

	t.Run("gives up after three attempts", func(t *testing.T) {
		t.Parallel()
		d := newTestDaemon(t)
		c := helloClient(t, d, nil)
		d.setHook(reject503)
		err := overview(t.Context(), c)
		if !errors.Is(err, state.ErrUnavailable) {
			t.Fatalf("Overview error = %v, want ErrUnavailable", err)
		}
		if got := d.count(); got != 3 {
			t.Fatalf("requests = %d, want 3", got)
		}
	})

	t.Run("commit and write-once are not retried", func(t *testing.T) {
		t.Parallel()
		d := newTestDaemon(t)
		c := helloClient(t, d, nil)
		d.setHook(reject503)
		_, _, err := call(t.Context(), c, "SetEarlierSummary", callCommit, c.history.SetEarlierSummary,
			&historydv1.SetEarlierSummaryRequest{Scope: testScope, Commit: &historydv1.SummaryCommit{}})
		if !errors.Is(err, state.ErrUnavailable) || d.count() != 1 {
			t.Fatalf("commit: error %v after %d requests, want ErrUnavailable after 1", err, d.count())
		}
		d.resetCount()
		_, _, err = call(t.Context(), c, "ResetChat", callWriteOnce, c.history.ResetChat,
			&historydv1.ResetChatRequest{ChatId: testScope.GetChatId()})
		if !errors.Is(err, state.ErrUnavailable) || d.count() != 1 {
			t.Fatalf("write-once: error %v after %d requests, want ErrUnavailable after 1", err, d.count())
		}
	})

	t.Run("retried is reported", func(t *testing.T) {
		t.Parallel()
		d := newTestDaemon(t)
		c := helloClient(t, d, nil)
		_, retried, err := call(t.Context(), c, "AppendMessage", callWriteIdempotent, c.history.AppendMessage,
			&historydv1.AppendMessageRequest{Scope: testScope, Message: &historydv1.Message{ChatId: testScope.GetChatId(), MessageId: 1, Text: "a"}})
		if err != nil || retried {
			t.Fatalf("first append: retried %v, error %v", retried, err)
		}
		d.setHook(func(w http.ResponseWriter, r *http.Request, n int64) bool {
			return n == 2 && reject503(w, r, n)
		})
		_, retried, err = call(t.Context(), c, "AppendMessage", callWriteIdempotent, c.history.AppendMessage,
			&historydv1.AppendMessageRequest{Scope: testScope, Message: &historydv1.Message{ChatId: testScope.GetChatId(), MessageId: 2, Text: "b"}})
		if err != nil || !retried {
			t.Fatalf("append after a 503: retried %v, error %v; want a retried success", retried, err)
		}
	})

	t.Run("cancel during the pause", func(t *testing.T) {
		t.Parallel()
		d := newTestDaemon(t)
		c := helloClient(t, d, func(cfg *ClientConfig) { cfg.Timeout = 3 * time.Hour })
		c.retryPauses = []time.Duration{time.Hour, time.Hour}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		d.setHook(func(w http.ResponseWriter, r *http.Request, n int64) bool {
			time.AfterFunc(20*time.Millisecond, cancel)

			return reject503(w, r, n)
		})
		start := time.Now()
		err := overview(ctx, c)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Overview error = %v, want context.Canceled", err)
		}
		if elapsed := time.Since(start); elapsed > time.Minute {
			t.Fatalf("Overview returned after %v, not at the cancellation", elapsed)
		}
		if got := d.count(); got != 1 {
			t.Fatalf("requests = %d, want 1", got)
		}
	})
}

func TestClientTimeoutIsUnavailable(t *testing.T) {
	t.Parallel()

	// sleep holds a request until the client leaves or the test ends; the
	// server does not always see a canceled HTTP/1 client in time.
	sleep := func(t *testing.T) func(http.ResponseWriter, *http.Request, int64) bool {
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })

		return func(_ http.ResponseWriter, r *http.Request, _ int64) bool {
			select {
			case <-r.Context().Done():
			case <-release:
			}

			return true
		}
	}
	wireDeadline := func(w http.ResponseWriter, r *http.Request, _ int64) bool {
		_ = connect.NewErrorWriter().Write(w, r, connect.NewError(connect.CodeDeadlineExceeded, errors.New(messageDeadlineExceeded)))

		return true
	}

	t.Run("client budget", func(t *testing.T) {
		t.Parallel()
		d := newTestDaemon(t)
		// Hello runs with the default budget; a loaded CPU may not fit it
		// into the short one.
		c := helloClient(t, d, nil)
		c.timeout = 100 * time.Millisecond
		d.setHook(sleep(t))
		err := overview(t.Context(), c)
		if !errors.Is(err, state.ErrUnavailable) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Overview error = %v, want ErrUnavailable and not DeadlineExceeded", err)
		}
	})

	t.Run("caller deadline", func(t *testing.T) {
		t.Parallel()
		d := newTestDaemon(t)
		c := helloClient(t, d, nil)
		d.setHook(sleep(t))
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		if err := overview(ctx, c); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Overview error = %v, want context.DeadlineExceeded", err)
		}
	})

	t.Run("daemon answers first, client budget binding", func(t *testing.T) {
		t.Parallel()
		d := newTestDaemon(t)
		c := helloClient(t, d, nil)
		d.setHook(wireDeadline)
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		err := c.Health(ctx)
		if !errors.Is(err, state.ErrUnavailable) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Health error = %v, want ErrUnavailable and not DeadlineExceeded", err)
		}
	})

	t.Run("daemon answers first, caller deadline binding", func(t *testing.T) {
		t.Parallel()
		d := newTestDaemon(t)
		c := helloClient(t, d, nil)
		d.setHook(wireDeadline)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := c.Health(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Health error = %v, want context.DeadlineExceeded", err)
		}
	})

	t.Run("done caller sends nothing", func(t *testing.T) {
		t.Parallel()
		d := newTestDaemon(t)
		c := helloClient(t, d, nil)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := c.Health(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("Health error = %v, want context.Canceled", err)
		}
		if got := d.count(); got != 0 {
			t.Fatalf("requests = %d, want 0", got)
		}
	})
}

func TestClientRepairsInvalidUTF8(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	c := helloClient(t, d, nil)
	_, _, err := call(t.Context(), c, "Search", callRead, c.history.Search, &historydv1.SearchRequest{
		Scope: testScope, Query: &historydv1.SearchQuery{Keywords: []string{"a\xffb"}, Limit: 5},
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if got := d.count(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
}

func TestClientPinSeesTwoEpochs(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	c := helloClient(t, d, nil)
	arrived := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseFirst := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseFirst)
	d.setHook(func(w http.ResponseWriter, r *http.Request, n int64) bool {
		if n != 1 {
			return false
		}
		// The first read reached the old daemon, which restarts now; its
		// answer is held until the second read has bound the pin to the
		// new epoch.
		old := d.swap("epoch-2")
		close(arrived)
		<-release
		old.ServeHTTP(w, r)

		return true
	})

	ctx, pin := state.WithEpochPin(t.Context())
	first := make(chan error, 1)
	go func() { first <- overview(ctx, c) }()
	<-arrived
	if err := overview(ctx, c); err != nil {
		t.Fatalf("second read: %v, want a success on the resend", err)
	}
	if got := d.count(); got != 3 {
		t.Fatalf("requests = %d, want 3 (first held, second rejected and resent)", got)
	}
	if got := pin.Epoch(); got != "epoch-2" {
		t.Fatalf("pin epoch = %q, want epoch-2", got)
	}
	releaseFirst()
	if err := <-first; !errors.Is(err, state.ErrEpochChanged) {
		t.Fatalf("first read: %v, want ErrEpochChanged (its epoch differs from the pin's)", err)
	}
	if !errors.Is(pin.Err(), state.ErrEpochChanged) {
		t.Fatalf("pin.Err() = %v, want ErrEpochChanged", pin.Err())
	}
}

func TestClientPinnedCommitAfterAdoption(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	c := helloClient(t, d, nil)
	commitCtx, commitPin := state.WithEpochPin(t.Context())
	readCtx, readPin := state.WithEpochPin(t.Context())
	for _, ctx := range []context.Context{commitCtx, readCtx} {
		if err := overview(ctx, c); err != nil {
			t.Fatalf("pinned read at %s: %v", testEpoch, err)
		}
	}

	d.swap("epoch-2")
	if err := overview(t.Context(), c); err != nil {
		t.Fatalf("unpinned read after the restart: %v", err)
	}
	if got := c.Epoch(); got != "epoch-2" {
		t.Fatalf("client epoch = %q, want epoch-2", got)
	}

	d.resetCount()
	_, _, err := call(commitCtx, c, "SetEarlierSummary", callCommit, c.history.SetEarlierSummary,
		&historydv1.SetEarlierSummaryRequest{Scope: testScope, Commit: &historydv1.SummaryCommit{}})
	if !errors.Is(err, state.ErrEpochChanged) {
		t.Fatalf("pinned commit: %v, want ErrEpochChanged", err)
	}
	if !errors.Is(commitPin.Err(), state.ErrEpochChanged) {
		t.Fatalf("commit pin.Err() = %v, want ErrEpochChanged", commitPin.Err())
	}
	if err := overview(readCtx, c); !errors.Is(err, state.ErrEpochChanged) {
		t.Fatalf("pinned read: %v, want ErrEpochChanged", err)
	}
	if !errors.Is(readPin.Err(), state.ErrEpochChanged) {
		t.Fatalf("read pin.Err() = %v, want ErrEpochChanged", readPin.Err())
	}
	if got := d.count(); got != 0 {
		t.Fatalf("requests = %d, want 0 (both stopped before sending)", got)
	}
}

func TestClientFailedPinStopsReads(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	c := helloClient(t, d, nil)
	ctx, pin := state.WithEpochPin(t.Context())
	if err := overview(ctx, c); err != nil {
		t.Fatalf("pinned read: %v", err)
	}
	// The epoch is still current: only the failure stops the read.
	pin.Fail(errRemoteProtocol)
	d.resetCount()
	if err := overview(ctx, c); !errors.Is(err, state.ErrIncompatible) {
		t.Fatalf("read on a failed pin: %v, want ErrIncompatible", err)
	}
	if got := d.count(); got != 0 {
		t.Fatalf("requests = %d, want 0", got)
	}
}

func TestClientAdoptsNewEpoch(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	var changes atomic.Int64
	c := helloClient(t, d, func(cfg *ClientConfig) { cfg.OnEpochChange = func() { changes.Add(1) } })
	if got := changes.Load(); got != 0 {
		t.Fatalf("OnEpochChange called %d times on the first Hello", got)
	}

	d.swap("epoch-2")
	if err := overview(t.Context(), c); err != nil {
		t.Fatalf("Overview after a restart: %v", err)
	}
	if got := d.count(); got != 2 {
		t.Fatalf("requests = %d, want 2 (rejected, then resent)", got)
	}
	if got := c.Epoch(); got != "epoch-2" {
		t.Fatalf("Epoch() = %q, want epoch-2", got)
	}
	if got := changes.Load(); got != 1 {
		t.Fatalf("OnEpochChange called %d times, want 1", got)
	}

	d.swap("epoch-3")
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Go(func() { errs[i] = overview(t.Context(), c) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("concurrent read %d: %v", i, err)
		}
	}
	if got := c.Epoch(); got != "epoch-3" {
		t.Fatalf("Epoch() = %q, want epoch-3", got)
	}
	if got := changes.Load(); got != 2 {
		t.Fatalf("OnEpochChange called %d times in total, want 2", got)
	}
}

func TestClientPinnedReadFailsAfterRestart(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	c := helloClient(t, d, nil)
	ctx, pin := state.WithEpochPin(t.Context())
	if err := overview(ctx, c); err != nil {
		t.Fatalf("first pinned read: %v", err)
	}
	if got := pin.Epoch(); got != testEpoch {
		t.Fatalf("pin epoch = %q, want %q", got, testEpoch)
	}

	d.swap("epoch-2")
	d.resetCount()
	err := overview(ctx, c)
	if !errors.Is(err, state.ErrEpochChanged) {
		t.Fatalf("pinned read after a restart: %v, want ErrEpochChanged", err)
	}
	if got := d.count(); got != 1 {
		t.Fatalf("requests = %d, want 1 (a bound pinned read is not resent)", got)
	}
	if !errors.Is(pin.Err(), state.ErrEpochChanged) {
		t.Fatalf("pin.Err() = %v, want ErrEpochChanged", pin.Err())
	}
	if got := c.Epoch(); got != "epoch-2" {
		t.Fatalf("client epoch = %q, want epoch-2", got)
	}

	d.resetCount()
	if err := overview(ctx, c); !errors.Is(err, state.ErrEpochChanged) {
		t.Fatalf("second pinned read: %v, want ErrEpochChanged", err)
	}
	if got := d.count(); got != 0 {
		t.Fatalf("second pinned read sent %d requests, want 0", got)
	}

	if err := appendWithID(ctx, c, 10); err != nil {
		t.Fatalf("pinned append after the restart: %v", err)
	}
	if got := pin.Epoch(); got != testEpoch {
		t.Fatalf("pin epoch after the append = %q, want %q", got, testEpoch)
	}
}

func TestClientPinBindsOnlyByBindingKinds(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	c := helloClient(t, d, nil)
	ctx, pin := state.WithEpochPin(t.Context())
	if err := c.Health(ctx); err != nil {
		t.Fatalf("Health: %v", err)
	}
	// The empty commit is refused by the store; the request still went
	// through the gate.
	if _, _, err := call(ctx, c, "SetEarlierSummary", callCommit, c.history.SetEarlierSummary,
		&historydv1.SetEarlierSummaryRequest{Scope: testScope, Commit: &historydv1.SummaryCommit{}}); err != nil &&
		!errors.Is(err, state.ErrStale) && !errors.Is(err, state.ErrInvalid) {
		t.Fatalf("SetEarlierSummary: %v", err)
	}
	if got := pin.Epoch(); got != "" {
		t.Fatalf("plain and commit calls bound the pin to %q", got)
	}
	if err := appendWithID(ctx, c, 1); err != nil {
		t.Fatalf("append: %v", err)
	}
	if got := pin.Epoch(); got != testEpoch {
		t.Fatalf("append left the pin at %q, want %q", got, testEpoch)
	}
}

func TestClientCommitIsNeverResent(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	c := helloClient(t, d, nil)
	d.swap("epoch-2")
	ctx, pin := state.WithEpochPin(t.Context())
	_, _, err := call(ctx, c, "SetEarlierSummary", callCommit, c.history.SetEarlierSummary,
		&historydv1.SetEarlierSummaryRequest{Scope: testScope, Commit: &historydv1.SummaryCommit{}})
	if !errors.Is(err, state.ErrEpochChanged) {
		t.Fatalf("commit after a restart: %v, want ErrEpochChanged", err)
	}
	if got := d.count(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
	if !errors.Is(pin.Err(), state.ErrEpochChanged) {
		t.Fatalf("pin.Err() = %v, want ErrEpochChanged", pin.Err())
	}
	if got := c.Epoch(); got != "epoch-2" {
		t.Fatalf("client epoch = %q, want epoch-2 (adopted without a resend)", got)
	}
}

func TestClientBadTokenIsIncompatible(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	c := newTestClient(t, d.url, func(cfg *ClientConfig) { cfg.Token = "wrong-token-0123456789abcdef0123" })

	ctx, pin := state.WithEpochPin(t.Context())
	if err := c.Health(ctx); !errors.Is(err, state.ErrIncompatible) {
		t.Fatalf("Health: %v, want ErrIncompatible", err)
	}
	if err := pin.Err(); err != nil {
		t.Fatalf("a plain call failed the pin: %v", err)
	}
	d.resetCount()
	if err := overview(ctx, c); !errors.Is(err, state.ErrIncompatible) {
		t.Fatalf("Overview: %v, want ErrIncompatible", err)
	}
	if got := d.count(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
	if !errors.Is(pin.Err(), state.ErrIncompatible) {
		t.Fatalf("pin.Err() = %v, want ErrIncompatible", pin.Err())
	}
}

func TestClientIgnoresProxyForPlainHTTP(t *testing.T) {
	t.Parallel()

	plain := newTestClient(t, "http://historyd:8080", nil)
	if plain.transport.Proxy != nil {
		t.Fatal("http client uses a proxy")
	}
	if plain.transport.MaxIdleConnsPerHost != 16 {
		t.Fatalf("MaxIdleConnsPerHost = %d, want 16", plain.transport.MaxIdleConnsPerHost)
	}
	tls := newTestClient(t, "https://historyd:8443", nil)
	if tls.transport.Proxy == nil {
		t.Fatal("https client ignores the proxy environment")
	}
}

func TestClientDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()

	var other atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { other.Add(1) }))
	t.Cleanup(target.Close)
	d := newTestDaemon(t)
	c := helloClient(t, d, nil)
	d.setHook(func(w http.ResponseWriter, r *http.Request, _ int64) bool {
		http.Redirect(w, r, target.URL+historydv1connect.SystemServiceHealthProcedure, http.StatusTemporaryRedirect)

		return true
	})
	if err := c.Health(t.Context()); err == nil {
		t.Fatal("Health through a redirect succeeded")
	}
	if got := other.Load(); got != 0 {
		t.Fatalf("the redirect target saw %d requests", got)
	}
}

type otherProtocolSystem struct {
	historydv1connect.UnimplementedSystemServiceHandler
}

func (otherProtocolSystem) Hello(context.Context, *connect.Request[historydv1.HelloRequest]) (*connect.Response[historydv1.HelloResponse], error) {
	return connect.NewResponse(&historydv1.HelloResponse{ProtocolVersion: ProtocolVersion + 1, Epoch: "e"}), nil
}

func TestClientHello(t *testing.T) {
	t.Parallel()

	t.Run("reports the daemon", func(t *testing.T) {
		t.Parallel()
		d := newTestDaemon(t)
		c := newTestClient(t, d.url, nil)
		info, err := c.Hello(t.Context())
		if err != nil {
			t.Fatalf("Hello: %v", err)
		}
		if info.Epoch != testEpoch || info.Uptime < 0 {
			t.Fatalf("Hello = %+v", info)
		}
	})

	t.Run("other protocol", func(t *testing.T) {
		t.Parallel()
		path, h := historydv1connect.NewSystemServiceHandler(otherProtocolSystem{})
		mux := http.NewServeMux()
		mux.Handle(path, h)
		hs := httptest.NewServer(mux)
		t.Cleanup(hs.Close)
		c := newTestClient(t, hs.URL, nil)
		if _, err := c.Hello(t.Context()); !errors.Is(err, state.ErrIncompatible) {
			t.Fatalf("Hello: %v, want ErrIncompatible", err)
		}
		if got := c.Epoch(); got != "" {
			t.Fatalf("Epoch() = %q after an incompatible Hello, want empty", got)
		}
	})

	t.Run("transport cause", func(t *testing.T) {
		t.Parallel()
		hs := httptest.NewServer(http.NotFoundHandler())
		url := hs.URL
		hs.Close()
		c := newTestClient(t, url, nil)
		_, err := c.Hello(t.Context())
		if !errors.Is(err, state.ErrUnavailable) {
			t.Fatalf("Hello: %v, want ErrUnavailable", err)
		}
		for _, want := range []string{"unavailable", "connection refused"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("Hello error %q does not name %q", err, want)
			}
		}
		if strings.Contains(err.Error(), url) {
			t.Errorf("Hello error %q carries the URL", err)
		}
		err = c.Health(t.Context())
		if err == nil || strings.Contains(err.Error(), "refused") {
			t.Fatalf("Health error %v: want an error without transport text", err)
		}
	})

	t.Run("wrong path prefix", func(t *testing.T) {
		t.Parallel()
		// A reverse proxy answers 404 for a path it does not route.
		hs := httptest.NewServer(http.NotFoundHandler())
		t.Cleanup(hs.Close)
		c := newTestClient(t, hs.URL+"/wrong", nil)
		_, err := c.Hello(t.Context())
		if err == nil || !strings.Contains(err.Error(), "unimplemented") {
			t.Fatalf("Hello: %v, want an error naming unimplemented", err)
		}
	})
}
