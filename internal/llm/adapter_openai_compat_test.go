package llm

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/support/modelcaps"

	"github.com/sashabaranov/go-openai"
)

func TestOpenAICompatBackendGenerateWithToolsAndImage(t *testing.T) {
	t.Parallel()

	clientCfg := openai.DefaultConfig("")
	clientCfg.BaseURL = "http://openai-compat.test"
	clientCfg.HTTPClient = roundTripDoer(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/chat/completions" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}

		payload := string(body)
		if !strings.Contains(payload, `"model":"chat-model"`) {
			t.Fatalf("request missing model: %s", payload)
		}

		if !strings.Contains(payload, `"tools":[`) {
			t.Fatalf("request missing tools: %s", payload)
		}

		if !strings.Contains(payload, `"tool_calls":[`) {
			t.Fatalf("request missing tool call messages: %s", payload)
		}

		if !strings.Contains(payload, `"image_url"`) {
			t.Fatalf("request missing image input: %s", payload)
		}

		return jsonHTTPResponse(`{
			"id":"chatcmpl-1",
			"object":"chat.completion",
			"created":1,
			"model":"chat-model",
			"choices":[
				{
					"index":0,
					"finish_reason":"tool_calls",
					"message":{
						"role":"assistant",
						"content":"Need to check history",
						"tool_calls":[
							{
								"id":"call_1",
								"type":"function",
								"function":{
									"name":"search_history",
									"arguments":"{\"keywords\":[\"reminder\"],\"match_mode\":\"all\"}"
								}
							}
						]
					}
				}
			],
			"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}
		}`)
	})

	impl := &openAICompatBackend{
		client: openai.NewClientWithConfig(clientCfg),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	resp, err := impl.Generate(context.Background(), Request{
		Feature: FeatureChat,
		Model:   "chat-model",
		Messages: []Message{
			TextMessage(RoleSystem, "system"),
			{
				Role: RoleUser,
				Parts: []Part{
					{Type: PartTypeText, Text: "What is in the screenshot?"},
					{Type: PartTypeImage, MIMEType: "image/jpeg", ImageData: []byte("jpeg")},
				},
			},
			{
				Role: RoleAssistant,
				ToolCalls: []ToolCall{
					{
						ID:        "call_0",
						Name:      "lookup",
						Arguments: json.RawMessage(`{"id":1}`),
					},
				},
			},
		},
		Tools: []ToolDefinition{
			{
				Name:        "search_history",
				Description: "Search history",
				Parameters:  json.RawMessage(`{"type":"object"}`),
			},
		},
	})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}

	if resp.FinishReason != FinishReasonToolCalls {
		t.Fatalf("unexpected finish reason: %s", resp.FinishReason)
	}

	if len(resp.Message.ToolCalls) != 1 {
		t.Fatalf("unexpected tool call count: %d", len(resp.Message.ToolCalls))
	}

	if resp.Message.ToolCalls[0].Name != "search_history" {
		t.Fatalf("unexpected tool call name: %s", resp.Message.ToolCalls[0].Name)
	}
}

func TestNewOpenAICompatBackendUsesInjectedHTTPClient(t *testing.T) {
	t.Parallel()

	var (
		sawRequest         bool
		sawAuthorization   string
		injectedDoerCalled bool
	)

	doer := roundTripDoer(func(r *http.Request) (*http.Response, error) {
		sawRequest = true
		sawAuthorization = r.Header.Get("Authorization")
		injectedDoerCalled = true

		return jsonHTTPResponse(`{
			"id":"chatcmpl-2",
			"object":"chat.completion",
			"created":1,
			"model":"chat-model",
			"choices":[
				{
					"index":0,
					"finish_reason":"stop",
					"message":{"role":"assistant","content":"ok"}
				}
			]
		}`)
	})

	backend := newOpenAICompatBackend(config.OpenAICompatBackendConfig{
		BaseURL:  "http://openai-compat.test",
		APIToken: "TESTTOKEN",
	}, doer, slog.New(slog.NewTextHandler(io.Discard, nil)))

	resp, err := backend.Generate(context.Background(), Request{
		Model:    "chat-model",
		Messages: []Message{TextMessage(RoleUser, "hi")},
	})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}

	if !sawRequest || !injectedDoerCalled {
		t.Fatal("injected HTTP doer was not used")
	}

	if sawAuthorization != "Bearer TESTTOKEN" {
		t.Fatalf("unexpected authorization header: %q", sawAuthorization)
	}

	if resp.Message.Text() != "ok" {
		t.Fatalf("unexpected reply content: %q", resp.Message.Text())
	}
}

