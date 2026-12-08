package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/support/testsocks"
	"telegram-ollama-reply-bot/internal/telegram/transport"

	tg "github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"
)

const identityJSON = `{"id":999,"is_bot":true,"first_name":"TestBot","username":"testbot"}`

var identityTestToken = "1:" + strings.Repeat("A", 35)

// callerFunc answers every Bot API call of a test.
type callerFunc func(ctx context.Context) (*ta.Response, error)

func (f callerFunc) Call(ctx context.Context, _ string, _ *ta.RequestData) (*ta.Response, error) {
	return f(ctx)
}

func identityOK() (*ta.Response, error) {
	return &ta.Response{Ok: true, Result: []byte(identityJSON)}, nil
}

func identityRefused(code int) (*ta.Response, error) {
	return &ta.Response{Error: &ta.Error{ErrorCode: code, Description: "refused"}}, nil
}

func identityAPI(t *testing.T, options ...tg.BotOption) *tg.Bot {
	t.Helper()

	api, err := tg.NewBot(identityTestToken, append(options, tg.WithDiscardLogger())...)
	if err != nil {
		t.Fatalf("NewBot: %v", err)
	}

	return api
}

func quickPolicy(resets *atomic.Int32) identityPolicy {
	return identityPolicy{
		attempts: 3,
		timeout:  time.Second,
		backoff:  time.Millisecond,
		reset: func() {
			if resets != nil {
				resets.Add(1)
			}
		},
	}
}

func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestVerifyTelegramIdentityRetries(t *testing.T) {
	t.Parallel()

	lost := func() (*ta.Response, error) {
		return nil, &net.OpError{Op: "read", Err: errors.New("connection lost")}
	}
	tooMany := func() (*ta.Response, error) { return identityRefused(http.StatusTooManyRequests) }
	unauthorized := func() (*ta.Response, error) { return identityRefused(http.StatusUnauthorized) }
	notFound := func() (*ta.Response, error) { return identityRefused(http.StatusNotFound) }

	tests := []struct {
		name    string
		answers []func() (*ta.Response, error)
		calls   int32
		fails   bool
	}{
		{name: "answers at once", answers: []func() (*ta.Response, error){identityOK}, calls: 1},
		{name: "lost connection", answers: []func() (*ta.Response, error){lost, identityOK}, calls: 2},
		{name: "rate limited", answers: []func() (*ta.Response, error){tooMany, identityOK}, calls: 2},
		{name: "gives up", answers: []func() (*ta.Response, error){lost, lost, lost, identityOK}, calls: 3, fails: true},
		{name: "rejected token", answers: []func() (*ta.Response, error){unauthorized, identityOK}, calls: 1, fails: true},
		{name: "unknown token", answers: []func() (*ta.Response, error){notFound, identityOK}, calls: 1, fails: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var calls, resets atomic.Int32
			api := identityAPI(t, tg.WithAPICaller(callerFunc(func(context.Context) (*ta.Response, error) {
				return tc.answers[calls.Add(1)-1]()
			})))

			user, err := verifyTelegramIdentity(context.Background(), api, discardLogger(), quickPolicy(&resets))

			if tc.fails != errors.Is(err, ErrTelegramConnect) {
				t.Fatalf("err = %v, want failure %v", err, tc.fails)
			}
			if !tc.fails && (user == nil || user.Username != "testbot") {
				t.Fatalf("identity = %+v", user)
			}
			if got := calls.Load(); got != tc.calls {
				t.Fatalf("getMe calls = %d, want %d", got, tc.calls)
			}
			if got := resets.Load(); got != tc.calls-1 {
				t.Fatalf("connection resets = %d, want one before each retry (%d)", got, tc.calls-1)
			}
		})
	}
}

