package bot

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

// reactionResolved reports whether SetMessageReactions settled the update
// (applied or stale) as opposed to missing its target.
func reactionResolved(t testing.TB, store state.ConversationStore, chatID int64, messageID int, userID, updateSeq int64, reactions []state.Reaction) bool {
	t.Helper()

	result, err := store.SetMessageReactions(t.Context(), chatID, messageID, userID, updateSeq, reactions)
	if err != nil {
		t.Fatalf("SetMessageReactions: %v", err)
	}

	return result.Resolved()
}

func botReactionResolved(t testing.TB, store state.ConversationStore, scope state.ConversationScope, messageID int, reaction state.Reaction) bool {
	t.Helper()

	result, err := store.SetBotReaction(t.Context(), scope, messageID, reaction)
	if err != nil {
		t.Fatalf("SetBotReaction: %v", err)
	}

	return result.Resolved()
}
