package httpserver

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// start binds an ephemeral port and runs the server until the test ends.
func start(t *testing.T, s *Server) (base string, stop func() error) {
	t.Helper()

	if err := s.Listen(); err != nil {
		t.Fatalf("Listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()

	stopped := false
	stop = func() error {
		if stopped {
			return nil
		}
		stopped = true
		cancel()

		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("server did not stop")

			return nil
		}
	}
	t.Cleanup(func() { _ = stop() })

	return "http://" + s.Addr(), stop
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()

	resp, err := http.Get(url) //nolint:gosec,noctx // loopback test server
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)

	return resp.StatusCode, string(body)
}

func TestServerServesHealthAndMountedHandler(t *testing.T) {
	health := &Health{}
	s := New("127.0.0.1:0", health, discardLogger())
	s.Mount(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "mounted:"+r.URL.Path) //nolint:gosec // test handler echoing the path as text/plain
	}))
	base, _ := start(t, s)

	if code, body := get(t, base+"/healthz"); code != http.StatusServiceUnavailable || body != "starting" {
		t.Errorf("starting: %d %q", code, body)
	}
	health.SetReady()
	if code, body := get(t, base+"/healthz"); code != http.StatusOK || body != "ok" {
		t.Errorf("ok: %d %q", code, body)
	}
	if code, body := get(t, base+"/status"); code != http.StatusOK || body != "mounted:/status" {
		t.Errorf("mounted: %d %q", code, body)
	}
	if code, body := get(t, base+"/healthz/"); code != http.StatusOK || body != "mounted:/healthz/" {
		t.Errorf("only /healthz itself is reserved: %d %q", code, body)
	}
}

func TestServerWithoutMountServesOnlyHealth(t *testing.T) {
	health := &Health{}
	health.SetReady()
	base, _ := start(t, New("127.0.0.1:0", health, discardLogger()))

	if code, _ := get(t, base+"/healthz"); code != http.StatusOK {
		t.Errorf("healthz status = %d", code)
	}
	if code, _ := get(t, base+"/"); code != http.StatusNotFound {
		t.Errorf("unmounted path status = %d, want 404", code)
	}
}

func TestServerHealthRejectsOtherMethods(t *testing.T) {
	health := &Health{}
	health.SetReady()
	base, _ := start(t, New("127.0.0.1:0", health, discardLogger()))

	resp, err := http.Post(base+"/healthz", "text/plain", strings.NewReader("x")) //nolint:gosec,noctx // loopback test server
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST status = %d, want 405", resp.StatusCode)
	}
}

func TestServerCapsRequestBodies(t *testing.T) {
	s := New("127.0.0.1:0", &Health{}, discardLogger())
	var readErr error
	s.Mount(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, readErr = io.Copy(io.Discard, r.Body)
		var tooLarge *http.MaxBytesError
		if errors.As(readErr, &tooLarge) {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)

			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	base, _ := start(t, s)

	post := func(body io.Reader, length int64) int {
		req, err := http.NewRequest(http.MethodPost, base+"/x", body)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		req.ContentLength = length
		resp, err := http.DefaultClient.Do(req) //nolint:gosec,noctx // loopback test server
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		_ = resp.Body.Close()

		return resp.StatusCode
	}

	if code := post(strings.NewReader(strings.Repeat("a", MaxBodyBytes)), MaxBodyBytes); code != http.StatusNoContent {
		t.Errorf("body at the limit: status %d, want 204", code)
	}
	// Declared too large: refused before the handler runs.
	if code := post(strings.NewReader(strings.Repeat("a", MaxBodyBytes+1)), MaxBodyBytes+1); code != http.StatusRequestEntityTooLarge {
		t.Errorf("declared oversize body: status %d, want 413", code)
	}
	// Undeclared length (chunked): the reader enforces the cap.
	if code := post(io.MultiReader(strings.NewReader(strings.Repeat("a", MaxBodyBytes+1))), -1); code != http.StatusRequestEntityTooLarge {
		t.Errorf("chunked oversize body: status %d, want 413", code)
	}
}

func TestServerLimits(t *testing.T) {
	s := New("127.0.0.1:0", &Health{}, discardLogger())
	hs := s.http

	if hs.ReadHeaderTimeout != 10*time.Second || hs.ReadTimeout != 30*time.Second ||
		hs.WriteTimeout != 60*time.Second || hs.IdleTimeout != 120*time.Second {
		t.Errorf("timeouts = %v/%v/%v/%v", hs.ReadHeaderTimeout, hs.ReadTimeout, hs.WriteTimeout, hs.IdleTimeout)
	}
	if hs.MaxHeaderBytes != 64<<10 {
		t.Errorf("MaxHeaderBytes = %d, want 64 KiB", hs.MaxHeaderBytes)
	}
}

func TestServerStopsGracefullyOnCancel(t *testing.T) {
	s := New("127.0.0.1:0", &Health{}, discardLogger())
	base, stop := start(t, s)
	addr := s.Addr()

	if code, _ := get(t, base+"/healthz"); code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", code)
	}
	began := time.Now()
	if err := stop(); err != nil {
		t.Fatalf("Run returned %v on a clean stop, want nil", err)
	}
	if elapsed := time.Since(began); elapsed > 5*time.Second {
		t.Errorf("shutdown took %v", elapsed)
	}
	if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		_ = conn.Close()
		t.Error("listener still accepts connections after stop")
	}
}

