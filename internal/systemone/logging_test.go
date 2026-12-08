package systemone

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestEvaluateLogsRequestSize pins the sizing evidence of every outcome of a
// sent request: without it a timed-out decision cannot be told apart from a
// backend that never started on it. The content itself stays out of the log.
func TestEvaluateLogsRequestSize(t *testing.T) {
	const private = "PRIVATE_STATE_123"

	cases := []struct {
		name    string
		message string
		respond func(w http.ResponseWriter, release <-chan struct{})
		cutBody bool
	}{
		{
			name:    "timeout before a response",
			message: "system one request failed",
			respond: func(_ http.ResponseWriter, release <-chan struct{}) { <-release },
		},
		{
			name:    "timeout while reading the response",
			message: "system one request failed",
			respond: func(w http.ResponseWriter, release <-chan struct{}) {
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				<-release
			},
		},
		{
			name:    "error status",
			message: "system one request failed",
			respond: func(w http.ResponseWriter, _ <-chan struct{}) { w.WriteHeader(http.StatusInternalServerError) },
		},
		{
			name:    "rejected response",
			message: "system one response rejected",
			respond: func(w http.ResponseWriter, _ <-chan struct{}) { _, _ = w.Write([]byte(`{}`)) },
		},
		{
			name:    "answered",
			message: "system one request answered",
			respond: func(w http.ResponseWriter, _ <-chan struct{}) { _, _ = w.Write([]byte(referenceResponse)) },
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			var sentBytes atomic.Int64
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				sentBytes.Store(int64(len(body)))
				tt.respond(w, release)
			}))
			t.Cleanup(server.Close)
			t.Cleanup(func() { close(release) }) // runs before server.Close

			var logs bytes.Buffer
			client, err := New(Config{
				BaseURL:          server.URL,
				Timeout:          200 * time.Millisecond,
				MaxResponseBytes: 1 << 20,
				InputBudgetBytes: 96 << 10,
			}, slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			if err != nil {
				t.Fatalf("new client: %v", err)
			}

			_, _ = client.Evaluate(context.Background(), Request{Model: "laya", State: private, Questions: referenceQuestions()})

			var record struct {
				Message      string `json:"msg"`
				Model        string `json:"model"`
				Questions    int    `json:"questions"`
				RequestBytes int64  `json:"request_bytes"`
			}
			if err := json.Unmarshal(logs.Bytes(), &record); err != nil {
				t.Fatalf("expected exactly one log record, got %q: %v", logs.String(), err)
			}
			if record.Message != tt.message || record.Model != "laya" || record.Questions != 3 {
				t.Fatalf("unexpected record %+v", record)
			}
			if record.RequestBytes == 0 || record.RequestBytes != sentBytes.Load() {
				t.Fatalf("request_bytes = %d, backend received %d", record.RequestBytes, sentBytes.Load())
			}
			if strings.Contains(logs.String(), private) {
				t.Fatalf("log must not carry the request state: %q", logs.String())
			}
		})
	}
}
