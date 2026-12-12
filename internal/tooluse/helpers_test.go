package tooluse

import (
	"context"
	"errors"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

// The memory backend only fails on a done context, which no test below passes
// to these helpers, so any error is a test failure.

func mustAppend(t testing.TB, store state.ConversationStore, scope state.ConversationScope, msg state.Message) {
	t.Helper()

	if _, err := store.AppendMessage(t.Context(), scope, msg); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
}

func mustSnapshot(t testing.TB, store state.ConversationStore, scope state.ConversationScope) state.ConversationSnapshot {
	t.Helper()

	// The full snapshot is a debugging method of the memory backend, not part
	// of the storage contract.
	reader, ok := store.(interface {
		Snapshot(context.Context, state.ConversationScope) (state.ConversationSnapshot, error)
	})
	if !ok {
		t.Fatalf("store %T has no debug Snapshot", store)
	}
	snapshot, err := reader.Snapshot(t.Context(), scope)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	return snapshot
}

// commitSummary reports whether the store accepted the summary; a stale
// rejection is false, any other error fails the test.
func commitSummary(t testing.TB, store state.ConversationStore, scope state.ConversationScope, text string, through int64, revision int64) bool {
	t.Helper()

	err := store.SetEarlierSummary(t.Context(), scope, state.SummaryCommit{Text: text, FromSeq: 1, ThroughSeq: through, Revision: revision})
	if err != nil && !errors.Is(err, state.ErrStale) {
		t.Fatalf("SetEarlierSummary: %v", err)
	}

	return err == nil
}

func mustRememberSearchURLs(t testing.TB, store state.ConversationStore, scope state.ConversationScope, urls []string) {
	t.Helper()

	if err := store.RememberSearchURLs(t.Context(), scope, urls); err != nil {
		t.Fatalf("RememberSearchURLs: %v", err)
	}
}

func mustSearchURLs(t testing.TB, store state.ConversationStore, scope state.ConversationScope) []string {
	t.Helper()

	urls, err := store.SearchURLs(t.Context(), scope)
	if err != nil {
		t.Fatalf("SearchURLs: %v", err)
	}

	return urls
}
