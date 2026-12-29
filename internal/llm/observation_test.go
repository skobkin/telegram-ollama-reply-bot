package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/statistics"

	openai "github.com/sashabaranov/go-openai"
)

// captureObserver keeps every observation and reports them as recorded.
type captureObserver struct {
	obs []statistics.LLMObservation
}

func (c *captureObserver) ObserveLLM(o statistics.LLMObservation) bool {
	c.obs = append(c.obs, o)

	return true
}

func observedService(backend *stubBackend, observer RequestObserver) *Service {
	return &Service{
		logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		backend:  backend,
		resolver: &stubResolver{models: map[Feature]string{FeatureSummarize: "sum-model", FeatureChat: "chat-model"}},
		observer: observer,
	}
}

func okBackend() *stubBackend {
	return &stubBackend{
		name: config.LLMBackendOpenAICompat,
		caps: Capabilities{ToolCalls: true, ImageInput: true},
		response: Response{
			Message: TextMessage(RoleAssistant, "the model said SECRET-OUTPUT"),
			Usage:   TokenUsage{PromptTokens: 120, CompletionTokens: 30, TotalTokens: 150},
		},
	}
}

func TestObservationOutcomesAreClassified(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want statistics.LLMOutcome
	}{
		{"ok", nil, statistics.LLMOutcomeOK},
		{"deadline", context.DeadlineExceeded, statistics.LLMOutcomeTimeout},
		{"wrapped deadline", fmt.Errorf("transport: %w", context.DeadlineExceeded), statistics.LLMOutcomeTimeout},
		{"canceled", context.Canceled, statistics.LLMOutcomeCanceled},
		{"wrapped canceled", fmt.Errorf("transport: %w", context.Canceled), statistics.LLMOutcomeCanceled},
		{"other", errors.New("provider echoed SECRET-ERROR-TEXT"), statistics.LLMOutcomeFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			backend := okBackend()
			backend.generateErr = tc.err
			observer := &captureObserver{}
			_, _ = observedService(backend, observer).Generate(context.Background(), Request{
				Feature: FeatureChat, Model: "m", Messages: []Message{TextMessage(RoleUser, "hi")},
			})

			if len(observer.obs) != 1 || observer.obs[0].Outcome != tc.want {
				t.Fatalf("observations = %+v, want one %s", observer.obs, tc.want)
			}
		})
	}
}

func TestObservationUsageIsReadWhenReported(t *testing.T) {
	t.Parallel()

	t.Run("reported", func(t *testing.T) {
		t.Parallel()

		observer := &captureObserver{}
		_, err := observedService(okBackend(), observer).Generate(context.Background(), Request{Feature: FeatureChat, Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		got := observer.obs[0]
		if !got.HasUsage || got.PromptTokens != 120 || got.CompletionTokens != 30 {
			t.Fatalf("usage = %+v", got)
		}
	})

	t.Run("absent", func(t *testing.T) {
		t.Parallel()

		backend := okBackend()
		backend.response.Usage = TokenUsage{}
		observer := &captureObserver{}
		if _, err := observedService(backend, observer).Generate(context.Background(), Request{Feature: FeatureChat, Model: "m"}); err != nil {
			t.Fatal(err)
		}
		if got := observer.obs[0]; got.HasUsage || got.PromptTokens != 0 || got.CompletionTokens != 0 {
			t.Fatalf("a backend that reports no usage must not record tokens: %+v", got)
		}
	})

	t.Run("failed request carries none", func(t *testing.T) {
		t.Parallel()

		backend := okBackend()
		backend.generateErr = errors.New("boom")
		observer := &captureObserver{}
		_, _ = observedService(backend, observer).Generate(context.Background(), Request{Feature: FeatureChat, Model: "m"})
		if observer.obs[0].HasUsage {
			t.Fatalf("a failed request has no usage: %+v", observer.obs[0])
		}
	})
}

func TestObservationKindsFollowFeatureAndToolLoopIteration(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		req  Request
		want statistics.LLMKind
	}{
		{"first chat request", Request{Feature: FeatureChat, Iteration: 0}, statistics.LLMKindChat},
		{"second request of the turn", Request{Feature: FeatureChat, Iteration: 1}, statistics.LLMKindToolTurn},
		{"later request of the turn", Request{Feature: FeatureChat, Iteration: 7}, statistics.LLMKindToolTurn},
		{"summarize", Request{Feature: FeatureSummarize}, statistics.LLMKindSummary},
		{"image recognition", Request{Feature: FeatureImageRecognition}, statistics.LLMKindImage},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			observer := &captureObserver{}
			tc.req.Model = "m"
			if _, err := observedService(okBackend(), observer).Generate(context.Background(), tc.req); err != nil {
				t.Fatal(err)
			}
			if len(observer.obs) != 1 || observer.obs[0].Kind != tc.want {
				t.Fatalf("observations = %+v, want kind %s", observer.obs, tc.want)
			}
		})
	}
}

