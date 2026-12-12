package tooluse

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"telegram-ollama-reply-bot/internal/execution"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/state"
)

// restartingHistory is a store whose Search sees a restarted backend: it
// fails the caller's epoch pin, as the remote client does, and returns the
// error.
type restartingHistory struct {
	state.ConversationStore
}

func (restartingHistory) Search(ctx context.Context, _ state.ConversationScope, _ state.HistorySearchQuery) (state.SearchResult, error) {
	state.EpochPinFrom(ctx).Fail(state.ErrEpochChanged)

	return state.SearchResult{}, state.ErrEpochChanged
}

func searchCall(id string) llm.ToolCall {
	return llm.ToolCall{ID: id, Name: "search_history", Arguments: json.RawMessage(`{"keywords":["x"]}`)}
}

// After the history backend restarted under a run, nothing more happens: no
// side-effecting tool runs and no further generation request is made, whether
// the model asked for the tool in the same batch or in its next response. The
// run ends with the pin's error and keeps its records.
func TestToolLoopStopsWhenEpochPinFails(t *testing.T) {
	t.Parallel()

	side := llm.ToolCall{ID: "side", Name: "side_effect", Arguments: json.RawMessage(`{}`)}
	for _, tc := range []struct {
		name      string
		responses []llm.Response
	}{
		{
			name:      "same response",
			responses: []llm.Response{{Message: llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{searchCall("search"), side}}}},
		},
		{
			name: "next response",
			responses: []llm.Response{
				{Message: llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{searchCall("search")}}},
				{Message: llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{side}}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runtime, model := restrictedRuntime(t, &stubActionSender{})
			runtime.history = restartingHistory{ConversationStore: runtime.history}
			var invoked atomic.Int32
			runtime.registry.Register(Definition{Name: "side_effect", SideEffecting: true, Handler: func(context.Context, CallContext, json.RawMessage) (toolResult, error) {
				invoked.Add(1)

				return toolResult{Status: execution.StatusOK}, nil
			}})
			model.responses = tc.responses
			model.responses[0].Usage = llm.TokenUsage{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5}

			ctx, pin := state.WithEpochPin(t.Context())
			result, err := runtime.ReplyWithTools(ctx, ChatRequest{Scope: state.ConversationScope{ChatID: 1}})

			if !errors.Is(err, state.ErrEpochChanged) || !errors.Is(pin.Err(), state.ErrEpochChanged) {
				t.Fatalf("err = %v, pin err = %v; want ErrEpochChanged", err, pin.Err())
			}
			if invoked.Load() != 0 {
				t.Fatal("a side-effecting tool ran after the history backend restarted")
			}
			if model.buildCount != 1 || len(model.generateModels) != 1 {
				t.Fatalf("builds=%d generations=%d, want exactly the first", model.buildCount, len(model.generateModels))
			}
			if len(result.ToolCalls) != 1 || result.ToolCalls[0].Name != "search_history" {
				t.Fatalf("records = %+v, want the search call only", result.ToolCalls)
			}
			if result.Usage == nil || result.Usage.TotalTokens != 5 {
				t.Fatalf("usage = %+v, want the first generation's usage kept", result.Usage)
			}
		})
	}
}

// A pin that already failed before the run stops it before any generation.
func TestToolLoopDoesNotStartOnFailedEpochPin(t *testing.T) {
	t.Parallel()

	runtime, model := restrictedRuntime(t, &stubActionSender{})
	ctx, pin := state.WithEpochPin(t.Context())
	pin.Fail(state.ErrEpochChanged)

	if _, err := runtime.ReplyWithTools(ctx, ChatRequest{Scope: state.ConversationScope{ChatID: 1}}); !errors.Is(err, state.ErrEpochChanged) {
		t.Fatalf("err = %v, want ErrEpochChanged", err)
	}
	if model.buildCount != 0 {
		t.Fatalf("builds = %d, want none", model.buildCount)
	}
}
