package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/historyd"
	"telegram-ollama-reply-bot/internal/logging"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/memory"

	"github.com/getsentry/sentry-go"
)

const (
	stateTestToken    = "state-test-token-0123456789abcdef"
	stateTestPassword = "s3cret-url-password" //nolint:gosec // made-up test value
)

var stateTestScope = state.ConversationScope{ChatID: -1001, TopicID: 7}

// stateTestDaemon is a real historyd.Server over httptest. It counts every
// request, can answer with 503 instead and can be restarted.
type stateTestDaemon struct {
	url         string
	requests    atomic.Int64
	unavailable atomic.Int64 // requests still to be answered with 503
	handler     atomic.Pointer[http.Handler]
	stores      *memory.Stores // the running daemon's stores
}

func newStateTestDaemon(t *testing.T) *stateTestDaemon {
	t.Helper()

	d := &stateTestDaemon{}
	d.restart(t)
	server := httptest.NewServer(d)
	t.Cleanup(server.Close)
	d.url = server.URL

	return d
}

// restart replaces the daemon with a new instance: new epoch, empty stores.
func (d *stateTestDaemon) restart(t *testing.T) {
	t.Helper()

	logger := slog.New(slog.DiscardHandler)
	d.stores = memory.New(memory.Config{}, logger)
	service := historyd.NewService(d.stores.Conversations(), d.stores.Images(), historyd.ServiceOptions{
		BuildVersion: "daemon-test-build",
		Logger:       logger,
	})
	server, err := historyd.NewServer(service, historyd.ServerConfig{Token: stateTestToken, Logger: logger})
	if err != nil {
		t.Fatalf("create historyd server: %v", err)
	}
	handler := server.Handler()
	d.handler.Store(&handler)
}

func (d *stateTestDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.requests.Add(1)
	if d.unavailable.Add(-1) >= 0 {
		w.WriteHeader(http.StatusServiceUnavailable)

		return
	}
	(*d.handler.Load()).ServeHTTP(w, r)
}

// stateTestLog collects the log output; onRecord sees each record as written.
type stateTestLog struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	onRecord func([]byte)
}

func (l *stateTestLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.onRecord != nil {
		l.onRecord(p)
	}

	return l.buf.Write(p)
}

func (l *stateTestLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.buf.String()
}

// records returns the logged records with the given message.
func (l *stateTestLog) records(t *testing.T, message string) []map[string]any {
	t.Helper()

	var found []map[string]any
	decoder := json.NewDecoder(strings.NewReader(l.String()))
	for {
		var record map[string]any
		if err := decoder.Decode(&record); errors.Is(err, io.EOF) {
			return found
		} else if err != nil {
			t.Fatalf("decode log: %v", err)
		}
		if record["msg"] == message {
			found = append(found, record)
		}
	}
}

func newStateTestLogs(t *testing.T) (*logging.Manager, *stateTestLog) {
	t.Helper()

	output := &stateTestLog{}
	manager, err := logging.NewManager(logging.Options{Level: "debug", Writer: output})
	if err != nil {
		t.Fatalf("create log manager: %v", err)
	}

	return manager, output
}

func remoteStateConfig(url string) *config.Config {
	return &config.Config{State: config.StateConfig{
		Backend: config.StateBackendRemote,
		Remote:  config.StateRemoteConfig{URL: url, AuthToken: stateTestToken, Timeout: 5 * time.Second},
	}}
}

func quickHelloPolicy() helloPolicy {
	return helloPolicy{attempts: 3, backoff: time.Millisecond}
}

func TestStartupHelloPolicy(t *testing.T) {
	t.Parallel()

	if got, want := startupHelloPolicy(), (helloPolicy{attempts: 5, backoff: time.Second}); got != want {
		t.Fatalf("startupHelloPolicy() = %+v, want %+v", got, want)
	}
}

// appendAndReadTail records one message and reads it back.
func appendAndReadTail(t *testing.T, conversations state.ConversationStore) {
	t.Helper()

	message := state.Message{
		ChatID:    stateTestScope.ChatID,
		TopicID:   stateTestScope.TopicID,
		MessageID: 1,
		Name:      "Alice",
		Text:      "hello",
	}
	if _, err := conversations.AppendMessage(t.Context(), stateTestScope, message); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	requireRetained(t, conversations, "hello")
}

func requireRetained(t *testing.T, conversations state.ConversationStore, text string) {
	t.Helper()

	tail, err := conversations.ReadTail(t.Context(), stateTestScope, state.TailQuery{RecentLimit: 10, SummaryTailLimit: 10})
	if err != nil {
		t.Fatalf("ReadTail: %v", err)
	}
	if len(tail.Messages) != 1 || tail.Messages[0].Text != text {
		t.Fatalf("ReadTail messages = %+v, want one %q", tail.Messages, text)
	}
}

