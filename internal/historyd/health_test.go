package historyd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"telegram-ollama-reply-bot/internal/config"
	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1/historydv1connect"
	"telegram-ollama-reply-bot/internal/state/memory"
)

// withHealthConfig makes loadConfig return a daemon configuration with the
// given listen address and token.
func withHealthConfig(t *testing.T, listen, token string) {
	t.Helper()
	orig := loadConfig
	loadConfig = func() (*config.HistorydConfig, error) {
		cfg := testRunConfig()
		cfg.Historyd.ListenAddr = listen
		cfg.Historyd.AuthToken = token

		return cfg, nil
	}
	t.Cleanup(func() { loadConfig = orig })
}

// serveDaemon serves a real historyd server and returns its address.
func serveDaemon(t *testing.T) string {
	t.Helper()
	stores := memory.New(memory.Config{}, discardLogger())
	_, hs := serveServer(t, newTestServer(t, stores.Conversations(), stores.Images(), nil))

	return strings.TrimPrefix(hs.URL, "http://")
}

func checkHealthOutput(t *testing.T) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := checkHealthFromEnv(context.Background(), &out)

	return out.String(), err
}

func TestCheckHealthOK(t *testing.T) {
	addr := serveDaemon(t)
	_, port, _ := net.SplitHostPort(addr)

	// The listen address as configured, and a wildcard host dialed over
	// loopback.
	for _, listen := range []string{addr, ":" + port, "0.0.0.0:" + port} {
		withHealthConfig(t, listen, testToken)

		out, err := checkHealthOutput(t)
		if err != nil || out != "ok\n" {
			t.Errorf("%s: stdout %q, err %v; want ok and no error", listen, out, err)
		}
	}
}

// A dual-stack [::] listener also serves IPv4. The check dials [::1] first;
// with no listener there (or no IPv6 loopback at all) it falls back to
// 127.0.0.1.
func TestCheckHealthFallsBackToIPv4ForIPv6Wildcard(t *testing.T) {
	_, port, _ := net.SplitHostPort(serveDaemon(t))

	for _, listen := range []string{"[::]:" + port, "[0:0:0:0:0:0:0:0]:" + port} {
		withHealthConfig(t, listen, testToken)

		out, err := checkHealthOutput(t)
		if err != nil || out != "ok\n" {
			t.Errorf("%s: stdout %q, err %v; want ok and no error", listen, out, err)
		}
	}
}

func TestCheckHealthRejectedToken(t *testing.T) {
	withHealthConfig(t, serveDaemon(t), testToken+"-other")

	out, err := checkHealthOutput(t)
	if out != "rejected\n" || !errors.Is(err, ErrUnhealthy) {
		t.Errorf("stdout %q, err %v; want rejected and ErrUnhealthy", out, err)
	}
}

func TestCheckHealthUnreachable(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	withHealthConfig(t, addr, testToken)

	out, err := checkHealthOutput(t)
	if out != "unreachable\n" || !errors.Is(err, ErrUnhealthy) {
		t.Errorf("stdout %q, err %v; want unreachable and ErrUnhealthy", out, err)
	}
}

// otherProtocolSystem (client_call_test.go) answers Hello with a protocol
// version this build does not speak.
func TestCheckHealthIncompatibleProtocol(t *testing.T) {
	path, handler := historydv1connect.NewSystemServiceHandler(otherProtocolSystem{})
	mux := http.NewServeMux()
	mux.Handle(path, handler)
	hs := httptest.NewServer(mux)
	t.Cleanup(hs.Close)
	withHealthConfig(t, strings.TrimPrefix(hs.URL, "http://"), testToken)

	out, err := checkHealthOutput(t)
	if out != "incompatible\n" || !errors.Is(err, ErrUnhealthy) {
		t.Errorf("stdout %q, err %v; want incompatible and ErrUnhealthy", out, err)
	}
}

func TestCheckHealthConfigErrorIsScrubbed(t *testing.T) {
	t.Setenv(authTokenEnv, runTestToken)
	orig := loadConfig
	loadConfig = func() (*config.HistorydConfig, error) {
		return nil, fmt.Errorf("config: HISTORYD__LISTEN_ADDR is required, near %q", runTestToken)
	}
	t.Cleanup(func() { loadConfig = orig })

	out, err := checkHealthOutput(t)
	if err == nil || errors.Is(err, ErrUnhealthy) {
		t.Fatalf("err = %v, want a configuration failure", err)
	}
	if out != "" {
		t.Errorf("stdout = %q, want nothing before the configuration loads", out)
	}
	if msg := err.Error(); strings.Contains(msg, runTestToken) || strings.Contains(msg, `escapes-0123456789abcdef`) || !strings.Contains(msg, "HISTORYD__LISTEN_ADDR") {
		t.Errorf("error %q must name the variable and not carry the token", msg)
	}
}

