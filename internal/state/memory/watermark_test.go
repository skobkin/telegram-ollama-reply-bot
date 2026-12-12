package memory

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

// The black-box rules of sequence numbers and the summary watermark live in
// the contract suite (statetest, SequenceAndSummaryWatermark). These tests
// cover what only the memory engine can see: byte accounting of the summary.

func TestReactionClearReleasesSummaryBytes(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()
	scope := state.ConversationScope{ChatID: 1}
	mustAppend(t, store, scope, state.Message{Text: "one", FromID: 1, MessageID: 1})
	mustAppend(t, store, scope, state.Message{Text: "two", FromID: 1, MessageID: 2})
	beforeCommit := mustSnapshot(t, store, scope)

	summary := strings.Repeat("s", 1000)
	if !commitSummary(t, store, scope, summary, 2, beforeCommit.Revision) {
		t.Fatal("commit against the current revision must be accepted")
	}
	committed := mustSnapshot(t, store, scope)
	if got := committed.ApproxBytes - beforeCommit.ApproxBytes; got != int64(len(summary)) {
		t.Fatalf("a summary must be charged its length, charged %d", got)
	}

	reaction := state.Reaction{UserID: 99, Name: "Bot", Emoji: "👍"}
	result, err := store.SetBotReaction(t.Context(), scope, 1, reaction)
	if err != nil || result.Status != state.ReactionApplied {
		t.Fatalf("SetBotReaction = %v, %v; want ReactionApplied", result.Status, err)
	}
	cleared := mustSnapshot(t, store, scope)
	if cleared.EarlierSummary != "" || cleared.SummarizedThrough != 0 || cleared.Gap {
		t.Fatalf("a reaction on a covered message must clear the summary state, got through %d gap %v", cleared.SummarizedThrough, cleared.Gap)
	}
	reactionBytes := int64(len(reaction.Name) + len(reaction.Username) + len(reaction.Emoji) + 48)
	if want := committed.ApproxBytes - int64(len(summary)) + reactionBytes; cleared.ApproxBytes != want {
		t.Fatalf("bytes after clear = %d, want %d", cleared.ApproxBytes, want)
	}
}

func TestSummaryOnlyStreamKeepsSummaryBytes(t *testing.T) {
	t.Parallel()

	stores := New(Config{HistoryMaxBytes: 4000}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()
	scope := state.ConversationScope{ChatID: 1}
	mustAppend(t, store, scope, state.Message{Text: "one", FromID: 1, MessageID: 1})
	summary := strings.Repeat("s", 500)
	if !commitSummary(t, store, scope, summary, 1, mustSnapshot(t, store, scope).Revision) {
		t.Fatal("commit against the current revision must be accepted")
	}
	mustAppend(t, store, scope, state.Message{Text: strings.Repeat("huge ", 1000), FromID: 1, MessageID: 2})

	snapshot := mustSnapshot(t, store, scope)
	if len(snapshot.Messages) != 0 || snapshot.EarlierSummary != summary {
		t.Fatalf("want a summary-only stream, got %d messages", len(snapshot.Messages))
	}
	if snapshot.ApproxBytes < int64(len(summary)) {
		t.Fatalf("a summary-only stream must still be charged its summary: %d bytes", snapshot.ApproxBytes)
	}

	conversations := stores.conversations
	conversations.mu.RLock()
	total := conversations.totalBytes
	conversations.mu.RUnlock()
	if total != snapshot.ApproxBytes {
		t.Fatalf("store total %d must equal the only stream's bytes %d", total, snapshot.ApproxBytes)
	}
}