// An intercepting proxy may answer JSON that carries no API error at all.
func TestVerifyTelegramIdentityRetriesAnswerWithoutError(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	api := identityAPI(t, tg.WithAPICaller(callerFunc(func(context.Context) (*ta.Response, error) {
		if calls.Add(1) == 1 {
			return &ta.Response{}, nil
		}

		return identityOK()
	})))

	if _, err := verifyTelegramIdentity(context.Background(), api, discardLogger(), quickPolicy(nil)); err != nil {
		t.Fatalf("verifyTelegramIdentity: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("getMe calls = %d, want 2", got)
	}
}

// The rate limit names its own pause, which the policy caps.
func TestVerifyTelegramIdentityWaitsOutRateLimit(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	api := identityAPI(t, tg.WithAPICaller(callerFunc(func(context.Context) (*ta.Response, error) {
		if calls.Add(1) == 1 {
			return &ta.Response{Error: &ta.Error{
				ErrorCode:  http.StatusTooManyRequests,
				Parameters: &ta.ResponseParameters{RetryAfter: 30},
			}}, nil
		}

		return identityOK()
	})))
	logs := &bytes.Buffer{}
	policy := quickPolicy(nil)
	policy.maxWait = 20 * time.Millisecond

	if _, err := verifyTelegramIdentity(context.Background(), api, slog.New(slog.NewTextHandler(logs, nil)), policy); err != nil {
		t.Fatalf("verifyTelegramIdentity: %v", err)
	}
	if !strings.Contains(logs.String(), "retry_in=20ms") {
		t.Fatalf("the pause must follow retry_after up to the cap: %q", logs.String())
	}
}

// Telegram's gateway errors come without an API error body.
func TestVerifyTelegramIdentityRetriesServerErrors(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)

			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":`+identityJSON+`}`)
	}))
	t.Cleanup(server.Close)

	api := identityAPI(t, tg.WithAPIServer(server.URL), tg.WithHTTPClient(server.Client()))

	if _, err := verifyTelegramIdentity(context.Background(), api, discardLogger(), quickPolicy(nil)); err != nil {
		t.Fatalf("verifyTelegramIdentity: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("getMe calls = %d, want 2", got)
	}
}

// A shutdown signal must not be held up by the retry schedule.
func TestVerifyTelegramIdentityStopsOnShutdown(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int32
	api := identityAPI(t, tg.WithAPICaller(callerFunc(func(context.Context) (*ta.Response, error) {
		calls.Add(1)
		time.AfterFunc(20*time.Millisecond, cancel)

		return nil, &net.OpError{Op: "read", Err: errors.New("connection lost")}
	})))
	policy := quickPolicy(nil)
	policy.backoff = time.Minute

	done := make(chan error, 1)
	go func() {
		_, err := verifyTelegramIdentity(ctx, api, discardLogger(), policy)
		done <- err
	}()

	select {
	case err := <-done:
		if !errors.Is(err, ErrTelegramConnect) || !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want a cancelled connection check", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the cancelled check is still waiting to retry")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("getMe calls = %d, want 1", got)
	}
}

// socksIdentityAPI is a Bot API behind a SOCKS5 proxy, reached with the
// production Telegram client and caller.
func socksIdentityAPI(t *testing.T) (*tg.Bot, *testsocks.Proxy, *http.Client) {
	t.Helper()

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("served %s, the test needs HTTP/2", r.Proto)
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":`+identityJSON+`}`)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)

	proxy := testsocks.New(t)
	health := transport.NewPollingHealth(discardLogger(), time.Minute)
	client := transport.NewHTTPClient(health)
	tr := client.Transport.(*http.Transport)
	tr.Proxy = http.ProxyURL(proxy.URL())
	tr.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	t.Cleanup(tr.CloseIdleConnections)

	api := identityAPI(t, tg.WithAPIServer(server.URL),
		tg.WithAPICaller(transport.NewPollingCaller(client, time.Minute, health)))

	return api, proxy, client
}

// The pooled connection silently stops forwarding: the retry has to leave it.
func TestVerifyTelegramIdentityLeavesDeadConnection(t *testing.T) {
	t.Parallel()

	api, proxy, client := socksIdentityAPI(t)
	policy := identityPolicy{attempts: 2, timeout: time.Second, backoff: 100 * time.Millisecond, reset: client.CloseIdleConnections}

	if _, err := verifyTelegramIdentity(context.Background(), api, discardLogger(), policy); err != nil {
		t.Fatalf("check before the outage: %v", err)
	}
	proxy.Blackhole()
	proxy.Restore()

	if _, err := verifyTelegramIdentity(context.Background(), api, discardLogger(), policy); err != nil {
		t.Fatalf("check after the connection died: %v", err)
	}
	if got := proxy.ConnectionCount(); got != 2 {
		t.Fatalf("proxy connections = %d, want 2", got)
	}
}

// A SOCKS5 handshake has no deadline of its own.
func TestVerifyTelegramIdentityAbandonsHungHandshake(t *testing.T) {
	t.Parallel()

	api, proxy, client := socksIdentityAPI(t)
	proxy.Blackhole()
	policy := identityPolicy{attempts: 2, timeout: time.Second, backoff: 100 * time.Millisecond, reset: func() {
		proxy.Restore()
		client.CloseIdleConnections()
	}}

	done := make(chan error, 1)
	go func() {
		_, err := verifyTelegramIdentity(context.Background(), api, discardLogger(), policy)
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("verifyTelegramIdentity: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the check is stuck in the handshake")
	}
}
