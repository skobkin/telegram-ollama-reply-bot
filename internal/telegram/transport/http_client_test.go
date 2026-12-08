package transport

import (
	"context"
	"net/http"
	"testing"

	"telegram-ollama-reply-bot/internal/support/testsocks"
)

const testPingTimeout = testsocks.PingTimeout

// Over HTTP/2 every Bot API call shares one connection. Without the health
// check a blackholed one is never dropped while any call is still waiting on
// it, so neither that call nor later polls ever get through.
func TestBlackholedHTTP2ConnectionIsDroppedAndRedialed(t *testing.T) {
	proxy := testsocks.New(t)
	client, base := testsocks.H2Client(t, proxy)
	withHTTP2HealthCheck(client, testPingTimeout, testPingTimeout, quietHealth().http2Error)
	caller := NewPollingCaller(client, testWait, quietHealth())
	ctx := context.Background()

	if _, err := callWithin(ctx, t, caller, methodURL(base, "getUpdates")); err != nil {
		t.Fatalf("poll before the outage: %v", err)
	}

	proxy.Blackhole()
	// A non-polling call has no deadline of its own: only the health check
	// can release it.
	if _, err := callWithin(ctx, t, caller, methodURL(base, "sendMessage")); err == nil {
		t.Fatal("a call on a blackholed connection must fail")
	}

	proxy.Restore()
	before := proxy.ConnectionCount()
	if _, err := callWithin(ctx, t, caller, methodURL(base, "getUpdates")); err != nil {
		t.Fatalf("poll after the outage: %v", err)
	}
	if after := proxy.ConnectionCount(); after <= before {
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