func TestHealthWord(t *testing.T) {
	tests := []struct {
		err  error
		want string
	}{
		{errRemoteUnauthenticated, healthRejected},
		{errRemoteProtocol, healthIncompatible},
		{errHelloProtocol, healthIncompatible},
		{errRemoteUnavailable, healthUnreachable},
		{errRemoteInternal, healthError},
		{context.DeadlineExceeded, healthUnreachable},
		{context.Canceled, healthUnreachable},
		{errRemoteEpochChanged, healthError},
		{errors.New("other"), healthError},
	}
	for _, tc := range tests {
		if got := healthWord(fmt.Errorf("wrapped: %w", tc.err)); got != tc.want {
			t.Errorf("healthWord(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestFirstAnswer(t *testing.T) {
	probeFrom := func(words map[string]string, errs map[string]error, probed *[]string) func(context.Context, string) (string, error) {
		return func(_ context.Context, addr string) (string, error) {
			*probed = append(*probed, addr)

			return words[addr], errs[addr]
		}
	}
	boom := errors.New("boom")
	tests := []struct {
		name       string
		words      map[string]string
		errs       map[string]error
		want       string
		wantErr    error
		wantProbed []string
	}{
		{
			name:       "first non-unreachable answer is final",
			words:      map[string]string{"a": healthRejected, "b": HealthOK},
			want:       healthRejected,
			wantProbed: []string{"a"},
		},
		{
			name:       "ok from the first is final",
			words:      map[string]string{"a": HealthOK, "b": healthRejected},
			want:       HealthOK,
			wantProbed: []string{"a"},
		},
		{
			name:       "unreachable moves on to the next",
			words:      map[string]string{"a": healthUnreachable, "b": healthRejected},
			want:       healthRejected,
			wantProbed: []string{"a", "b"},
		},
		{
			name:       "all unreachable",
			words:      map[string]string{"a": healthUnreachable, "b": healthUnreachable},
			want:       healthUnreachable,
			wantProbed: []string{"a", "b"},
		},
		{
			name:       "probe error is returned at once",
			words:      map[string]string{"a": healthUnreachable, "b": HealthOK},
			errs:       map[string]error{"a": boom},
			wantErr:    boom,
			wantProbed: []string{"a"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var probed []string
			got, err := firstAnswer(context.Background(), []string{"a", "b"}, probeFrom(tc.words, tc.errs, &probed))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("word = %q, want %q", got, tc.want)
			}
			if !slices.Equal(probed, tc.wantProbed) {
				t.Errorf("probed %v, want %v", probed, tc.wantProbed)
			}
		})
	}
}

func TestFirstAnswerWithoutCandidates(t *testing.T) {
	got, err := firstAnswer(context.Background(), nil, func(context.Context, string) (string, error) {
		t.Fatal("probe must not be called")

		return "", nil
	})
	if err != nil || got != healthUnreachable {
		t.Errorf("got %q, %v; want %q, nil", got, err, healthUnreachable)
	}
}

func TestCheckHealthStalledDaemon(t *testing.T) {
	// A listener that accepts but never answers, like a stopped daemon.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var conns []net.Conn
		defer func() {
			for _, c := range conns {
				_ = c.Close()
			}
		}()
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			conns = append(conns, conn)
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		<-done
	})
	orig := healthTimeout
	healthTimeout = 200 * time.Millisecond
	t.Cleanup(func() { healthTimeout = orig })
	withHealthConfig(t, l.Addr().String(), testToken)

	start := time.Now()
	out, err := checkHealthOutput(t)
	if out != "unreachable\n" || !errors.Is(err, ErrUnhealthy) {
		t.Errorf("stdout %q, err %v; want unreachable and ErrUnhealthy", out, err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("check took %v, want it bounded by the health timeout", elapsed)
	}
}

// failingHealthSystem answers Hello like the daemon and fails Health with an
// internal error.
type failingHealthSystem struct {
	historydv1connect.UnimplementedSystemServiceHandler
}

func (failingHealthSystem) Hello(context.Context, *connect.Request[historydv1.HelloRequest]) (*connect.Response[historydv1.HelloResponse], error) {
	return connect.NewResponse(&historydv1.HelloResponse{ProtocolVersion: ProtocolVersion, Epoch: testEpoch}), nil
}

func (failingHealthSystem) Health(context.Context, *connect.Request[historydv1.HealthRequest]) (*connect.Response[historydv1.HealthResponse], error) {
	return nil, ToConnectError(errors.New("boom"))
}

func TestCheckHealthFailedHealthAfterHello(t *testing.T) {
	path, handler := historydv1connect.NewSystemServiceHandler(failingHealthSystem{})
	mux := http.NewServeMux()
	mux.Handle(path, handler)
	hs := httptest.NewServer(mux)
	t.Cleanup(hs.Close)
	withHealthConfig(t, strings.TrimPrefix(hs.URL, "http://"), testToken)

	out, err := checkHealthOutput(t)
	if out != "error\n" || !errors.Is(err, ErrUnhealthy) {
		t.Errorf("stdout %q, err %v; want error and ErrUnhealthy", out, err)
	}
}
