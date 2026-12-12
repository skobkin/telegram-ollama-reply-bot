package historyd

import (
	"context"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	"telegram-ollama-reply-bot/internal/config"
	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
)

func TestNewServerRejectsBadConfig(t *testing.T) {
	svc := NewService(spyConversations{&spyRecorder{}}, spyImages{&spyRecorder{}}, ServiceOptions{Logger: discardLogger()})
	if _, err := NewServer(nil, ServerConfig{Token: testToken}); err == nil {
		t.Error("NewServer(nil service) succeeded")
	}
	if _, err := NewServer(svc, ServerConfig{}); err == nil {
		t.Error("NewServer(empty token) succeeded")
	}
	for _, token := range []string{"short", testToken[:config.MinTokenLength-1], testToken + " x", testToken + "é"} {
		if _, err := NewServer(svc, ServerConfig{Token: token}); err == nil {
			t.Errorf("NewServer accepted a token the config refuses (%d bytes)", len(token))
		}
	}
	if _, err := NewServer(svc, ServerConfig{Token: testToken}); err != nil {
		t.Errorf("NewServer with a nil logger: %v", err)
	}
}

// TestHTTPServerTimeoutSettings pins the http.Server timeouts that cut slow
// headers and bodies; a test that waits them out would take a minute.
func TestHTTPServerTimeoutSettings(t *testing.T) {
	hs := newTestServer(t, spyConversations{&spyRecorder{}}, spyImages{&spyRecorder{}}, nil).newHTTPServer()
	for _, tc := range []struct {
		name      string
		got, want time.Duration
	}{
		{"ReadHeaderTimeout", hs.ReadHeaderTimeout, 10 * time.Second},
		{"ReadTimeout", hs.ReadTimeout, 30 * time.Second},
		{"WriteTimeout", hs.WriteTimeout, 60 * time.Second},
		{"IdleTimeout", hs.IdleTimeout, 120 * time.Second},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	if hs.MaxHeaderBytes != 64<<10 {
		t.Errorf("MaxHeaderBytes = %d, want %d", hs.MaxHeaderBytes, 64<<10)
	}
	if hs.Protocols == nil || !hs.Protocols.HTTP1() || !hs.Protocols.UnencryptedHTTP2() || hs.Protocols.HTTP2() {
		t.Errorf("Protocols = %v, want HTTP/1.1 and h2c only", hs.Protocols)
	}
	if hs.TLSConfig != nil {
		t.Error("TLSConfig is set")
	}
}

// startServer runs srv.Serve on a loopback listener and returns its URL and
// a stop function that cancels the context and returns Serve's error.
func startServer(t *testing.T, srv *Server) (string, func() error) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, l) }()
	var once sync.Once
	var serveErr error
	stop := func() error {
		once.Do(func() {
			cancel()
			select {
			case serveErr = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("Serve did not return after the context was canceled")
			}
		})

		return serveErr
	}
	t.Cleanup(func() { _ = stop() })

	return "http://" + l.Addr().String(), stop
}

// protoRecorder records the protocol of each response.
type protoRecorder struct {
	base  http.RoundTripper
	mu    sync.Mutex
	proto []int
}

func (r *protoRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := r.base.RoundTrip(req)
	if err == nil {
		r.mu.Lock()
		r.proto = append(r.proto, res.ProtoMajor)
		r.mu.Unlock()
	}

	return res, err
}

func TestH2CAndHTTP11(t *testing.T) {
	url, _ := startServer(t, newTestServer(t, spyConversations{&spyRecorder{}}, spyImages{&spyRecorder{}}, nil))
	for _, tc := range []struct {
		name  string
		set   func(*http.Protocols)
		major int
	}{
		{"HTTP/1.1", func(p *http.Protocols) { p.SetHTTP1(true) }, 1},
		{"h2c", func(p *http.Protocols) { p.SetUnencryptedHTTP2(true) }, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var p http.Protocols
			tc.set(&p)
			tr := &http.Transport{Protocols: &p}
			defer tr.CloseIdleConnections()
			rt := &protoRecorder{base: tr}
			c := clientsFor(&http.Client{Transport: rt}, url)
			res, err := c.system.Hello(t.Context(), gated(connect.NewRequest(&historydv1.HelloRequest{})))
			if err != nil {
				t.Fatal(err)
			}
			if res.Msg.GetEpoch() != testEpoch {
				t.Errorf("epoch = %q", res.Msg.GetEpoch())
			}
			rt.mu.Lock()
			defer rt.mu.Unlock()
			if len(rt.proto) != 1 || rt.proto[0] != tc.major {
				t.Errorf("response protocols = %v, want HTTP/%d", rt.proto, tc.major)
			}
		})
	}
}

func TestShutdownOnContextDone(t *testing.T) {
	url, stop := startServer(t, newTestServer(t, spyConversations{&spyRecorder{}}, spyImages{&spyRecorder{}}, nil))
	c := clientsFor(http.DefaultClient, url)
	if _, err := c.system.Hello(t.Context(), gated(connect.NewRequest(&historydv1.HelloRequest{}))); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := stop(); err != nil {
		t.Errorf("Serve = %v, want nil on a graceful stop", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("shutdown took %v", d)
	}
	if _, err := c.system.Hello(t.Context(), gated(connect.NewRequest(&historydv1.HelloRequest{}))); err == nil {
		t.Error("server still answers after shutdown")
	}
}
