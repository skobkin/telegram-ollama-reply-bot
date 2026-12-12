package tooluse

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/systemone"
)

// toolCallThenText scripts two tool-call responses and a final text one.
func toolCallThenText() []llm.Response {
	call := llm.Response{Message: llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{
		{ID: "call-1", Name: "get_current_time", Arguments: json.RawMessage(`{}`)},
	}}}

	return []llm.Response{call, call, {Message: llm.TextMessage(llm.RoleAssistant, "done")}}
}

func newMetricsRuntime(t *testing.T, generator llmService) *Runtime {
	t.Helper()

	return New(
		generator,
		memoryConversations(t),
		&stubExtractor{},
		nil,
		&stubActionSender{},
		nil,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		Config{BotIdentity: testBotIdentity},
	)
}

func metricsChatRequest(proactive bool) ChatRequest {
	return ChatRequest{
		Scope:          state.ConversationScope{ChatID: 1},
		PromptScope:    llm.PromptScope{ChatID: 1},
		ReplyContext:   llm.ChatReplyContext{UserMessage: llm.TextMessage(llm.RoleUser, "what time is it?")},
		RequestMessage: state.Message{FromID: 11},
		Proactive:      proactive,
		SilentErrors:   proactive,
	}
}

// The loop stamps each request with its iteration and the turn's origin: the
// metrics derive chat versus tool_turn and explicit versus proactive from them.
func TestRuntimeStampsIterationAndOriginOnEveryRequest(t *testing.T) {
	for name, tc := range map[string]struct {
		proactive bool
		want      llm.Origin
	}{
		"explicit turn":  {false, llm.OriginExplicit},
		"proactive turn": {true, llm.OriginProactive},
	} {
		t.Run(name, func(t *testing.T) {
			stub := &stubLLM{responses: toolCallThenText()}
			if _, err := newMetricsRuntime(t, stub).ReplyWithTools(context.Background(), metricsChatRequest(tc.proactive)); err != nil {
				t.Fatalf("ReplyWithTools: %v", err)
			}

			if len(stub.generateReqs) != 3 {
				t.Fatalf("requests = %d, want 3", len(stub.generateReqs))
			}
			for i, req := range stub.generateReqs {
				if req.Iteration != i || req.Origin != tc.want || req.Feature != llm.FeatureChat {
					t.Fatalf("request %d: iteration=%d origin=%q feature=%q", i, req.Iteration, req.Origin, req.Feature)
				}
			}
		})
	}
}

type metricsDoer func(*http.Request) (*http.Response, error)

func (f metricsDoer) Do(req *http.Request) (*http.Response, error) { return f(req) }

// serviceGenerator builds requests like stubLLM but sends them through a REAL
// llm.Service, so the rows below are produced by the production
// instrumentation, not by a test double.
type serviceGenerator struct {
	stubLLM
	service *llm.Service
}

func (g *serviceGenerator) Generate(ctx context.Context, req llm.Request) (llm.Response, error) {
	return g.service.Generate(ctx, req)
}

func newServiceGenerator(t *testing.T, collector *statistics.Collector) *serviceGenerator {
	t.Helper()

	completions := []string{
		`{"model":"chat-model","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"get_current_time","arguments":"{}"}}]}}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`,
		`{"model":"chat-model","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"done"}}],"usage":{"prompt_tokens":20,"completion_tokens":3,"total_tokens":23}}`,
	}
	calls := 0
	doer := metricsDoer(func(*http.Request) (*http.Response, error) {
		body := completions[min(calls, len(completions)-1)]
		calls++

		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})
	cfg := config.LLMConfig{}
	cfg.Backends.OpenAICompat = config.OpenAICompatBackendConfig{BaseURL: "http://llm.invalid/v1", APIToken: "token"}
	service, err := llm.NewService(cfg, nil, nil, doer, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	service.SetObserver(collector)

	return &serviceGenerator{service: service}
}

// Every request of a real tool-loop turn produces a RECORDED row: first
// request chat, later ones tool_turn, under the turn's origin.
func TestToolLoopRequestsAreRecordedAsChatThenToolTurn(t *testing.T) {
	for name, tc := range map[string]struct {
		proactive bool
		origin    string
	}{
		"explicit turn":  {false, "explicit"},
		"proactive turn": {true, "proactive"},
	} {
		t.Run(name, func(t *testing.T) {
			collector := statistics.NewCollector(statistics.Config{})
			generator := newServiceGenerator(t, collector)
			// The stub builder supplies the model name the way the bot's turn
			// configuration does.
			runtime := newMetricsRuntime(t, generator)

			req := metricsChatRequest(tc.proactive)
			req.TurnConfig.GenerationModel = "chat-model"
			if _, err := runtime.ReplyWithTools(context.Background(), req); err != nil {
				t.Fatalf("ReplyWithTools: %v", err)
			}

			snap := collector.LLMSnapshot(statistics.LLMFilter{})
			got := map[string]uint64{}
			for _, row := range snap.Rows {
				if row.Origin != tc.origin || row.Model == nil || *row.Model != "chat-model" {
					t.Fatalf("unexpected row %+v", row)
				}
				got[row.Kind] = row.Requests
			}
			if len(got) != 2 || got["chat"] != 1 || got["tool_turn"] != 1 {
				t.Fatalf("rows by kind = %v", got)
			}
			if snap.Totals.Tokens.UsageRequests != 2 {
				t.Fatalf("usage requests = %d", snap.Totals.Tokens.UsageRequests)
			}
		})
	}
}

// originRecordingClient reports the origin the decision tool put on the
// context of its System One request.
type originRecordingClient struct {
	origins []llm.Origin
}

func (c *originRecordingClient) Evaluate(ctx context.Context, _ systemone.Request) (map[string]systemone.Answer, error) {
	c.origins = append(c.origins, llm.OriginFromContext(ctx, "unset"))

	return map[string]systemone.Answer{
		decisionChooseQuestionID: {Type: systemone.TypeChoice, Choice: "a", Probabilities: map[string]float64{"a": 0.6, "b": 0.4}},
	}, nil
}

// A decision made by a tool belongs to the turn that made it.
func TestDecisionToolCarriesTheTurnOriginOnTheContext(t *testing.T) {
	client := &originRecordingClient{}
	runtime := newMetricsRuntime(t, &stubLLM{})
	runtime.AttachDecisionTools(client)

	args := json.RawMessage(`{"state":"s","question":"q","options":{"a":"A","b":"B"}}`)
	for _, proactive := range []bool{false, true} {
		callCtx := CallContext{run: &runState{systemOneModel: "decision-model", proactive: proactive}}
		if _, err := runtime.decisionChoose(context.Background(), callCtx, args); err != nil {
			t.Fatalf("decision_choose: %v", err)
		}
	}

	if len(client.origins) != 2 || client.origins[0] != llm.OriginExplicit || client.origins[1] != llm.OriginProactive {
		t.Fatalf("origins = %v", client.origins)
	}
}