func TestOpenStateStoresMemory(t *testing.T) {
	t.Parallel()

	daemon := newStateTestDaemon(t)
	cfg := remoteStateConfig(daemon.url)
	cfg.State.Backend = config.StateBackendMemory
	logs, _ := newStateTestLogs(t)

	conversations, images, closeStores, err := openStateStores(t.Context(), cfg, logs, quickHelloPolicy())
	if err != nil {
		t.Fatalf("openStateStores: %v", err)
	}
	defer closeStores()

	appendAndReadTail(t, conversations)
	if got := state.RecordBudget(conversations, time.Millisecond); got != time.Millisecond {
		t.Fatalf("the memory backend changed the record budget to %v", got)
	}
	if images == nil {
		t.Fatal("no image store")
	}
	if got := daemon.requests.Load(); got != 0 {
		t.Fatalf("the memory backend sent %d requests", got)
	}
}

func TestOpenStateStoresRemote(t *testing.T) {
	t.Parallel()

	daemon := newStateTestDaemon(t)
	url := strings.Replace(daemon.url, "http://", "http://historyd:"+stateTestPassword+"@", 1)
	cfg := remoteStateConfig(url)
	cfg.State.IgnoredLimitVars = []string{"STATE__MAX_BYTES", "STATE__IMAGE_CACHE_TTL"}
	logs, output := newStateTestLogs(t)

	conversations, images, closeStores, err := openStateStores(t.Context(), cfg, logs, quickHelloPolicy())
	if err != nil {
		t.Fatalf("openStateStores: %v", err)
	}
	defer closeStores()

	appendAndReadTail(t, conversations)
	// Confirmed sends get two of the client's operation budgets and a margin.
	if got, want := state.RecordBudget(conversations, time.Millisecond), 2*cfg.State.Remote.Timeout+time.Second; got != want {
		t.Fatalf("record budget = %v, want %v", got, want)
	}
	// The history is the daemon's, not a local store's.
	requireRetained(t, daemon.stores.Conversations(), "hello")

	meta := &state.ImageMeta{FileUniqueID: "image-1"}
	if err := images.Set(t.Context(), meta, "a cat"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	description, found, err := daemon.stores.Images().Get(t.Context(), meta)
	if err != nil || !found || description != "a cat" {
		t.Fatalf("daemon image = %q, %v, %v", description, found, err)
	}

	warnings := output.records(t, "history limits are ignored with the remote backend, set them on the daemon")
	if len(warnings) != 1 || warnings[0]["level"] != "WARN" {
		t.Fatalf("ignored limit warnings = %v", warnings)
	}
	for _, want := range cfg.State.IgnoredLimitVars {
		if !strings.Contains(output.String(), want) {
			t.Errorf("the warning does not name %s", want)
		}
	}
	connected := output.records(t, "historyd connected")
	if len(connected) != 1 {
		t.Fatalf("connected records = %v, log: %s", connected, output)
	}
	record := connected[0]
	if record["level"] != "INFO" || record["url"] != daemon.url || record["daemon_version"] != "daemon-test-build" {
		t.Fatalf("connected record = %v", record)
	}
	if _, ok := record["daemon_uptime"]; !ok {
		t.Fatalf("connected record has no uptime: %v", record)
	}
	requireNoStateSecrets(t, output.String())
}

func TestOpenStateStoresWrongToken(t *testing.T) {
	t.Parallel()

	daemon := newStateTestDaemon(t)
	cfg := remoteStateConfig(daemon.url)
	cfg.State.Remote.AuthToken = "wrong-token-0123456789abcdef012345"
	logs, output := newStateTestLogs(t)

	conversations, images, _, err := openStateStores(t.Context(), cfg, logs, quickHelloPolicy())
	if !errors.Is(err, state.ErrIncompatible) {
		t.Fatalf("openStateStores: %v, want ErrIncompatible", err)
	}
	if conversations != nil || images != nil {
		t.Fatal("a failed start returned stores")
	}
	if got := daemon.requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
	if failed := output.records(t, "historyd connection failed"); len(failed) != 1 || failed[0]["level"] != "ERROR" {
		t.Fatalf("failure records = %v", failed)
	}
}

func TestOpenStateStoresUnreachable(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.NotFoundHandler())
	address := strings.TrimPrefix(server.URL, "http://")
	server.Close()

	cfg := remoteStateConfig("http://historyd:" + stateTestPassword + "@" + address)
	logs, output := newStateTestLogs(t)

	conversations, _, _, err := openStateStores(t.Context(), cfg, logs, quickHelloPolicy())
	if !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("openStateStores: %v, want ErrUnavailable", err)
	}
	if conversations != nil {
		t.Fatal("a failed start returned stores")
	}
	requireNoStateSecrets(t, err.Error())
	requireNoStateSecrets(t, output.String())

	retries := output.records(t, "historyd hello failed, retrying")
	if len(retries) != 2 {
		t.Fatalf("retries = %d, want 2: %s", len(retries), output)
	}
	// The pause doubles.
	for i, want := range []time.Duration{time.Millisecond, 2 * time.Millisecond} {
		if got := retries[i]["retry_in"]; got != want.String() {
			t.Errorf("retry %d pause = %v, want %v", i+1, got, want)
		}
	}
	failed := output.records(t, "historyd connection failed")
	if len(failed) != 1 || failed[0]["attempts"] != float64(3) {
		t.Fatalf("failure records = %v", failed)
	}
}

