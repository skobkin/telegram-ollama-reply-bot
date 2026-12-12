package memory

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

func mustSearch(t testing.TB, store state.ConversationStore, scope state.ConversationScope, query state.HistorySearchQuery) []state.HistorySearchMatch {
	t.Helper()

	matches, err := store.Search(t.Context(), scope, query)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}

	return matches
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

// reactionResolved reports whether SetMessageReactions settled the update
// (applied or stale) as opposed to missing its target. It fails the test on
// the test goroutine only; goroutines started by a test use
// applyReactionFromGoroutine.
func reactionResolved(t testing.TB, store state.ConversationStore, chatID int64, messageID int, userID, updateSeq int64, reactions []state.Reaction) bool {
	t.Helper()

	result, err := store.SetMessageReactions(t.Context(), chatID, messageID, userID, updateSeq, reactions)
	if err != nil {
		t.Fatalf("SetMessageReactions: %v", err)
	}

	return result.Resolved()
}

// applyReactionFromGoroutine sends a reaction update from a goroutine other
// than the test's own: FailNow must not run off the test goroutine, so a store
// error is reported with Errorf. The resolution status is not needed there.
func applyReactionFromGoroutine(t testing.TB, store state.ConversationStore, chatID int64, messageID int, userID, updateSeq int64, reactions []state.Reaction) {
	t.Helper()

	if _, err := store.SetMessageReactions(t.Context(), chatID, messageID, userID, updateSeq, reactions); err != nil {
		t.Errorf("SetMessageReactions: %v", err)
	}
}

func botReactionResolved(t testing.TB, store state.ConversationStore, scope state.ConversationScope, messageID int, reaction state.Reaction) bool {
	t.Helper()

	result, err := store.SetBotReaction(t.Context(), scope, messageID, reaction)
	if err != nil {
		t.Fatalf("SetBotReaction: %v", err)
	}

	return result.Resolved()
}

// applyBotReactionFromGoroutine is applyReactionFromGoroutine for SetBotReaction.
func applyBotReactionFromGoroutine(t testing.TB, store state.ConversationStore, scope state.ConversationScope, messageID int, reaction state.Reaction) {
	t.Helper()

	if _, err := store.SetBotReaction(t.Context(), scope, messageID, reaction); err != nil {
		t.Errorf("SetBotReaction: %v", err)
	}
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

func mustResetChat(t testing.TB, store state.ConversationStore, chatID int64) {
	t.Helper()

	if err := store.ResetChat(t.Context(), chatID); err != nil {
		t.Fatalf("ResetChat: %v", err)
	}
}

func mustReset(t testing.TB, store state.ConversationStore, scope state.ConversationScope) {
	t.Helper()

	if err := store.Reset(t.Context(), scope); err != nil {
		t.Fatalf("Reset: %v", err)
	}
}
