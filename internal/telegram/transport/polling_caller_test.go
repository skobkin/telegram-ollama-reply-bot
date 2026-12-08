package transport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	tg "github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"

	"telegram-ollama-reply-bot/internal/support/testsocks"
)

const (
	testToken       = "123456789:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	testPollTimeout = 200 * time.Millisecond
	// testWait bounds anything that must happen; it is generous so that a
	// loaded CI runner cannot turn a correct run into a failure.
	testWait = 10 * time.Second
)

func methodURL(base, method string) string {
	return base + "/bot" + testToken + "/" + method
}

func jsonRequest() *ta.RequestData {
	return &ta.RequestData{ContentType: ta.ContentTypeJSON, BodyRaw: []byte(`{}`)}
}

func quietHealth() *PollingHealth {
	return NewPollingHealth(slog.New(slog.DiscardHandler), testPollTimeout)
}

// stallingServer serves handler, which may block on the returned channel; it
// is released before the server closes.
func stallingServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, release <-chan struct{})) *httptest.Server {
	t.Helper()

	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler(w, r, release)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })

	return server
}

// callWithin runs one call and fails the test if it does not return.
func callWithin(ctx context.Context, t *testing.T, caller ta.Caller, url string) (*ta.Response, error) {
	t.Helper()

	type result struct {
		response *ta.Response
		err      error
	}
	done := make(chan result, 1)
	go func() {
		response, err := caller.Call(ctx, url, jsonRequest())
		done <- result{response, err}
	}()

	select {
	case r := <-done:
		return r.response, r.err
	case <-time.After(testWait):
		t.Fatal("the call never returned")

		return nil, nil
	}
}

func TestPollTimesOutWhenResponseHeadersNeverArrive(t *testing.T) {
	server := stallingServer(t, func(_ http.ResponseWriter, _ *http.Request, release <-chan struct{}) {
		<-release
	})
	caller := NewPollingCaller(server.Client(), testPollTimeout, quietHealth())

	_, err := callWithin(context.Background(), t, caller, methodURL(server.URL, "getUpdates"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a deadline error", err)
	}
	// telego stops polling for good on context.Canceled.
	if errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v must not read as cancellation", err)
	}
}

func TestPollTimesOutWhenResponseBodyStalls(t *testing.T) {
	server := stallingServer(t, func(w http.ResponseWriter, _ *http.Request, release <-chan struct{}) {
		_, _ = io.WriteString(w, `{"ok":true,`)
		w.(http.Flusher).Flush()
		<-release
	})
	caller := NewPollingCaller(server.Client(), testPollTimeout, quietHealth())

	_, err := callWithin(context.Background(), t, caller, methodURL(server.URL, "getUpdates"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a deadline error", err)
	}
}

func TestPollTimesOutWhenSocksHandshakeStalls(t *testing.T) {
	proxy := testsocks.New(t)
	proxy.Blackhole()

	transport := &http.Transport{Proxy: http.ProxyURL(proxy.URL())}
	t.Cleanup(transport.CloseIdleConnections)
	caller := NewPollingCaller(&http.Client{Transport: transport}, testPollTimeout, quietHealth())

	_, err := callWithin(context.Background(), t, caller, methodURL("http://telegram.invalid", "getUpdates"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a deadline error", err)
	}

	// The abandoned dial must not linger, or every retry would leak one.
	select {
	case <-proxy.ClientClosed():
	case <-time.After(testWait):
		t.Fatal("the stalled proxy connection was never closed")
	}
}

func TestNonPollingMethodHasNoPollDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(3 * testPollTimeout)
		_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
	}))
	t.Cleanup(server.Close)
	caller := NewPollingCaller(server.Client(), testPollTimeout, quietHealth())

	response, err := callWithin(context.Background(), t, caller, methodURL(server.URL, "sendMessage"))
	if err != nil || !response.Ok {
		t.Fatalf("response = %v, err = %v", response, err)
	}
}

func TestPollKeepsParentCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := stallingServer(t, func(_ http.ResponseWriter, _ *http.Request, release <-chan struct{}) {
		cancel()
		<-release
	})
	health, logs, _ := newTestHealth(testWait)
	caller := NewPollingCaller(server.Client(), testWait, health)

	_, err := callWithin(ctx, t, caller, methodURL(server.URL, "getUpdates"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want cancellation", err)
	}
	expectRecords(t, logs)
}

// updatesStub is a Bot API getUpdates endpoint: its first poll returns one
// update, its second stalls, and the updates "sent" during that stall stay
// queued until a later poll confirms them by offset.
type updatesStub struct {
	mu      sync.Mutex
	offsets []int
}

func (s *updatesStub) handle(w http.ResponseWriter, r *http.Request, release <-chan struct{}) {
	var params struct {
		Offset int `json:"offset"`
	}
	_ = json.NewDecoder(r.Body).Decode(&params)

	s.mu.Lock()
	s.offsets = append(s.offsets, params.Offset)
	call := len(s.offsets)
	s.mu.Unlock()

	switch {
	case call == 1:
		_, _ = io.WriteString(w, `{"ok":true,"result":[{"update_id":9}]}`)
	case call == 2:
		<-release
	case params.Offset <= 10:
		_, _ = io.WriteString(w, `{"ok":true,"result":[{"update_id":10},{"update_id":11},{"update_id":12}]}`)
	default:
		time.Sleep(10 * time.Millisecond)
		_, _ = io.WriteString(w, `{"ok":true,"result":[]}`)
	}
}

func (s *updatesStub) seenOffsets() []int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.offsets)
}

// The whole chain through telego's own polling loop: a stalled poll is
// abandoned and retried with the same offset, so the messages sent while the
// connection was unresponsive arrive exactly once and in order.
func TestStalledPollingResumesAndDeliversMissedUpdates(t *testing.T) {
	stub := &updatesStub{}
	server := stallingServer(t, stub.handle)

	health, logs, _ := newTestHealth(testPollTimeout)
	health.now = time.Now

	api, err := tg.NewBot(testToken,
		tg.WithAPIServer(server.URL),
		tg.WithDiscardLogger(),
		tg.WithAPICaller(NewPollingCaller(server.Client(), testPollTimeout, health)),
	)
	if err != nil {
		t.Fatalf("create bot api: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates, err := api.UpdatesViaLongPolling(ctx, &tg.GetUpdatesParams{Timeout: 1},
		tg.WithLongPollingRetryTimeout(10*time.Millisecond))
	if err != nil {
		t.Fatalf("start polling: %v", err)
	}

	var received []int
	for len(received) < 4 {
		select {
		case update := <-updates:
			received = append(received, update.UpdateID)
		case <-time.After(testWait):
			t.Fatalf("polling did not resume; received %v, offsets %v", received, stub.seenOffsets())
		}
	}
	if want := []int{9, 10, 11, 12}; !slices.Equal(received, want) {
		t.Fatalf("received = %v, want %v", received, want)
	}

	deadline := time.After(testWait)
	for len(stub.seenOffsets()) < 4 {
		select {
		case update := <-updates:
			t.Fatalf("update %d delivered twice", update.UpdateID)
		case <-deadline:
			t.Fatalf("no confirming poll; offsets %v", stub.seenOffsets())
		case <-time.After(5 * time.Millisecond):
		}
	}
	if got, want := stub.seenOffsets()[:4], []int{0, 10, 10, 13}; !slices.Equal(got, want) {
		t.Fatalf("offsets = %v, want %v", got, want)
	}

	cancel()
	for range updates { //nolint:revive // drain until the polling goroutine exits
	}

	expectRecords(t, logs,
		map[string]any{"msg": deadMessage, "reason": "poll_timeout"},
		map[string]any{"msg": recoveredMessage, "backlog_updates": float64(3)},
	)
}
