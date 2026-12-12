package llmcontext

import (
	"errors"
	"testing"

	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/state"
)

func mustAppend(t testing.TB, store state.ConversationStore, scope state.ConversationScope, msg state.Message) {
	t.Helper()

	if _, err := store.AppendMessage(t.Context(), scope, msg); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
}

func mustSnapshot(t testing.TB, store state.ConversationStore, scope state.ConversationScope) state.ConversationSnapshot {
	t.Helper()

	snapshot, err := store.Snapshot(t.Context(), scope)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	return snapshot
}

// commitSummary reports whether the store accepted the summary; a stale
// rejection is false, any other error fails the test.
func commitSummary(t testing.TB, store state.ConversationStore, scope state.ConversationScope, text string, count int, revision int64) bool {
	t.Helper()

	err := store.SetEarlierSummary(t.Context(), scope, text, count, revision)
	if err != nil && !errors.Is(err, state.ErrStale) {
		t.Fatalf("SetEarlierSummary: %v", err)
	}

	return err == nil
}

func mustBuildReplyContext(t testing.TB, builder *ReplyBuilder, input ReplyInput) llm.ChatReplyContext {
	t.Helper()

	reply, err := builder.BuildReplyContext(t.Context(), input)
	if err != nil {
		t.Fatalf("BuildReplyContext: %v", err)
	}

	return reply
}