func TestObservationOriginDefaultsToNone(t *testing.T) {
	t.Parallel()

	for origin, want := range map[Origin]statistics.LLMOrigin{
		"":              statistics.LLMOriginNone,
		OriginNone:      statistics.LLMOriginNone,
		OriginExplicit:  statistics.LLMOriginExplicit,
		OriginProactive: statistics.LLMOriginProactive,
	} {
		observer := &captureObserver{}
		if _, err := observedService(okBackend(), observer).Generate(context.Background(), Request{Feature: FeatureChat, Model: "m", Origin: origin}); err != nil {
			t.Fatal(err)
		}
		if observer.obs[0].Origin != want {
			t.Fatalf("origin %q observed as %q, want %q", origin, observer.obs[0].Origin, want)
		}
	}
}

// The llm origins are the statistics origins under another name; the
// conversion in observe relies on it.
func TestOriginsMatchTheStatisticsOrigins(t *testing.T) {
	t.Parallel()

	for llmOrigin, statsOrigin := range map[Origin]statistics.LLMOrigin{
		OriginNone: statistics.LLMOriginNone, OriginExplicit: statistics.LLMOriginExplicit, OriginProactive: statistics.LLMOriginProactive,
	} {
		if string(llmOrigin) != string(statsOrigin) {
			t.Fatalf("%q != %q", llmOrigin, statsOrigin)
		}
	}
}

func TestRequestsThatNeverReachTheBackendAreNotObserved(t *testing.T) {
	t.Parallel()

	observer := &captureObserver{}
	service := observedService(okBackend(), observer)
	if _, err := service.Generate(context.Background(), Request{Feature: FeatureChat}); !errors.Is(err, ErrModelNotConfigured) {
		t.Fatalf("got %v", err)
	}

	noTools := okBackend()
	noTools.caps = Capabilities{}
	if _, err := observedService(noTools, observer).Generate(context.Background(), Request{
		Feature: FeatureChat, Model: "m", Tools: []ToolDefinition{{Name: "t"}},
	}); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("got %v", err)
	}

	if len(observer.obs) != 0 {
		t.Fatalf("nothing was sent, nothing may be observed: %+v", observer.obs)
	}
}

func TestNilObserverIsANoOp(t *testing.T) {
	t.Parallel()

	if _, err := observedService(okBackend(), nil).Generate(context.Background(), Request{Feature: FeatureChat, Model: "m"}); err != nil {
		t.Fatal(err)
	}
}

