package historyd

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"telegram-ollama-reply-bot/internal/buildinfo"
	"telegram-ollama-reply-bot/internal/config"
	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1/historydv1connect"
	"telegram-ollama-reply-bot/internal/logging"
)

// runTestToken carries the characters %q escapes, so the scrub tests also
// cover the quoted rendering.
const runTestToken = `run-test-token"with\escapes-0123456789abcdef`

func testRunConfig() *config.HistorydConfig {
	return &config.HistorydConfig{
		Historyd: config.HistorydSection{ListenAddr: "127.0.0.1:0", AuthToken: runTestToken},
		State: config.StateLimits{
			MaxBytes:           8 << 20,
			HistoryMaxBytes:    4 << 20,
			HistoryStreamsMax:  16,
			ImageCacheMaxBytes: 1 << 20,
			ImageCacheTTL:      time.Hour,
		},
		Log: config.LoggingConfig{Level: "info"},
	}
}

func testListener(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })

	return l
}

func helloRequest(token string) *connect.Request[historydv1.HelloRequest] {
	req := connect.NewRequest(&historydv1.HelloRequest{})
	req.Header().Set("Authorization", "Bearer "+token)
	req.Header().Set(HeaderProtocol, strconv.Itoa(ProtocolVersion))

	return req
}

// waitHello calls Hello until the server answers; run listens before it
// serves, so the first calls may race the server start.
func waitHello(t *testing.T, client historydv1connect.SystemServiceClient, token string) (*connect.Response[historydv1.HelloResponse], error) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		res, err := client.Hello(ctx, helloRequest(token))
		cancel()
		if err == nil || connect.CodeOf(err) != connect.CodeUnavailable || time.Now().After(deadline) {
			return res, err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRunServesHelloUntilCanceled(t *testing.T) {
	l := testListener(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, testRunConfig(), l) }()

	client := historydv1connect.NewSystemServiceClient(http.DefaultClient, "http://"+l.Addr().String())
	res, err := waitHello(t, client, runTestToken)
	if err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if res.Msg.GetBuildVersion() != buildinfo.Version {
		t.Errorf("build version = %q, want %q", res.Msg.GetBuildVersion(), buildinfo.Version)
	}
	if res.Msg.GetEpoch() == "" {
		t.Error("Hello returned an empty epoch")
	}
	if _, err := client.Hello(context.Background(), helloRequest(strings.Repeat("x", 40))); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("Hello with a wrong token: %v, want Unauthenticated", err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run after cancel = %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not return after cancel")
	}
}

