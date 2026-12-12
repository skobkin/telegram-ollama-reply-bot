package vision

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/statistics"
)

type metricsDoer func(*http.Request) (*http.Response, error)

func (f metricsDoer) Do(req *http.Request) (*http.Response, error) { return f(req) }

type fixedModelResolver string

func (m fixedModelResolver) ResolveModel(context.Context, llm.Feature, int64) (string, error) {
	return string(m), nil
}

// The recognizer goes through llm.Service, so its requests are measured: one
// image request, no conversational origin, with the reported usage.
func TestOpenAIRecognizerRequestsAreRecordedAsImageRequests(t *testing.T) {
	t.Parallel()

	cfg := config.LLMConfig{}
	cfg.Backends.OpenAICompat = config.OpenAICompatBackendConfig{BaseURL: "http://llm.invalid/v1", APIToken: "token"}
	doer := metricsDoer(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"id":"1","object":"chat.completion","model":"vision-model",` +
				`"choices":[{"index":0,"message":{"role":"assistant","content":"a cat"},"finish_reason":"stop"}],` +
				`"usage":{"prompt_tokens":200,"completion_tokens":7,"total_tokens":207}}`)),
		}, nil
	})
	service, err := llm.NewService(cfg, nil, nil, doer, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	collector := statistics.NewCollector(statistics.Config{})
	service.SetObserver(collector)

	recognizer := NewOpenAIRecognizer(service, fixedModelResolver("vision-model"))
	if _, err := recognizer.Recognize(context.Background(), pngImage(), "describe"); err != nil {
		t.Fatalf("recognize: %v", err)
	}

	snap := collector.LLMSnapshot(statistics.LLMFilter{})
	if len(snap.Rows) != 1 {
		t.Fatalf("rows = %+v", snap.Rows)
	}
	row := snap.Rows[0]
	if row.Kind != "image" || row.Origin != "none" || row.Model == nil || *row.Model != "vision-model" ||
		row.Requests != 1 || row.Outcomes.OK != 1 || row.Tokens.UsageRequests != 1 {
		t.Fatalf("row = %+v", row)
	}
}
