package app

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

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

// A dual-stack [::] listener also serves IPv4. The check dials [::1] first;
// with no listener there (or no IPv6 loopback at all) it falls back to
// 127.0.0.1.
func TestCheckHealthFallsBackToIPv4ForIPv6Wildcard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))

	for _, listen := range []string{"[::]:" + port, "[0:0:0:0:0:0:0:0]:" + port} {
		t.Setenv("HTTP__LISTEN_ADDR", listen)

		var out bytes.Buffer
		if err := CheckHealth(context.Background(), "bot", &out); err != nil || out.String() != "ok\n" {
			t.Errorf("%s: stdout %q, err %v; want ok and no error", listen, out.String(), err)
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

func TestFirstAnswer(t *testing.T) {
	type answer struct {
		state   string
		healthy bool
	}
	tests := []struct {
		name       string
		answers    map[string]answer
		want       answer
		wantProbed []string
	}{
		{
			name:       "first non-unreachable answer is final",
			answers:    map[string]answer{"a": {"starting", false}, "b": {"ok", true}},
			want:       answer{"starting", false},
			wantProbed: []string{"a"},
		},
		{
			name:       "healthy first answer is final",
			answers:    map[string]answer{"a": {"ok", true}, "b": {"unknown", false}},
			want:       answer{"ok", true},
			wantProbed: []string{"a"},
		},
		{
			name:       "unreachable moves on to the next",
			answers:    map[string]answer{"a": {healthUnreachable, false}, "b": {"paused", true}},
			want:       answer{"paused", true},
			wantProbed: []string{"a", "b"},
		},
		{
			name:       "all unreachable",
			answers:    map[string]answer{"a": {healthUnreachable, false}, "b": {healthUnreachable, false}},
			want:       answer{healthUnreachable, false},
			wantProbed: []string{"a", "b"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var probed []string
			state, healthy := firstAnswer(context.Background(), []string{"a", "b"}, func(_ context.Context, addr string) (string, bool) {
				probed = append(probed, addr)
				a := tc.answers[addr]

				return a.state, a.healthy
			})
			if got := (answer{state, healthy}); got != tc.want {
				t.Errorf("answer = %+v, want %+v", got, tc.want)
			}
			if !slices.Equal(probed, tc.wantProbed) {
				t.Errorf("probed %v, want %v", probed, tc.wantProbed)
			}
		})
	}
}

func TestFirstAnswerWithoutCandidates(t *testing.T) {
	state, healthy := firstAnswer(context.Background(), nil, func(context.Context, string) (string, bool) {
		t.Fatal("query must not be called")

		return "", false
	})
	if state != healthUnreachable || healthy {
		t.Errorf("got %q, %v; want %q, false", state, healthy, healthUnreachable)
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