func TestObservationDurationIsTheBackendCallDuration(t *testing.T) {
	t.Parallel()

	backend := &slowBackend{stubBackend: okBackend(), delay: 20 * time.Millisecond}
	observer := &captureObserver{}
	service := observedService(backend.stubBackend, observer)
	service.backend = backend
	if _, err := service.Generate(context.Background(), Request{Feature: FeatureChat, Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if got := observer.obs[0].Duration; got < 20*time.Millisecond || got > 5*time.Second {
		t.Fatalf("duration = %v", got)
	}
}

type slowBackend struct {
	*stubBackend
	delay time.Duration
}

func (b *slowBackend) Generate(ctx context.Context, req Request) (Response, error) {
	time.Sleep(b.delay)

	return b.stubBackend.Generate(ctx, req)
}

// Every instrumentation point of the service produces a RECORDED row with a
// real collector: a request the collector would drop (a zero or unknown
// origin, kind or outcome) would otherwise vanish silently.
func TestEveryServiceRequestPathRecordsARow(t *testing.T) {
	t.Parallel()

	collector := statistics.NewCollector(statistics.Config{})
	service := observedService(okBackend(), collector)
	service.prompts = newTestPromptRenderer(t)
	ctx := context.Background()

	steps := map[string]func() error{
		"first chat request": func() error {
			_, err := service.Generate(ctx, Request{Feature: FeatureChat, Model: "chat-model", Origin: OriginExplicit})

			return err
		},
		"tool turn": func() error {
			_, err := service.Generate(ctx, Request{Feature: FeatureChat, Model: "chat-model", Origin: OriginProactive, Iteration: 2})

			return err
		},
		"summarize": func() error {
			_, _, err := service.Summarize(ctx, PromptScope{ChatID: 1}, "text", "")

			return err
		},
		"summarize silent": func() error {
			_, _, err := service.SummarizeSilent(ctx, PromptScope{ChatID: 1}, "text", "")

			return err
		},
		"image recognition": func() error {
			_, err := service.Generate(ctx, Request{Feature: FeatureImageRecognition, Model: "img-model"})

			return err
		},
	}
	want := uint64(0)
	for name, step := range steps {
		if err := step(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want++
		if got := collector.LLMSnapshot(statistics.LLMFilter{}).Totals.Requests; got != want {
			t.Fatalf("%s was not recorded: %d rows after %d requests", name, got, want)
		}
	}

	snap := collector.LLMSnapshot(statistics.LLMFilter{})
	kinds := map[string]uint64{}
	for _, v := range snap.ByKind {
		kinds[v.Kind] = v.Requests
	}
	if kinds["chat"] != 1 || kinds["tool_turn"] != 1 || kinds["summary"] != 2 || kinds["image"] != 1 {
		t.Fatalf("by kind = %v", kinds)
	}
	for _, row := range snap.Rows {
		if row.Kind == "summary" && (row.Origin != "none" || row.Model == nil || *row.Model != "sum-model") {
			t.Fatalf("summary row = %+v", row)
		}
	}
}

// No content reaches the observer: the observation type has no field that
// could carry text, and the values observed for a request full of secrets
// contain none of it.
func TestObservationCarriesNoContent(t *testing.T) {
	t.Parallel()

	allowed := map[string]reflect.Kind{
		"Kind": reflect.String, "Origin": reflect.String, "Model": reflect.String, "Duration": reflect.Int64,
		"Outcome": reflect.String, "PromptTokens": reflect.Int64, "CompletionTokens": reflect.Int64, "HasUsage": reflect.Bool,
		"BackendUnavailable": reflect.Bool, "CachedPromptTokens": reflect.Int64, "HasCachedPromptTokens": reflect.Bool,
	}
	typ := reflect.TypeOf(statistics.LLMObservation{})
	if typ.NumField() != len(allowed) {
		t.Fatalf("the observation grew a field: review its privacy (%d fields)", typ.NumField())
	}
	for i := range typ.NumField() {
		field := typ.Field(i)
		kind, ok := allowed[field.Name]
		if !ok {
			t.Fatalf("the observation has an unreviewed field %q (%s): review its privacy", field.Name, field.Type.Kind())
		}
		if field.Type.Kind() != kind {
			t.Fatalf("field %q changed kind to %s, want %s: review its privacy", field.Name, field.Type.Kind(), kind)
		}
	}

	backend := okBackend()
	backend.generateErr = errors.New("provider echoed SECRET-ERROR-TEXT")
	observer := &captureObserver{}
	_, _ = observedService(backend, observer).Generate(context.Background(), Request{
		Feature: FeatureChat, Model: "model-x",
		Messages: []Message{TextMessage(RoleSystem, "SECRET-PROMPT"), TextMessage(RoleUser, "SECRET-USER-MESSAGE")},
	})
	rendered := fmt.Sprintf("%+v", observer.obs)
	for _, secret := range []string{"SECRET-PROMPT", "SECRET-USER-MESSAGE", "SECRET-ERROR-TEXT", "SECRET-OUTPUT"} {
		if strings.Contains(rendered, secret) {
			t.Fatalf("observation leaks %q: %s", secret, rendered)
		}
	}
}

func TestOriginContext(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	if got := OriginFromContext(ctx, OriginProactive); got != OriginProactive {
		t.Fatalf("fallback = %q", got)
	}
	if got := OriginFromContext(ContextWithOrigin(ctx, OriginExplicit), OriginProactive); got != OriginExplicit {
		t.Fatalf("carried = %q", got)
	}
}

func TestObservationMarksAnUnavailableBackend(t *testing.T) {
	t.Parallel()

	status := func(code int) error { return &openai.APIError{HTTPStatusCode: code, Message: "SECRET-ERROR-TEXT"} }
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"ok", nil, false},
		{"deadline", fmt.Errorf("transport: %w", context.DeadlineExceeded), true},
		{"canceled", fmt.Errorf("transport: %w", context.Canceled), false},
		{"transport", errors.New("dial tcp: connection refused"), true},
		{"request error 502", &openai.RequestError{HTTPStatusCode: 502, Err: errors.New("bad gateway")}, true},
		{"500", status(500), true},
		{"503", status(503), true},
		{"401", status(401), true},
		{"402", status(402), true},
		{"403", status(403), true},
		{"404", status(404), true},
		{"400", status(400), false},
		{"422", status(422), false},
		{"429", status(429), false},
		{"no choices", ErrNoChoices, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			backend := okBackend()
			backend.generateErr = tc.err
			observer := &captureObserver{}
			_, _ = observedService(backend, observer).Generate(context.Background(), Request{
				Feature: FeatureChat, Model: "m", Messages: []Message{TextMessage(RoleUser, "hi")},
			})

			if len(observer.obs) != 1 || observer.obs[0].BackendUnavailable != tc.want {
				t.Fatalf("observations = %+v, want one with BackendUnavailable %v", observer.obs, tc.want)
			}
		})
	}
}

// Cached prompt tokens are passed on as reported, and only together with
// usage (#260).
func TestObservationCarriesCachedPromptTokens(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		usage  TokenUsage
		cached int64
		has    bool
	}{
		{"not reported", TokenUsage{PromptTokens: 120, TotalTokens: 120}, 0, false},
		{"zero", TokenUsage{PromptTokens: 120, TotalTokens: 120, HasCachedPromptTokens: true}, 0, true},
		{"positive", TokenUsage{PromptTokens: 120, TotalTokens: 120, CachedPromptTokens: 100, HasCachedPromptTokens: true}, 100, true},
		{"without usage", TokenUsage{CachedPromptTokens: 100, HasCachedPromptTokens: true}, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			backend := okBackend()
			backend.response.Usage = tc.usage
			observer := &captureObserver{}
			if _, err := observedService(backend, observer).Generate(context.Background(), Request{Feature: FeatureChat, Model: "m"}); err != nil {
				t.Fatal(err)
			}
			if got := observer.obs[0]; got.CachedPromptTokens != tc.cached || got.HasCachedPromptTokens != tc.has {
				t.Fatalf("observation = %+v, want cached %d reported %v", got, tc.cached, tc.has)
			}
		})
	}
}