func TestServerShutdownWaitsForInflightRequests(t *testing.T) {
	s := New("127.0.0.1:0", &Health{}, discardLogger())
	entered := make(chan struct{})
	release := make(chan struct{})
	s.Mount(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		_, _ = io.WriteString(w, "done")
	}))
	base, stop := start(t, s)

	result := make(chan string, 1)
	go func() {
		_, body := get(t, base+"/slow")
		result <- body
	}()
	<-entered

	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()

	select {
	case <-stopped:
		t.Fatal("server stopped while a request was in flight")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	if body := <-result; body != "done" {
		t.Errorf("in-flight response = %q", body)
	}
	if err := <-stopped; err != nil {
		t.Errorf("Run returned %v", err)
	}
}

func TestServerListenFailureIsReported(t *testing.T) {
	first := New("127.0.0.1:0", &Health{}, discardLogger())
	if err := first.Listen(); err != nil {
		t.Fatalf("Listen: %v", err)
	}
	t.Cleanup(func() { _ = first.listener.Close() })

	second := New(first.Addr(), &Health{}, discardLogger())
	if err := second.Listen(); err == nil {
		t.Fatal("expected an error for an address already in use")
	}
	if err := New("not-an-address", &Health{}, discardLogger()).Run(context.Background()); err == nil {
		t.Fatal("Run on an unusable address must fail")
	}
}

func TestRunListensWhenNotYetBound(t *testing.T) {
	s := New("127.0.0.1:0", &Health{}, discardLogger())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for s.Addr() == "" {
		if time.Now().After(deadline) {
			t.Fatal("server did not bind")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestMountAfterRunServesTheHandler(t *testing.T) {
	s := New("127.0.0.1:0", &Health{}, discardLogger())
	base, _ := start(t, s)

	if code, _ := get(t, base+"/status"); code != http.StatusNotFound {
		t.Fatalf("before mounting: status %d, want 404", code)
	}

	s.Mount(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "late")
	}))

	if code, body := get(t, base+"/status"); code != http.StatusOK || body != "late" {
		t.Fatalf("after mounting: %d %q", code, body)
	}
	if code, _ := get(t, base+"/healthz"); code != http.StatusServiceUnavailable {
		t.Errorf("healthz status = %d", code)
	}
}

func TestMountWhileServingIsRaceFree(t *testing.T) {
	s := New("127.0.0.1:0", &Health{}, discardLogger())
	base, _ := start(t, s)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 20 {
			get(t, base+"/x")
		}
	}()
	for range 20 {
		s.Mount(http.NotFoundHandler())
	}
	<-done
}

// The listener's own refusals (nothing mounted, body too large) carry the
// same minimal headers as /healthz: nosniff and no-store.
func TestServerOwnRefusalsCarryMinimalHeaders(t *testing.T) {
	s := New("127.0.0.1:0", &Health{}, discardLogger())
	base, _ := start(t, s)

	check := func(name string, req *http.Request, wantStatus int) {
		t.Helper()

		resp, err := http.DefaultClient.Do(req) //nolint:gosec,noctx // loopback test server
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode != wantStatus {
			t.Errorf("%s: status %d, want %d", name, resp.StatusCode, wantStatus)
		}
		if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q, want nosniff", name, got)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", name, got)
		}
	}

	get, err := http.NewRequest(http.MethodGet, base+"/", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	check("unmounted 404", get, http.StatusNotFound)

	s.Mount(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	post, err := http.NewRequest(http.MethodPost, base+"/x", strings.NewReader(strings.Repeat("a", MaxBodyBytes+1)))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	post.ContentLength = MaxBodyBytes + 1
	check("declared oversize 413", post, http.StatusRequestEntityTooLarge)
}
