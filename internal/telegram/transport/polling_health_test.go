package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/support/testsocks"
)

// logRecorder collects what an operator would see at the default INFO level.
type logRecorder struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (r *logRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.buffer.Write(p)
}

func (r *logRecorder) text() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.buffer.String()
}

func (r *logRecorder) records(t *testing.T) []map[string]any {
	t.Helper()

	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(r.text()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		records = append(records, record)
	}

	return records
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newTestHealth(timeout time.Duration) (*PollingHealth, *logRecorder, *testClock) {
	logs := &logRecorder{}
	health := NewPollingHealth(slog.New(slog.NewJSONHandler(logs, nil)), timeout)
	clock := &testClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	health.now = clock.Now

	return health, logs, clock
}

func expectRecords(t *testing.T, logs *logRecorder, want ...map[string]any) {
	t.Helper()

	records := logs.records(t)
	if len(records) != len(want) {
		t.Fatalf("got %d log lines, want %d:\n%s", len(records), len(want), logs.text())
	}
	for i, fields := range want {
		for key, value := range fields {
			if records[i][key] != value {
				t.Errorf("line %d: %s = %v, want %v\n%s", i, key, records[i][key], value, logs.text())
			}
		}
	}
}

const (
	deadMessage      = "telegram connection is dead, reconnecting"
	failingMessage   = "telegram polling is failing, retrying"
	stalledMessage   = "telegram polling is stalled"
	recoveredMessage = "telegram polling recovered"
)

func TestHealthyIdlePollingLogsNothing(t *testing.T) {
	health, logs, clock := newTestHealth(30 * time.Second)

	for range 5 {
		health.pollStarted()
		clock.advance(8 * time.Second)
		health.pollSucceeded(0)
		health.checkStalled()
	}

	expectRecords(t, logs)
}

func TestOutageIsReportedOnceAndRecoveryOnce(t *testing.T) {
	health, logs, clock := newTestHealth(30 * time.Second)
	health.pollStarted()
	health.pollSucceeded(0)

	for range 3 {
		health.pollStarted()
		clock.advance(30 * time.Second)
		health.pollFailed(reasonPollTimeout, 0)
		clock.advance(8 * time.Second)
	}
	health.pollStarted()
	health.pollSucceeded(3)
	health.pollStarted()
	health.pollSucceeded(0)

	expectRecords(t, logs,
		map[string]any{"level": "WARN", "msg": deadMessage, "reason": "poll_timeout"},
		map[string]any{
			"level": "INFO", "msg": recoveredMessage,
			"outage_duration":      float64(114 * time.Second),
			"consecutive_failures": float64(3),
			"backlog_updates":      float64(3),
		},
	)
}

func TestAPIErrorIsNotReportedAsDeadConnection(t *testing.T) {
	health, logs, _ := newTestHealth(30 * time.Second)

	health.pollStarted()
	health.pollFailed(reasonAPIError, http.StatusConflict)

	expectRecords(t, logs, map[string]any{
		"level": "WARN", "msg": failingMessage, "reason": "api_error", "error_code": float64(409),
	})
}

func TestLostConnectionAndTheFailedPollAreOneOutage(t *testing.T) {
	health, logs, _ := newTestHealth(30 * time.Second)

	health.pollStarted()
	health.http2Error(lostPingErrorType)
	health.pollFailed(reasonTransportError, 0)

	expectRecords(t, logs, map[string]any{"msg": deadMessage, "reason": "http2_ping_timeout"})
}

func TestPollOutlivingItsDeadlineIsReported(t *testing.T) {
	health, logs, clock := newTestHealth(30 * time.Second)

	health.checkStalled() // nothing polled yet: slow boot is not an outage
	health.pollStarted()
	clock.advance(30 * time.Second)
	health.checkStalled()
	expectRecords(t, logs)

	clock.advance(30 * time.Second)
	health.checkStalled()
	health.checkStalled()

	expectRecords(t, logs, map[string]any{"level": "WARN", "msg": stalledMessage, "reason": "poll_stalled"})
}

func TestMonitorReportsAndStopsWithItsContext(t *testing.T) {
	health, logs, clock := newTestHealth(30 * time.Second)
	health.pollStarted()
	clock.advance(time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		health.Monitor(ctx, time.Millisecond)
	}()

	deadline := time.After(testWait)
	for !strings.Contains(logs.text(), stalledMessage) {
		select {
		case <-deadline:
			t.Fatal("the monitor never reported the stalled poll")
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(testWait):
		t.Fatal("the monitor outlived its context")
	}
}

func TestCallerClassifiesPollOutcomes(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
		want    map[string]any
	}{
		{
			name: "rejected by the API",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"ok":false,"error_code":409,"description":"conflict"}`)
			},
			want: map[string]any{"msg": failingMessage, "reason": "api_error", "error_code": float64(409)},
		},
		{
			name: "server error",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
			},
			want: map[string]any{"msg": failingMessage, "reason": "api_error"},
		},
		{
			name: "dropped connection",
			handler: func(http.ResponseWriter, *http.Request) {
				panic(http.ErrAbortHandler)
			},
			want: map[string]any{"msg": deadMessage, "reason": "transport_error"},
		},
		{
			name: "no response in time",
			handler: func(_ http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				<-r.Context().Done()
			},
			want: map[string]any{"msg": deadMessage, "reason": "poll_timeout"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(tc.handler)
			t.Cleanup(server.Close)
			health, logs, _ := newTestHealth(testPollTimeout)
			caller := NewPollingCaller(server.Client(), testPollTimeout, health)

			_, _ = callWithin(context.Background(), t, caller, methodURL(server.URL, "getUpdates"))

			expectRecords(t, logs, tc.want)
			if strings.Contains(logs.text(), testToken) {
				t.Fatalf("the token leaked into the log:\n%s", logs.text())
			}
		})
	}
}

// A dead HTTP/2 connection and its replacement show up as one line each.
func TestBlackholedConnectionShowsUpInTheLog(t *testing.T) {
	proxy := testsocks.New(t)
	client, base := testsocks.H2Client(t, proxy)
	health, logs, _ := newTestHealth(testWait)
	health.now = time.Now
	withHTTP2HealthCheck(client, testPingTimeout, testPingTimeout, health.http2Error)
	caller := NewPollingCaller(client, testWait, health)
	poll := func() error {
		_, err := callWithin(context.Background(), t, caller, methodURL(base, "getUpdates"))

		return err
	}

	if err := poll(); err != nil {
		t.Fatalf("poll before the outage: %v", err)
	}
	proxy.Blackhole()
	if err := poll(); err == nil {
		t.Fatal("a poll on a blackholed connection must fail")
	}
	proxy.Restore()
	if err := poll(); err != nil {
		t.Fatalf("poll after the outage: %v", err)
	}

	expectRecords(t, logs,
		map[string]any{"msg": deadMessage, "reason": "http2_ping_timeout"},
		map[string]any{"msg": recoveredMessage, "consecutive_failures": float64(1)},
	)
}
