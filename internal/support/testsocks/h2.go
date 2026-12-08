package testsocks

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// PingTimeout replaces the production health check timeouts of a client under
// test.
const PingTimeout = 500 * time.Millisecond

// recoveryLimit bounds each request of RequireRecovery: far above the ping
// timeouts, far below the idle timeout that would also drop a connection.
const recoveryLimit = 10 * time.Second

// H2Client is an HTTP/2 endpoint reached through the proxy, with a client that
// trusts it. The test fails if the endpoint was not spoken to over HTTP/2.
func H2Client(t *testing.T, proxy *Proxy) (*http.Client, string) {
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
	transport.Proxy = http.ProxyURL(proxy.URL())
	t.Cleanup(transport.CloseIdleConnections)

	return &http.Client{Transport: transport}, server.URL
}

// Reroute points a production client at such an endpoint, keeping its own
// transport settings except that a configured ping health check is shortened
// to PingTimeout.
func Reroute(t *testing.T, client *http.Client) (*Proxy, string) {
	t.Helper()

	proxy := New(t)
	trusting, base := H2Client(t, proxy)

	transport := client.Transport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyURL(proxy.URL())
	transport.TLSClientConfig = trusting.Transport.(*http.Transport).TLSClientConfig.Clone()
	// A cloned transport carries an empty HTTP2 config: only a check the
	// client switched on itself is shortened, never one added here.
	if transport.HTTP2 != nil && transport.HTTP2.SendPingTimeout > 0 {
		config := *transport.HTTP2
		config.SendPingTimeout = PingTimeout
		if config.PingTimeout > 0 {
			config.PingTimeout = PingTimeout
		}
		transport.HTTP2 = &config
	}
	t.Cleanup(transport.CloseIdleConnections)
	client.Transport = transport

	return proxy, base
}

// RequireRecovery checks that a request on a blackholed connection fails
// although it has no deadline, and that the next one after the proxy recovers
// dials anew. get performs one request.
func RequireRecovery(t *testing.T, proxy *Proxy, get func(context.Context) error) {
	t.Helper()

	run := func() error {
		done := make(chan error, 1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() { done <- get(ctx) }()

		select {
		case err := <-done:
			return err
		case <-time.After(recoveryLimit):
			t.Fatalf("request still blocked after %s", recoveryLimit)

			return nil
		}
	}

	if err := run(); err != nil {
		t.Fatalf("request before the outage: %v", err)
	}

	proxy.Blackhole()
	if err := run(); err == nil {
		t.Fatal("a request on a blackholed connection must fail")
	}

	proxy.Restore()
	before := proxy.ConnectionCount()
	if err := run(); err != nil {
		t.Fatalf("request after the outage: %v", err)
	}
	if after := proxy.ConnectionCount(); after <= before {
		t.Fatalf("connections = %d -> %d, want a new one", before, after)
	}
}
