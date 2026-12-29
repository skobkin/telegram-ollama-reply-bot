package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tg "github.com/mymmrac/telego"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/content/search"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/provider"
	"telegram-ollama-reply-bot/internal/support/httpclient"
	"telegram-ollama-reply-bot/internal/vision"
)

// modelServer is a fake OpenAI-compatible backend serving /models. It counts
// requests so tests can prove which connection the startup gate actually
// consulted.
type modelServer struct {
	server   *httptest.Server
	requests atomic.Int32
}

func newModelServer(t *testing.T, models ...string) *modelServer {
	t.Helper()

	fake := &modelServer{}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fake.requests.Add(1)

		data := make([]map[string]any, 0, len(models))
		for _, m := range models {
			data = append(data, map[string]any{"id": m, "object": "model", "owned_by": "test"})
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
	}))
	t.Cleanup(fake.server.Close)

	return fake
}

// selectedModels resolves every feature from a fixed map, standing in for
// the admin settings.
type selectedModels map[llm.Feature]string

func (m selectedModels) ResolveModel(_ context.Context, feature llm.Feature, _ int64) (string, error) {
	return m[feature], nil
}

// newModelService builds a service whose settings select the models
// "chat-model", "summary-model", and "image-model"; each test controls which
// of them the fake server actually serves.
func newModelService(t *testing.T, server *modelServer) *llm.Service {
	t.Helper()

	renderer, err := llm.NewStaticPromptRenderer(true)
	if err != nil {
		t.Fatalf("static renderer: %v", err)
	}

	service, err := llm.NewService(config.LLMConfig{
		Backends: config.BackendConfig{
			OpenAICompat: config.OpenAICompatBackendConfig{BaseURL: server.server.URL + "/v1"},
		},
	}, renderer, selectedModels{
		llm.FeatureChat:             "chat-model",
		llm.FeatureSummarize:        "summary-model",
		llm.FeatureImageRecognition: "image-model",
	}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return service
}

// TestVerifyStartupModels_ImageCheckedAgainstActualConnection is the
// two-server regression: with a separately configured image connection, an
// image-only model absent from the chat server must not block the boot (it is
// checked against the image server), while the same model missing from the
// actual image server must.
func TestVerifyStartupModels_ImageCheckedAgainstActualConnection(t *testing.T) {
	t.Parallel()

	// The chat server has no image model; the image server has it.
	chatServer := newModelServer(t, "chat-model", "summary-model")
	imageServer := newModelServer(t, "image-model")

	main := newModelService(t, chatServer)
	image := newModelService(t, imageServer)

	result, err := verifyStartupModels(context.Background(), main, image, true)
	if err != nil || !allAvailable(result) {
		t.Fatalf("expected every model available: image model lives on the image connection, got %v, %v", result, err)
	}
	if imageServer.requests.Load() == 0 {
		t.Fatalf("expected the image model to be checked against the image server")
	}
}

func TestVerifyStartupModels_MissingImageModelOnImageServerIsReported(t *testing.T) {
	t.Parallel()

	chatServer := newModelServer(t, "chat-model", "summary-model")
	imageServer := newModelServer(t, "other-model")

	main := newModelService(t, chatServer)
	image := newModelService(t, imageServer)

	result, err := verifyStartupModels(context.Background(), main, image, true)
	if err != nil {
		t.Fatalf("a missing model is not an error: %v", err)
	}
	if result[string(llm.FeatureImageRecognition)] || !result[string(llm.FeatureChat)] {
		t.Fatalf("expected image_recognition marked unavailable, got %v", result)
	}
}

// TestVerifyStartupModels_SharedConnectionChecksAllThree preserves today's
// semantics for the default route: with no separate image service, the main
// connection is checked for all three features.
func TestVerifyStartupModels_SharedConnectionChecksAllThree(t *testing.T) {
	t.Parallel()

	chatServer := newModelServer(t, "chat-model", "summary-model")

	main := newModelService(t, chatServer)

	result, err := verifyStartupModels(context.Background(), main, nil, true)
	if err != nil {
		t.Fatalf("a missing model is not an error: %v", err)
	}
	if result[string(llm.FeatureImageRecognition)] {
		t.Fatalf("expected image_recognition marked unavailable, got %v", result)
	}
}

// TestVerifyStartupModels_ModelFreeRouteSkipsImageCheck covers the MiniMax
// recognizer and disabled recognition: no image model is required anywhere,
// and the image connection (if one was even built) is never consulted.
func TestVerifyStartupModels_ModelFreeRouteSkipsImageCheck(t *testing.T) {
	t.Parallel()

	chatServer := newModelServer(t, "chat-model", "summary-model")
	// The image server lists nothing relevant; it must not be contacted.
	imageServer := newModelServer(t)

	main := newModelService(t, chatServer)
	image := newModelService(t, imageServer)

	result, err := verifyStartupModels(context.Background(), main, image, false)
	if err != nil || !allAvailable(result) || len(result) != 2 {
		t.Fatalf("model-free route must not require an image model, got %v, %v", result, err)
	}
	if imageServer.requests.Load() != 0 {
		t.Fatalf("image connection must receive zero model checks, got %d", imageServer.requests.Load())
	}
}

func allAvailable(result map[string]bool) bool {
	for _, available := range result {
		if !available {
			return false
		}
	}

	return true
}

// An unreachable model list still stops the boot: nothing can be verified.
func TestVerifyStartupModels_ListFailureIsAnError(t *testing.T) {
	t.Parallel()

	server := newModelServer(t)
	server.server.Close()

	if _, err := verifyStartupModels(context.Background(), newModelService(t, server), nil, false); err == nil {
		t.Fatal("expected an unreachable backend to fail the check")
	}
}

// A missing model only warns: the boot goes on, and the admin picks a model
// in the menu. The warning names the features, never prompts or secrets.
func TestReportMissingModelsWarnsWithoutStopping(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))

	if reportMissingModels(map[string]bool{"chat": true, "summarize": true}, logger) {
		t.Fatal("nothing is missing")
	}
	if logs.Len() != 0 {
		t.Fatalf("no warning expected, got %q", logs.String())
	}

	if !reportMissingModels(map[string]bool{"chat": false, "summarize": true, "image_recognition": false}, logger) {
		t.Fatal("chat and image recognition are missing")
	}
	line := logs.String()
	if !strings.Contains(line, "level=WARN") || !strings.Contains(line, "missing=\"[chat image_recognition]\"") {
		t.Fatalf("warning = %q", line)
	}
}

