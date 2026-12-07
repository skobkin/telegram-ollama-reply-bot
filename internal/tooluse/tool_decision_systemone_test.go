package tooluse

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/systemone"
)

// realDecisionRuntime attaches the production System One client to the
// decision tools, against a backend that answers with response.
func realDecisionRuntime(t *testing.T, response string) *Runtime {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(response))
	}))
	t.Cleanup(server.Close)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client, err := systemone.New(systemone.Config{
		BaseURL:          server.URL,
		Timeout:          5 * time.Second,
		MaxResponseBytes: 1 << 20,
		InputBudgetBytes: 96 << 10,
	}, logger)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	runtime := New(
		&stubLLM{},
		memoryConversations(t),
		&stubExtractor{},
		nil,
		&stubActionSender{},
		nil,
		logger,
		Config{MaxIterations: 6, BotIdentity: testBotIdentity},
	)
	runtime.AttachDecisionTools(client)

	return runtime
}

// TestDecisionAssessSerializesTheComputedScore uses a D1 2B score answer
// extracted from an operator experiment, inside a synthetic envelope: the
// tool reports the expected ordinal level, not the reported median (3.0) and
// not a normalized value.
func TestDecisionAssessSerializesTheComputedScore(t *testing.T) {
	runtime := realDecisionRuntime(t, `{"model":"/synthetic/models/d1-2B-Q8_0.gguf","answers":{
		"quality":{"type":"score","score":3.0,"probabilities":{"0":0.02067359002755043,"1":0.08342846983240793,"2":0.29596668649629926,"3":0.40518298942864467,"4":0.19474826421509767},"confidence":0.40518298942864467},
		"relevant":{"type":"noul","noul":0.123456,"confidence":0}
	}}`)

	result, err := runtime.decisionAssess(context.Background(), decisionCallContext("d1-2b"), json.RawMessage(`{
		"state": "A synthetic excerpt.",
		"questions": [
			{"id": "quality", "type": "score", "instructions": "Rate it.", "levels": ["a", "b", "c", "d", "e"]},
			{"id": "relevant", "type": "noul", "instructions": "Is it relevant?"}
		]
	}`))
	if err != nil {
		t.Fatalf("decision_assess: %v", err)
	}

	data, err := json.Marshal(result.Data)
	if err != nil {
		t.Fatalf("result data: %v", err)
	}
	const want = `[{"id":"quality","type":"score","score":2.6699,` +
		`"probabilities":{"0":0.0207,"1":0.0834,"2":0.296,"3":0.4052,"4":0.1947}},` +
		`{"id":"relevant","type":"noul","value":0.1235}]`
	if string(data) != want {
		t.Fatalf("serialized result = %s, want %s", data, want)
	}
}

// TestDecisionChooseKeepsSingleSelectValidation pins decision_choose through
// the production decoding path: a maximum is accepted, anything else is an
// invalid response.
func TestDecisionChooseKeepsSingleSelectValidation(t *testing.T) {
	const args = `{"state":"s","question":"Which?","options":{"bug":"Bug","feature":"Feature"}}`
	response := func(choice string) string {
		return `{"model":"/synthetic/models/d1-2B-Q8_0.gguf","answers":{"decision":{"type":"choice","choice":"` + choice +
			`","probabilities":{"bug":0.2,"feature":0.8},"confidence":0}}}`
	}

	t.Run("maximum accepted", func(t *testing.T) {
		result, err := realDecisionRuntime(t, response("feature")).
			decisionChoose(context.Background(), decisionCallContext("d1-2b"), json.RawMessage(args))
		if err != nil {
			t.Fatalf("decision_choose: %v", err)
		}
		data, err := json.Marshal(result.Data)
		if err != nil {
			t.Fatalf("result data: %v", err)
		}
		if want := `{"selected":"feature","probabilities":{"bug":0.2,"feature":0.8}}`; string(data) != want {
			t.Fatalf("serialized result = %s, want %s", data, want)
		}
	})

	t.Run("non-maximum rejected", func(t *testing.T) {
		_, err := realDecisionRuntime(t, response("bug")).
			decisionChoose(context.Background(), decisionCallContext("d1-2b"), json.RawMessage(args))
		if !errors.Is(err, errDecisionInvalidResponse) {
			t.Fatalf("expected errDecisionInvalidResponse, got %v", err)
		}
	})
}
