package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	openai "github.com/sashabaranov/go-openai"

	"telegram-ollama-reply-bot/internal/config"
)

const echoedPrompt = "SECRET-CHAT-TEXT"

func failingService(generateErr error, logger *slog.Logger) *Service {
	return &Service{
		cfg: config.LLMConfig{
			Features: config.FeatureConfig{
				Chat: config.FeatureRouteConfig{Model: "m"},
			},
		},
		logger: logger,
		backend: &stubBackend{
			name:        config.LLMBackendOpenAICompat,
			caps:        Capabilities{ToolCalls: true},
			generateErr: generateErr,
		},
	}
}

var chatRequest = Request{Feature: FeatureChat, Messages: []Message{TextMessage(RoleUser, "hi")}}

// Providers quote request content in error bodies, so only the status and the
// machine-readable identifiers survive classification.
func TestServiceGenerateClassifiesProviderErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "api error",
			err: &openai.APIError{
				HTTPStatusCode: 400,
				Type:           "invalid_request_error",
				Code:           "context_length_exceeded",
				Message:        "bad input: " + echoedPrompt,
			},
			want: "llm back-end request failed: status 400, type invalid_request_error, code context_length_exceeded",
		},
		{
			name: "numeric code",
			err:  &openai.APIError{HTTPStatusCode: 500, Code: 500, Message: echoedPrompt},
			want: "llm back-end request failed: status 500, code 500",
		},
		{
			name: "free text in type and code",
			err:  &openai.APIError{HTTPStatusCode: 422, Type: "bad " + echoedPrompt, Code: echoedPrompt + " " + strings.Repeat("x", 100), Message: echoedPrompt},
			want: "llm back-end request failed: status 422",
		},
		{
			name: "unparsed body",
			err:  &openai.RequestError{HTTPStatusCode: 502, Err: errors.New(echoedPrompt), Body: []byte(echoedPrompt)},
			want: "llm back-end request failed: status 502",
		},
		{
			// go-openai's shape for a body such as {"error":"..."}.
			name: "partly parsed body",
			err:  &openai.RequestError{HTTPStatusCode: 429, Err: &openai.APIError{Message: echoedPrompt}, Body: []byte(echoedPrompt)},
			want: "llm back-end request failed: status 429",
		},
		{
			name: "transport error",
			err:  &url.Error{Op: "Post", URL: "http://llm.internal/v1?key=sk-TESTSECRET", Err: errors.New(echoedPrompt)},
			want: "llm back-end request failed: request failed",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			logger, logBuf := captureLogger()
			_, err := failingService(tc.err, logger).Generate(context.Background(), chatRequest)

			if !errors.Is(err, ErrLlmBackendRequestFailed) {
				t.Fatalf("expected typed kind, got %v", err)
			}
			if err.Error() != tc.want {
				t.Fatalf("error = %q, want %q", err, tc.want)
			}
			assertLLMErrorChainClean(t, err, echoedPrompt, "TESTSECRET")
			if strings.Contains(logBuf.String(), echoedPrompt) || strings.Contains(logBuf.String(), "TESTSECRET") {
				t.Fatalf("normal level log leaks the provider text: %q", logBuf.String())
			}
			if !strings.Contains(logBuf.String(), tc.want) {
				t.Fatalf("log lacks the classified error: %q", logBuf.String())
			}
		})
	}
}

func TestServiceGenerateLogsRawProviderErrorAtDebug(t *testing.T) {
	t.Parallel()

	buf := &strings.Builder{}
	logger := slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	_, _ = failingService(&openai.APIError{Message: echoedPrompt}, logger).Generate(context.Background(), chatRequest)

	for line := range strings.Lines(buf.String()) {
		if strings.Contains(line, echoedPrompt) && !strings.Contains(line, "level=DEBUG") {
			t.Fatalf("raw error above DEBUG: %q", line)
		}
	}
	if !strings.Contains(buf.String(), echoedPrompt) {
		t.Fatalf("raw error missing at DEBUG: %q", buf.String())
	}
}

func TestServiceGenerateClassifiedErrorKeepsSentinels(t *testing.T) {
	t.Parallel()

	for _, sentinel := range []error{context.DeadlineExceeded, context.Canceled, ErrNoChoices} {
		logger, _ := captureLogger()
		_, err := failingService(fmt.Errorf("post %s: %w", echoedPrompt, sentinel), logger).Generate(context.Background(), chatRequest)
		if !errors.Is(err, sentinel) || !errors.Is(err, ErrLlmBackendRequestFailed) {
			t.Fatalf("expected %v matchable and typed, got %v", sentinel, err)
		}
		assertLLMErrorChainClean(t, err, echoedPrompt)
	}
}

// sentryEventRecorder keeps the JSON of every delivered event.
type sentryEventRecorder struct {
	sentryEventCounter

	mu     sync.Mutex
	bodies []string
}

func (r *sentryEventRecorder) SendEvent(event *sentry.Event) {
	body, err := json.Marshal(event)
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bodies = append(r.bodies, string(body))
}

// Not parallel: it rebinds the process-wide Sentry hub.
func TestServiceGenerateSentryEventOmitsProviderText(t *testing.T) {
	recorder := &sentryEventRecorder{}
	client, err := sentry.NewClient(sentry.ClientOptions{
		Dsn:       "https://publickey@sentry.example.com/1",
		Transport: recorder,
	})
	if err != nil {
		t.Fatalf("create sentry client: %v", err)
	}
	hub := sentry.CurrentHub()
	previous := hub.Client()
	hub.BindClient(client)
	t.Cleanup(func() { hub.BindClient(previous) })

	logger, _ := captureLogger()
	_, _ = failingService(&openai.APIError{HTTPStatusCode: 400, Message: echoedPrompt}, logger).Generate(context.Background(), chatRequest)
	client.Flush(time.Second)

	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	if len(recorder.bodies) != 1 {
		t.Fatalf("captured %d events, want 1", len(recorder.bodies))
	}
	if strings.Contains(recorder.bodies[0], echoedPrompt) {
		t.Fatalf("sentry event leaks the provider text: %s", recorder.bodies[0])
	}
	if !strings.Contains(recorder.bodies[0], "status 400") {
		t.Fatalf("sentry event lacks the classification: %s", recorder.bodies[0])
	}
}
