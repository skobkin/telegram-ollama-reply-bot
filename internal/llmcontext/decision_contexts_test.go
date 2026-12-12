package llmcontext

import (
	"context"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

type contextTag struct{}

// ctxTailStore records the tag of the context ReadTail ran under.
type ctxTailStore struct {
	tailStore
	readTag any
}

func (s *ctxTailStore) ReadTail(ctx context.Context, scope state.ConversationScope, q state.TailQuery) (state.Tail, error) {
	s.readTag = ctx.Value(contextTag{})

	return s.tailStore.ReadTail(ctx, scope, q)
}

// The store read of a decision runs under the read context and the hydration
// under its own: a proactive decision bounds the read with the engine's short
// read timeout and recognizes images on the operation's recognition deadline.
func TestDecisionHistoryReadsAndHydratesUnderTheirOwnContexts(t *testing.T) {
	store := &ctxTailStore{tailStore: tailStore{snapshot: state.ConversationSnapshot{
		Messages: []state.Message{{Text: "one"}, {Text: "two"}},
	}}}
	var hydrateTag any
	builder := NewReplyBuilder(store, func(ctx context.Context, messages []state.Message, _ ImageRecognition) []state.Message {
		hydrateTag = ctx.Value(contextTag{})

		return messages
	})

	readCtx := context.WithValue(t.Context(), contextTag{}, "read")
	hydrationCtx := context.WithValue(t.Context(), contextTag{}, "hydration")
	if _, _, err := builder.DecisionHistory(readCtx, hydrationCtx, state.ConversationScope{ChatID: 1}, Window{}, 0, ImageRecognition{}); err != nil {
		t.Fatal(err)
	}
	if store.readTag != "read" || hydrateTag != "hydration" {
		t.Fatalf("store read under %v, hydration under %v; want read, hydration", store.readTag, hydrateTag)
	}
}