// stubRecognizer is a vision.Recognizer without ValidateAuth, proving the
// startup credential probe skips recognizers that cannot self-validate.
type stubRecognizer struct{}

func (stubRecognizer) Name() string         { return "stub" }
func (stubRecognizer) Supports(string) bool { return true }
func (stubRecognizer) RequiresModel() bool  { return false }
func (stubRecognizer) Recognize(context.Context, vision.Image, string) (vision.Recognition, error) {
	return vision.Recognition{}, nil
}

// stubValidatingSearcher is a search.Searcher with an independent
// ValidateAuth outcome, used instead of HTTP-level fakes here because the
// HTTP classification behavior is covered in the search package itself.
type stubValidatingSearcher struct {
	validateErr error
	probes      atomic.Int32
}

func (s *stubValidatingSearcher) Search(context.Context, search.Request) (search.Result, error) {
	return search.Result{}, nil
}

func (s *stubValidatingSearcher) ValidateAuth(context.Context) error {
	s.probes.Add(1)

	return s.validateErr
}

func appTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestVerifyRecognizerAuthDefinitiveFails(t *testing.T) {
	t.Parallel()

	// A real MiniMax recognizer against a fake endpoint that reports the
	// provider auth status 1004.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"base_resp":{"status_code":1004,"status_msg":"invalid api key"}}`)
	}))
	t.Cleanup(server.Close)

	recognizer, err := vision.NewMiniMaxRecognizer(server.URL, "test-key", 5*time.Second, appTestLogger())
	if err != nil {
		t.Fatalf("new minimax recognizer: %v", err)
	}

	if err := verifyRecognizerAuth(context.Background(), recognizer, appTestLogger()); !errors.Is(err, vision.ErrRecognizerAuth) {
		t.Fatalf("expected definitive auth failure, got %v", err)
	}
}

func TestVerifyRecognizerAuthTransientContinues(t *testing.T) {
	t.Parallel()

	t.Run("http 500", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(server.Close)

		recognizer, err := vision.NewMiniMaxRecognizer(server.URL, "test-key", 5*time.Second, appTestLogger())
		if err != nil {
			t.Fatalf("new minimax recognizer: %v", err)
		}

		if err := verifyRecognizerAuth(context.Background(), recognizer, appTestLogger()); err != nil {
			t.Fatalf("transient failure must not abort the boot, got %v", err)
		}
	})

	t.Run("connection refused", func(t *testing.T) {
		t.Parallel()

		recognizer, err := vision.NewMiniMaxRecognizer("http://127.0.0.1:1", "test-key", 5*time.Second, appTestLogger())
		if err != nil {
			t.Fatalf("new minimax recognizer: %v", err)
		}

		if err := verifyRecognizerAuth(context.Background(), recognizer, appTestLogger()); err != nil {
			t.Fatalf("transient failure must not abort the boot, got %v", err)
		}
	})

	t.Run("recognizer without validator", func(t *testing.T) {
		t.Parallel()

		if err := verifyRecognizerAuth(context.Background(), stubRecognizer{}, appTestLogger()); err != nil {
			t.Fatalf("recognizer without ValidateAuth must be skipped, got %v", err)
		}
	})
}

