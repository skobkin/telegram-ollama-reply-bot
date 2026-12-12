package app

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

func TestLoopbackAddr(t *testing.T) {
	tests := []struct {
		listen string
		want   string
	}{
		{":8080", "127.0.0.1:8080"},
		{"0.0.0.0:8080", "127.0.0.1:8080"},
		{"[::]:8080", "[::1]:8080"},
		{"127.0.0.1:9000", "127.0.0.1:9000"},
		{"[::1]:9000", "[::1]:9000"},
		{"localhost:8080", "localhost:8080"},
		{"10.0.0.5:8080", "10.0.0.5:8080"},
		{"bot.internal:80", "bot.internal:80"},
	}
	for _, tc := range tests {
		t.Run(tc.listen, func(t *testing.T) {
			got, err := loopbackAddr(tc.listen)
			if err != nil {
				t.Fatalf("loopbackAddr: %v", err)
			}
			if got != tc.want {
				t.Fatalf("loopbackAddr(%q) = %q, want %q", tc.listen, got, tc.want)
			}
		})
	}

	if _, err := loopbackAddr("8080"); err == nil {
		t.Error("expected an error for an address without a port separator")
	}
}

func healthServer(t *testing.T, status int, body string) string {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" || r.Method != http.MethodGet {
			http.NotFound(w, r)

			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	return strings.TrimPrefix(srv.URL, "http://")
}

func TestCheckHealth(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		body      string
		wantOut   string
		wantError bool
	}{
		{"ok", 200, "ok", "ok\n", false},
		{"paused", 200, "paused", "paused\n", false},
		{"starting", 503, "starting", "starting\n", true},
		{"ok word with a failing status", 503, "ok", "unknown\n", true},
		{"unknown word", 200, "weird", "weird\n", true},
		{"not a state word", 200, "<html>nope</html>", "unknown\n", true},
		{"empty body", 200, "", "unknown\n", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HTTP__LISTEN_ADDR", healthServer(t, tc.status, tc.body))

			var out bytes.Buffer
			err := CheckHealth(context.Background(), "bot", &out)

			if out.String() != tc.wantOut {
				t.Errorf("stdout = %q, want %q", out.String(), tc.wantOut)
			}
			if (err != nil) != tc.wantError {
				t.Fatalf("err = %v, want error: %v", err, tc.wantError)
			}
			if err != nil && !errors.Is(err, ErrUnhealthy) {
				t.Errorf("err = %v, want ErrUnhealthy", err)
			}
		})
	}
}

func TestCheckHealthDialsLoopbackForWildcardAddress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))

	for _, listen := range []string{":" + port, "0.0.0.0:" + port} {
		t.Setenv("HTTP__LISTEN_ADDR", listen)

		var out bytes.Buffer
		if err := CheckHealth(context.Background(), "bot", &out); err != nil {
			t.Errorf("%s: %v (stdout %q)", listen, err, out.String())
		}
	}
}

func TestCheckHealthUnreachable(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close() // nothing listens there any more
	t.Setenv("HTTP__LISTEN_ADDR", addr)

	var out bytes.Buffer
	err = CheckHealth(context.Background(), "bot", &out)

	if !errors.Is(err, ErrUnhealthy) {
		t.Fatalf("err = %v, want ErrUnhealthy", err)
	}
	if out.String() != "unreachable\n" {
		t.Errorf("stdout = %q, want unreachable", out.String())
	}
}

func TestCheckHealthNoListener(t *testing.T) {
	t.Setenv("HTTP__LISTEN_ADDR", "")

	var out bytes.Buffer
	err := CheckHealth(context.Background(), "bot", &out)

	if !errors.Is(err, ErrUnhealthy) {
		t.Fatalf("err = %v, want ErrUnhealthy", err)
	}
	if out.String() != "no listener configured\n" {
		t.Errorf("stdout = %q", out.String())
	}
}

func TestCheckHealthDoesNotNeedTheRestOfTheConfig(t *testing.T) {
	// No Telegram token and a broken unrelated value: the health check
	// reads the HTTP section only.
	t.Setenv("SYSTEMONE__MAX_RESPONSE_BYTES", "0")
	t.Setenv("HTTP__LISTEN_ADDR", healthServer(t, 200, "ok"))

	if err := CheckHealth(context.Background(), "bot", &bytes.Buffer{}); err != nil {
		t.Fatalf("CheckHealth: %v", err)
	}
}

func TestCheckHealthBadAddressIsNotUnhealthy(t *testing.T) {
	t.Setenv("HTTP__LISTEN_ADDR", "8080")

	var out bytes.Buffer
	err := CheckHealth(context.Background(), "bot", &out)

	if err == nil || errors.Is(err, ErrUnhealthy) {
		t.Fatalf("err = %v, want a configuration error", err)
	}
}

func TestCheckHealthRejectsUnknownTarget(t *testing.T) {
	if err := CheckHealth(context.Background(), "historyd", &bytes.Buffer{}); err == nil {
		t.Fatal("expected an error for an unknown target")
	}
}

func TestCheckHealthHonorsCanceledContext(t *testing.T) {
	t.Setenv("HTTP__LISTEN_ADDR", healthServer(t, 200, "ok"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var out bytes.Buffer
	err := CheckHealth(ctx, "bot", &out)

	if !errors.Is(err, ErrUnhealthy) || out.String() != "unreachable\n" {
		t.Fatalf("err = %v, stdout = %q", err, out.String())
	}
}

func TestCheckHealthDoesNotFollowRedirects(t *testing.T) {
	target := healthServer(t, 200, "ok")
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://"+target+"/healthz", http.StatusFound)
	}))
	defer redirector.Close()
	t.Setenv("HTTP__LISTEN_ADDR", strings.TrimPrefix(redirector.URL, "http://"))

	var out bytes.Buffer
	err := CheckHealth(context.Background(), "bot", &out)

	if !errors.Is(err, ErrUnhealthy) {
		t.Fatalf("err = %v, want ErrUnhealthy: a redirect is not a healthy answer", err)
	}
}

func TestPausedWhileUnavailable(t *testing.T) {
	if pausedWhileUnavailable(state.AlwaysAvailable())() {
		t.Fatal("the memory backend reports paused")
	}

	cell := state.NewAvailabilityCell(state.AvailabilityStatus{State: state.Unavailable})
	paused := pausedWhileUnavailable(cell)
	for _, tc := range []struct {
		state state.Availability
		want  bool
	}{
		{state.Unavailable, true},
		{state.Available, false},
		{state.Incompatible, true},
	} {
		cell.Set(state.AvailabilityStatus{State: tc.state})
		if got := paused(); got != tc.want {
			t.Errorf("%v: paused = %v, want %v", tc.state, got, tc.want)
		}
	}
}
