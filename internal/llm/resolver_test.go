package llm

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/config"
)

// stubResolver resolves from a fixed per-feature map; unset features and the
// unsetValue sentinel yield "" (the unset state).
type stubResolver struct {
	models map[Feature]string
	err    error
	calls  int
}

const unsetValue = "<<unset>>"

func (r *stubResolver) ResolveModel(_ context.Context, feature Feature, _ int64) (string, error) {
	r.calls++
	if r.err != nil {
		return "", r.err
	}
	if model, ok := r.models[feature]; ok && model != unsetValue {
		return model, nil
	}

	return "", nil
}

func newResolverTestService(t *testing.T, backend *stubBackend, resolver ModelResolver) *Service {
	t.Helper()

	renderer, err := NewStaticPromptRenderer(true)
	if err != nil {
		t.Fatalf("static renderer: %v", err)
	}

	return &Service{
		prompts:  renderer,
		resolver: resolver,
		logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		backend:  backend,
	}
}

func chatServiceResponse(text string) Response {
	return Response{
		Backend: config.LLMBackendOpenAICompat,
		Message: TextMessage(RoleAssistant, text),
	}
}

// TestBuildChatToolRequestUsesTurnModelForWireAndPrompt pins the turn-model
// contract: the resolved model must drive both the wire request and the
// {{.Model}} placeholder, so the model never claims a different identity in
// its own prompt than the one actually addressed.
func TestBuildChatToolRequestUsesTurnModelForWireAndPrompt(t *testing.T) {
	t.Parallel()

	backend := &stubBackend{name: config.LLMBackendOpenAICompat, response: chatServiceResponse("ok")}
	service := newResolverTestService(t, backend, &stubResolver{})

	request, err := service.BuildChatToolRequest(context.Background(), PromptScope{}, ChatReplyContext{
		UserMessage: TextMessage(RoleUser, "hello"),
	}, "turn-model", nil, "policy", nil, false)
	if err != nil {
		t.Fatalf("BuildChatToolRequest: %v", err)
	}

	if request.Model != "turn-model" {
		t.Fatalf("expected wire model %q, got %q", "turn-model", request.Model)
	}
	system := request.Messages[0].Text()
	if !strings.Contains(system, "turn-model") {
		t.Fatalf("expected prompt to render the turn model, got %q", system)
	}
	if strings.Contains(system, "route-chat") {
		t.Fatalf("route model must not leak into a turn with an override, got %q", system)
	}
}

// A turn without a model fails before any request is built: there is no
// environment route to fall back to.
func TestBuildChatToolRequestWithoutAModelFails(t *testing.T) {
	t.Parallel()

	backend := &stubBackend{name: config.LLMBackendOpenAICompat, response: chatServiceResponse("ok")}
	service := newResolverTestService(t, backend, &stubResolver{})

	_, err := service.BuildChatToolRequest(context.Background(), PromptScope{}, ChatReplyContext{
		UserMessage: TextMessage(RoleUser, "hello"),
	}, "", nil, "policy", nil, false)
	if !errors.Is(err, ErrModelNotConfigured) {
		t.Fatalf("expected ErrModelNotConfigured, got %v", err)
	}
}

// A request without a model fails without reaching the backend.
func TestGenerateWithoutAModelFails(t *testing.T) {
	t.Parallel()

	backend := &stubBackend{name: config.LLMBackendOpenAICompat, response: chatServiceResponse("ok")}
	service := newResolverTestService(t, backend, nil)

	for _, feature := range []Feature{FeatureChat, FeatureSummarize, FeatureImageRecognition} {
		_, err := service.Generate(context.Background(), Request{Feature: feature, Messages: []Message{TextMessage(RoleUser, "hi")}})
		if !errors.Is(err, ErrModelNotConfigured) {
			t.Fatalf("%s: expected ErrModelNotConfigured, got %v", feature, err)
		}
	}
	if backend.lastRequest.Feature != "" {
		t.Fatalf("no request may reach the backend, got %+v", backend.lastRequest)
	}
}

// TestTurnKeepsModelAcrossIterationsAndSettingChanges is the mid-operation
// consistency guarantee: the model is threaded as a resolved value, so once
// the turn started, neither a route change nor a resolver change can alter
// the wire model or the prompt identity of later iterations.
func TestTurnKeepsModelAcrossIterationsAndSettingChanges(t *testing.T) {
	t.Parallel()

	backend := &stubBackend{name: config.LLMBackendOpenAICompat, response: chatServiceResponse("ok")}
	resolver := &stubResolver{models: map[Feature]string{FeatureChat: "ignored-resolver-model"}}
	service := newResolverTestService(t, backend, resolver)

	// First iteration with the original route.
	first, err := service.BuildChatToolRequest(context.Background(), PromptScope{}, ChatReplyContext{
		UserMessage: TextMessage(RoleUser, "hello"),
	}, "turn-model", nil, "policy", nil, false)
	if err != nil {
		t.Fatalf("first iteration: %v", err)
	}

	// A settings change lands between iterations: the resolver would now
	// return a different model.
	resolver.models[FeatureChat] = "new-resolver-model"

	second, err := service.BuildChatToolRequest(context.Background(), PromptScope{}, ChatReplyContext{
		UserMessage: TextMessage(RoleUser, "hello"),
	}, "turn-model", nil, "policy", nil, false)
	if err != nil {
		t.Fatalf("second iteration: %v", err)
	}

	for name, request := range map[string]Request{"first": first, "second": second} {
		if request.Model != "turn-model" {
			t.Fatalf("%s iteration: expected wire model to stay %q, got %q", name, "turn-model", request.Model)
		}
		if system := request.Messages[0].Text(); !strings.Contains(system, "turn-model") {
			t.Fatalf("%s iteration: expected prompt to keep rendering %q, got %q", name, "turn-model", system)
		}
	}
}

