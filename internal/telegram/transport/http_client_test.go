package transport

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

const testPingTimeout = 500 * time.Millisecond

// h2BehindSocks is a Telegram-like HTTP/2 endpoint reached through the proxy.
func h2BehindSocks(t *testing.T, proxy *socksProxy) (*http.Client, string) {
	t.Helper()

	var protocol atomic.Int64
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		protocol.Store(int64(r.ProtoMajor))
		_, _ = io.WriteString(w, `{"ok":true,"result":[]}`)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		if got := protocol.Load(); got != 2 {
			t.Errorf("served HTTP/%d, the test needs HTTP/2", got)
		}
	})

	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyURL(proxy.url())
	t.Cleanup(transport.CloseIdleConnections)

	return &http.Client{Transport: transport}, server.URL
}

// Over HTTP/2 every Bot API call shares one connection. Without the health
// check a blackholed one is never dropped while any call is still waiting on
// it, so neither that call nor later polls ever get through.
func TestBlackholedHTTP2ConnectionIsDroppedAndRedialed(t *testing.T) {
	proxy := newSocksProxy(t)
	client, base := h2BehindSocks(t, proxy)
	withHTTP2HealthCheck(client, testPingTimeout, testPingTimeout, quietHealth())
	caller := NewPollingCaller(client, testWait, quietHealth())
	ctx := context.Background()

	if _, err := callWithin(ctx, t, caller, methodURL(base, "getUpdates")); err != nil {
		t.Fatalf("poll before the outage: %v", err)
	}

	proxy.blackhole()
	// A non-polling call has no deadline of its own: only the health check
	// can release it.
	if _, err := callWithin(ctx, t, caller, methodURL(base, "sendMessage")); err == nil {
		t.Fatal("a call on a blackholed connection must fail")
	}

	proxy.restore()
	before := proxy.connectionCount()
	if _, err := callWithin(ctx, t, caller, methodURL(base, "getUpdates")); err != nil {
		t.Fatalf("poll after the outage: %v", err)
	}
	if after := proxy.connectionCount(); after <= before {
		t.Fatalf("connections = %d -> %d, want a new one", before, after)
	}
}

func TestTelegramHTTPClientEnablesHealthCheck(t *testing.T) {
	transport, ok := NewHTTPClient(quietHealth()).Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport = %T", NewHTTPClient(quietHealth()).Transport)
	}
	if transport.Proxy == nil || !transport.ForceAttemptHTTP2 {
		t.Fatal("the environment proxy policy and HTTP/2 must be kept")
	}
	if transport.HTTP2 == nil || transport.HTTP2.SendPingTimeout <= 0 || transport.HTTP2.PingTimeout <= 0 ||
		transport.HTTP2.CountError == nil {
		t.Fatalf("HTTP2 = %+v, want a ping health check", transport.HTTP2)
	}
}