func TestVerifySearcherAuthClassification(t *testing.T) {
	t.Parallel()

	definitive := map[bool]provider.ErrorKind{true: provider.ErrorKindAuthFailed, false: provider.ErrorKindCreditsExhausted}

	for _, kind := range definitive {
		searcher := &stubValidatingSearcher{validateErr: provider.NewError("tavily", kind)}
		err := verifySearcherAuth(context.Background(), searcher, appTestLogger())
		if err == nil {
			t.Fatalf("kind %s must abort the boot", kind)
		}
		if !provider.IsDefinitiveRejection(err) || !strings.Contains(err.Error(), "tavily") {
			t.Fatalf("error must name the provider and kind, got %v", err)
		}
	}

	transient := []provider.ErrorKind{provider.ErrorKindRateLimited, provider.ErrorKindUpstreamUnavailable, provider.ErrorKindUnknown}
	for _, kind := range transient {
		searcher := &stubValidatingSearcher{validateErr: provider.NewError("tavily", kind)}
		if err := verifySearcherAuth(context.Background(), searcher, appTestLogger()); err != nil {
			t.Fatalf("transient kind %s must not abort the boot, got %v", kind, err)
		}
	}

	plain := &stubValidatingSearcher{}
	if err := verifySearcherAuth(context.Background(), struct{ search.Searcher }{plain}, appTestLogger()); err != nil {
		t.Fatalf("searcher without ValidateAuth must be skipped, got %v", err)
	}
	if plain.probes.Load() != 0 {
		t.Fatalf("searcher without ValidateAuth must not be probed, got %d probes", plain.probes.Load())
	}
}

func TestVerifySearcherAuthNilSearcherNoProbe(t *testing.T) {
	t.Parallel()

	if err := verifySearcherAuth(context.Background(), nil, appTestLogger()); err != nil {
		t.Fatalf("disabled search must skip validation, got %v", err)
	}
}

// TestVerifyTelegramIdentitySanitizesFailures pins the credential-leak fix:
// telego's transport errors embed the token-bearing API URL, so a failed
// bootstrap GetMe must surface a sanitized error — in the log line and in
// the returned startup error alike.
func TestVerifyTelegramIdentitySanitizesFailures(t *testing.T) {
	t.Parallel()

	token := "1:" + strings.Repeat("A", 35)
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := dead.URL
	dead.Close() // every request is now refused at transport level

	api, err := tg.NewBot(token, tg.WithAPIServer(url), tg.WithDiscardLogger(),
		tg.WithHTTPClient(httpclient.New()))
	if err != nil {
		t.Fatalf("NewBot: %v", err)
	}

	_, rawErr := api.GetMe(context.Background())
	if rawErr == nil {
		t.Fatal("premise: expected GetMe against a dead server to fail")
	}
	if !strings.Contains(rawErr.Error(), token) {
		t.Fatalf("premise: expected the raw transport error to embed the token-bearing URL, got %q", rawErr.Error())
	}

	logs := &bytes.Buffer{}
	_, err = verifyTelegramIdentity(context.Background(), api, slog.New(slog.NewTextHandler(logs, nil)), quickPolicy(nil))
	if err == nil {
		t.Fatal("expected verifyTelegramIdentity to fail")
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), url) {
		t.Fatalf("returned startup error must not retain the token-bearing URL: %q", err.Error())
	}
	if logged := logs.String(); strings.Contains(logged, token) || strings.Contains(logged, url) {
		t.Fatalf("log output must not retain the token-bearing URL: %q", logged)
	}
	if !errors.Is(err, ErrTelegramConnect) {
		t.Fatalf("failure must identify the telegram connection: %v", err)
	}
}

// The configuration switch is positive and the fetcher option negative.
func TestContentFetchOptions(t *testing.T) {
	for _, check := range []bool{true, false} {
		opts := contentFetchOptions(config.ContentFetchConfig{
			DenyDomains:   []string{"denied.example"},
			DenyCIDRs:     []string{"203.0.113.0/24"},
			ProxyDNSCheck: check,
		})

		if opts.DisableProxyDNSCheck == check {
			t.Errorf("ProxyDNSCheck=%t: DisableProxyDNSCheck=%t", check, opts.DisableProxyDNSCheck)
		}
		if !slices.Equal(opts.DenyDomains, []string{"denied.example"}) || !slices.Equal(opts.DenyCIDRs, []string{"203.0.113.0/24"}) {
			t.Errorf("deny lists not passed on: %+v", opts)
		}
	}
}