func TestRunLogsTheStartupBanner(t *testing.T) {
	l := testListener(t)
	logs := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runWithLogging(ctx, testRunConfig(), l, logging.Options{Writer: logs}) }()

	client := historydv1connect.NewSystemServiceClient(http.DefaultClient, "http://"+l.Addr().String())
	res, err := waitHello(t, client, runTestToken)
	if err != nil {
		t.Fatalf("Hello: %v", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("runWithLogging: %v", err)
	}

	out := logs.String()
	for _, want := range []string{
		`"msg":"historyd started"`,
		l.Addr().String(),
		`"version":"` + buildinfo.Version + `"`,
		`"epoch":"` + res.Msg.GetEpoch() + `"`,
		`"state_max_bytes":8388608`,
		`"state_history_max_bytes":4194304`,
		`"state_history_streams_max":16`,
		`"state_image_cache_max_bytes":1048576`,
		`"state_image_cache_ttl":"1h0m0s"`,
		`"max_request_bytes":4194304`,
		`"max_response_bytes":16777216`,
		`"request_timeout":"30s"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("logs do not contain %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, "run-test-token") {
		t.Errorf("logs contain the token:\n%s", out)
	}
}

func TestRunRejectsAnInvalidToken(t *testing.T) {
	cfg := testRunConfig()
	cfg.Historyd.AuthToken = "short"

	err := run(context.Background(), cfg, testListener(t))
	if err == nil {
		t.Fatal("run with a short token succeeded")
	}
	if !strings.Contains(err.Error(), "HISTORYD__AUTH_TOKEN") {
		t.Errorf("error %q does not name HISTORYD__AUTH_TOKEN", err)
	}
}

// quotedInner is the %q rendering of s without the surrounding quotes.
func quotedInner(s string) string {
	q := strconv.Quote(s)

	return q[1 : len(q)-1]
}

func assertNoToken(t *testing.T, err error, token string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	trimmed := strings.TrimSpace(token)
	for _, form := range []string{token, quotedInner(token), trimmed, quotedInner(trimmed)} {
		if strings.Contains(err.Error(), form) {
			t.Errorf("error %q contains the token form %q", err, form)
		}
	}
}

func TestRunScrubsTheTokenFromErrors(t *testing.T) {
	// The loader avoids echoing values, so a loader that does is injected:
	// it renders every form the bootstrap registry must cover.
	echoingLoader := func(t *testing.T) {
		t.Helper()
		orig := loadConfig
		loadConfig = func() (*config.HistorydConfig, error) {
			token := envToken()

			return nil, fmt.Errorf("raw %s, quoted %q, trimmed %s, trimmed quoted %q",
				token, token, strings.TrimSpace(token), strings.TrimSpace(token))
		}
		t.Cleanup(func() { loadConfig = orig })
	}

	t.Run("config load failure", func(t *testing.T) {
		echoingLoader(t)
		t.Setenv("HISTORYD__AUTH_TOKEN", runTestToken)

		assertNoToken(t, runFromEnv(context.Background()), runTestToken)
	})

	t.Run("config load failure with a mixed-case variable name", func(t *testing.T) {
		echoingLoader(t)
		t.Setenv("Historyd__Auth_Token", runTestToken)

		assertNoToken(t, runFromEnv(context.Background()), runTestToken)
	})

	t.Run("config load failure with a padded token", func(t *testing.T) {
		echoingLoader(t)
		t.Setenv("HISTORYD__AUTH_TOKEN", "  "+runTestToken+" ")

		assertNoToken(t, runFromEnv(context.Background()), "  "+runTestToken+" ")
	})

	t.Run("real config validation failure", func(t *testing.T) {
		t.Setenv("HISTORYD__LISTEN_ADDR", "127.0.0.1:8080")
		t.Setenv("HISTORYD__AUTH_TOKEN", runTestToken+" tail")

		err := runFromEnv(context.Background())
		assertNoToken(t, err, runTestToken)
		if !strings.Contains(err.Error(), "HISTORYD__AUTH_TOKEN") {
			t.Errorf("error %q does not name HISTORYD__AUTH_TOKEN", err)
		}
	})

	t.Run("failure after load", func(t *testing.T) {
		cfg := testRunConfig()
		// The logging setup quotes the level it rejects.
		cfg.Log.Level = runTestToken
		if _, err := logging.NewManager(logging.Options{Level: cfg.Log.Level}); err == nil || !strings.Contains(err.Error(), quotedInner(runTestToken)) {
			t.Fatalf("precondition: the logging error should quote the token, got %v", err)
		}

		assertNoToken(t, run(context.Background(), cfg, testListener(t)), runTestToken)
	})
}

func TestRunFromEnvFailsOnAnUnusableAddress(t *testing.T) {
	// Take a port, then ask the daemon to listen on it.
	l := testListener(t)
	t.Setenv("HISTORYD__LISTEN_ADDR", l.Addr().String())
	t.Setenv("HISTORYD__AUTH_TOKEN", runTestToken)

	err := runFromEnv(context.Background())
	if err == nil {
		t.Fatal("runFromEnv on a taken port succeeded")
	}
	if !strings.Contains(err.Error(), "listen") {
		t.Errorf("error %q does not report the listen failure", err)
	}
}