// TestSummarizeUsesRuntimeOverride covers the summarize model: the resolved
// model is stamped on the wire request, unset fails without a request, and
// a resolution failure fails the call.
func TestSummarizeUsesRuntimeOverride(t *testing.T) {
	t.Parallel()

	t.Run("override stamped", func(t *testing.T) {
		t.Parallel()

		backend := &stubBackend{name: config.LLMBackendOpenAICompat, response: chatServiceResponse("summary")}
		service := newResolverTestService(t, backend, &stubResolver{models: map[Feature]string{FeatureSummarize: "summary-override"}})

		_, _, err := service.Summarize(context.Background(), PromptScope{ChatID: 5}, "text", "")
		if err != nil {
			t.Fatalf("summarize: %v", err)
		}

		if backend.lastRequest.Model != "summary-override" {
			t.Fatalf("expected override on the wire, got %q", backend.lastRequest.Model)
		}
		if backend.lastRequest.Feature != FeatureSummarize {
			t.Fatalf("expected summarize feature, got %s", backend.lastRequest.Feature)
		}
	})

	t.Run("unset fails without a request", func(t *testing.T) {
		t.Parallel()

		backend := &stubBackend{name: config.LLMBackendOpenAICompat, response: chatServiceResponse("summary")}
		service := newResolverTestService(t, backend, &stubResolver{})

		if _, _, err := service.Summarize(context.Background(), PromptScope{}, "text", ""); !errors.Is(err, ErrModelNotConfigured) {
			t.Fatalf("expected ErrModelNotConfigured, got %v", err)
		}
		if backend.lastRequest.Feature != "" {
			t.Fatalf("no request may reach the backend, got %+v", backend.lastRequest)
		}
	})

	t.Run("resolution failure propagates", func(t *testing.T) {
		t.Parallel()

		resolutionErr := errors.New("settings store unavailable")
		backend := &stubBackend{name: config.LLMBackendOpenAICompat, response: chatServiceResponse("summary")}
		service := newResolverTestService(t, backend, &stubResolver{err: resolutionErr})

		_, _, err := service.Summarize(context.Background(), PromptScope{}, "text", "")
		if !errors.Is(err, resolutionErr) {
			t.Fatalf("expected resolution error, got %v", err)
		}
		if backend.lastRequest.Feature != "" {
			t.Fatalf("no generation request may be issued on a resolution failure, got feature %s", backend.lastRequest.Feature)
		}
	})
}

// TestHasModelsForReportsTheSelectedModels is the startup check: each
// feature's selected model is looked up in the backend list. An unset or
// unserved model is reported per feature; only a failed list or a failed
// settings read is an error.
func TestHasModelsForReportsTheSelectedModels(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		models   []string
		resolver ModelResolver
		listErr  error
		want     map[string]bool
		wantErr  bool
	}{
		"served models": {
			models:   []string{"chat-model", "summary-model"},
			resolver: &stubResolver{models: map[Feature]string{FeatureChat: "chat-model", FeatureSummarize: "summary-model"}},
			want:     map[string]bool{"chat": true, "summarize": true},
		},
		"unset model": {
			models:   []string{"chat-model"},
			resolver: &stubResolver{models: map[Feature]string{FeatureChat: "chat-model"}},
			want:     map[string]bool{"chat": true, "summarize": false},
		},
		"unserved model": {
			models:   []string{"summary-model"},
			resolver: &stubResolver{models: map[Feature]string{FeatureChat: "missing", FeatureSummarize: "summary-model"}},
			want:     map[string]bool{"chat": false, "summarize": true},
		},
		"no resolver": {
			models: []string{"chat-model"},
			want:   map[string]bool{"chat": false, "summarize": false},
		},
		"settings read fails": {
			models:   []string{"chat-model"},
			resolver: &stubResolver{err: errors.New("settings store unavailable")},
			wantErr:  true,
		},
		"model list fails": {
			listErr:  errors.New("connection refused"),
			resolver: &stubResolver{models: map[Feature]string{FeatureChat: "chat-model"}},
			wantErr:  true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			backend := &stubBackend{name: config.LLMBackendOpenAICompat, models: tc.models, listModelsErr: tc.listErr}
			service := newResolverTestService(t, backend, tc.resolver)

			got, err := service.HasModelsFor(context.Background(), FeatureChat, FeatureSummarize)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got %v", got)
				}

				return
			}
			if err != nil {
				t.Fatalf("HasModelsFor: %v", err)
			}
			if len(got) != len(tc.want) || got["chat"] != tc.want["chat"] || got["summarize"] != tc.want["summarize"] {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// TestListModelsSanitizesTransportErrors pins the privacy rule for the admin
// picker path: the backend list feeds UI flows, so a transport error must
// never carry the endpoint URL (which may hold credentials).
func TestListModelsSanitizesTransportErrors(t *testing.T) {
	t.Parallel()

	backend := &stubBackend{
		name:          config.LLMBackendOpenAICompat,
		listModelsErr: errors.New(`Get "http://user:supersecret@vision-host:8080/v1/models": connection refused`),
	}
	service := newResolverTestService(t, backend, nil)

	models, err := service.ListModels(context.Background())
	if err == nil {
		t.Fatal("expected the transport error to surface")
	}
	if models != nil {
		t.Fatalf("expected no models on error, got %v", models)
	}
	if !errors.Is(err, ErrLlmBackendRequestFailed) {
		t.Fatalf("expected typed backend error, got %v", err)
	}
	assertLLMErrorChainClean(t, err, "supersecret", "vision-host")
}