func TestOpenStateStoresRetriesUnavailableDaemon(t *testing.T) {
	t.Parallel()

	daemon := newStateTestDaemon(t)
	daemon.unavailable.Store(2)
	logs, _ := newStateTestLogs(t)

	conversations, _, closeStores, err := openStateStores(t.Context(), remoteStateConfig(daemon.url), logs, quickHelloPolicy())
	if err != nil {
		t.Fatalf("openStateStores: %v", err)
	}
	defer closeStores()

	if got := daemon.requests.Load(); got != 3 {
		t.Fatalf("requests = %d, want 3", got)
	}
	appendAndReadTail(t, conversations)
}

func TestOpenStateStoresCanceledDuringBackoff(t *testing.T) {
	t.Parallel()

	daemon := newStateTestDaemon(t)
	daemon.unavailable.Store(100)
	logs, output := newStateTestLogs(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// The retry warning is logged right before the pause.
	output.onRecord = func(record []byte) {
		if bytes.Contains(record, []byte("retrying")) {
			cancel()
		}
	}

	done := make(chan error, 1)
	go func() {
		_, _, _, err := openStateStores(ctx, remoteStateConfig(daemon.url), logs, helloPolicy{attempts: 3, backoff: time.Hour})
		done <- err
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("openStateStores: %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("openStateStores did not return after the cancel")
	}
	if got := daemon.requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
	if failed := output.records(t, "historyd connection failed"); len(failed) != 0 {
		t.Fatalf("a shutdown was logged as a failure: %v", failed)
	}
}

// Not parallel: it binds the global Sentry hub.
func TestOpenStateStoresReportsDaemonRestart(t *testing.T) {
	recorder := &sentryMessageRecorder{}
	client, err := sentry.NewClient(sentry.ClientOptions{
		Dsn:       "https://publickey@sentry.example.com/1",
		Transport: recorder,
	})
	if err != nil {
		t.Fatalf("create sentry client: %v", err)
	}
	hub := sentry.CurrentHub()
	previous := hub.Client()
	hub.BindClient(client)
	t.Cleanup(func() { hub.BindClient(previous) })

	daemon := newStateTestDaemon(t)
	logs, _ := newStateTestLogs(t)
	conversations, _, closeStores, err := openStateStores(t.Context(), remoteStateConfig(daemon.url), logs, quickHelloPolicy())
	if err != nil {
		t.Fatalf("openStateStores: %v", err)
	}
	defer closeStores()
	appendAndReadTail(t, conversations)

	daemon.restart(t)
	tail, err := conversations.ReadTail(t.Context(), stateTestScope, state.TailQuery{RecentLimit: 10, SummaryTailLimit: 10})
	if err != nil || len(tail.Messages) != 0 {
		t.Fatalf("ReadTail after the restart = %+v, %v", tail.Messages, err)
	}

	const want = "historyd restarted: conversation history was reset"
	if got := recorder.count(want); got != 1 {
		t.Fatalf("sentry %q events = %d, want 1", want, got)
	}
}

// sentryMessageRecorder is a sentry.Transport that keeps the event messages.
type sentryMessageRecorder struct {
	mu       sync.Mutex
	messages []string
}

func (r *sentryMessageRecorder) Configure(sentry.ClientOptions)        {}
func (r *sentryMessageRecorder) Flush(time.Duration) bool              { return true }
func (r *sentryMessageRecorder) FlushWithContext(context.Context) bool { return true }
func (r *sentryMessageRecorder) Close()                                {}

func (r *sentryMessageRecorder) SendEvent(event *sentry.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messages = append(r.messages, event.Message)
}

func (r *sentryMessageRecorder) count(message string) int {
	r.mu.Lock()
	defer r.mu.Unlock()

	n := 0
	for _, got := range r.messages {
		if got == message {
			n++
		}
	}

	return n
}

func requireNoStateSecrets(t *testing.T, text string) {
	t.Helper()

	for _, secret := range []string{stateTestToken, stateTestPassword} {
		if strings.Contains(text, secret) {
			t.Errorf("%q leaked into %q", secret, text)
		}
	}
}
