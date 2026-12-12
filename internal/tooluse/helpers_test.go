package tooluse

import (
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