func TestOpenAICompatBackendListModelsKeepsCapabilities(t *testing.T) {
	t.Parallel()

	var seen *http.Request

	doer := roundTripDoer(func(r *http.Request) (*http.Response, error) {
		seen = r

		return jsonHTTPResponse(`{"object":"list","data":[
			{"id":"embed","architecture":{"input_modalities":["text"]},"capabilities":{"embeddings":true}},
			{"id":"d1","architecture":{"output_modalities":["decisions"]}},
			{"id":"plain","object":"model"}
		]}`)
	})
	cfg := config.OpenAICompatBackendConfig{BaseURL: "http://openai-compat.test/v1/", APIToken: "tok"}
	adapter := newOpenAICompatBackend(cfg, doer, slog.New(slog.NewTextHandler(io.Discard, nil)))

	models, err := adapter.ListModels(context.Background())
	if err != nil {
		t.Fatalf("list models: %v", err)
	}

	if seen.Method != http.MethodGet || seen.URL.String() != "http://openai-compat.test/v1/models" {
		t.Fatalf("unexpected request: %s %s", seen.Method, seen.URL)
	}

	if got := seen.Header.Get("Authorization"); got != "Bearer tok" {
		t.Fatalf("authorization = %q", got)
	}

	if got, want := modelcaps.Filter(models, modelcaps.Chat), []string{"plain"}; !slices.Equal(got, want) {
		t.Fatalf("chat models = %v, want %v", got, want)
	}

	if got, want := modelcaps.Filter(models, modelcaps.Decisions), []string{"d1", "plain"}; !slices.Equal(got, want) {
		t.Fatalf("decision models = %v, want %v", got, want)
	}
}

func TestOpenAICompatBackendListModelsErrors(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		status int
		body   string
	}{
		"http error":     {http.StatusUnauthorized, `{"error":{"message":"echoed-secret"}}`},
		"not json":       {http.StatusOK, `<html>`},
		"oversized body": {http.StatusOK, `{"data":[],"pad":"` + strings.Repeat("a", maxModelListBytes) + `"}`},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			doer := roundTripDoer(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			cfg := config.OpenAICompatBackendConfig{BaseURL: "http://openai-compat.test"}
			adapter := newOpenAICompatBackend(cfg, doer, slog.New(slog.NewTextHandler(io.Discard, nil)))

			models, err := adapter.ListModels(context.Background())
			if err == nil {
				t.Fatalf("expected an error, got %v", models)
			}

			if strings.Contains(err.Error(), "echoed-secret") {
				t.Fatalf("error echoes the provider body: %v", err)
			}
		})
	}
}

// "Not reported" and "reported as 0" are different facts about the backend's
// prompt cache and stay different (#260).
func TestOpenAICompatBackendReportsCachedPromptTokens(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		details string
		cached  int
		has     bool
	}{
		{"details absent", ``, 0, false},
		{"details null", `,"prompt_tokens_details":null`, 0, false},
		{"zero", `,"prompt_tokens_details":{"cached_tokens":0}`, 0, true},
		{"positive", `,"prompt_tokens_details":{"cached_tokens":9}`, 9, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clientCfg := openai.DefaultConfig("")
			clientCfg.BaseURL = "http://openai-compat.test"
			clientCfg.HTTPClient = roundTripDoer(func(*http.Request) (*http.Response, error) {
				return jsonHTTPResponse(`{"model":"m","choices":[{"message":{"role":"assistant","content":"ok"}}],` +
					`"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18` + tc.details + `}}`)
			})
			impl := &openAICompatBackend{
				client: openai.NewClientWithConfig(clientCfg),
				logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			}

			resp, err := impl.Generate(context.Background(), Request{Feature: FeatureChat, Model: "m"})
			if err != nil {
				t.Fatalf("generate: %v", err)
			}
			if resp.Usage.CachedPromptTokens != tc.cached || resp.Usage.HasCachedPromptTokens != tc.has {
				t.Fatalf("usage = %+v, want cached %d reported %v", resp.Usage, tc.cached, tc.has)
			}
		})
	}
}
