package memory

import (
	"io"
	"log/slog"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

func newRevisionTestStore() state.ConversationStore {
	return New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil))).Conversations()
}

func TestSummaryCommitRejectedAfterResetAndNewMessages(t *testing.T) {
	t.Parallel()

	store := newRevisionTestStore()
	scope := state.ConversationScope{ChatID: 1}
	mustAppend(t, store, scope, state.Message{Text: "one", FromID: 1})
	rev := mustSnapshot(t, store, scope).Revision

	mustResetChat(t, store, scope.ChatID)
	mustAppend(t, store, scope, state.Message{Text: "fresh", FromID: 1})

	if commitSummary(t, store, scope, "old", 1, rev) {
		t.Fatal("summary commit with a pre-reset revision must be rejected")
	}
	if got := mustSnapshot(t, store, scope).EarlierSummary; got != "" {
		t.Fatalf("expected empty summary, got %q", got)
	}
}

func TestSecondSummaryCommitWithSameRevisionIsRejected(t *testing.T) {
	t.Parallel()

	store := newRevisionTestStore()
	scope := state.ConversationScope{ChatID: 1}
	mustAppend(t, store, scope, state.Message{Text: "one", FromID: 1})
	rev := mustSnapshot(t, store, scope).Revision

	if !commitSummary(t, store, scope, "first", 1, rev) {
		t.Fatal("first commit must succeed")
	}
	if commitSummary(t, store, scope, "second", 1, rev) {
		t.Fatal("second commit with the same revision must be rejected")
	}
	if got := mustSnapshot(t, store, scope).EarlierSummary; got != "first" {
		t.Fatalf("expected first summary to stay, got %q", got)
	}
}

func TestAppendDoesNotChangeRevision(t *testing.T) {
	t.Parallel()

	store := newRevisionTestStore()
	scope := state.ConversationScope{ChatID: 1}
	mustAppend(t, store, scope, state.Message{Text: "one", FromID: 1})
	before := mustSnapshot(t, store, scope).Revision

	mustAppend(t, store, scope, state.Message{Text: "two", FromID: 1})

	if after := mustSnapshot(t, store, scope).Revision; after != before {
		t.Fatalf("append changed revision: %d -> %d", before, after)
	}
}

func TestRevisionUniqueAcrossStreams(t *testing.T) {
	t.Parallel()

	store := newRevisionTestStore()
	seen := map[int64]int64{}
	for chatID := int64(1); chatID <= 20; chatID++ {
		scope := state.ConversationScope{ChatID: chatID}
		mustAppend(t, store, scope, state.Message{Text: "x", FromID: 1})
		rev := mustSnapshot(t, store, scope).Revision
		if rev == 0 {
			t.Fatalf("chat %d: revision 0 is reserved for missing streams", chatID)
		}
		if prev, dup := seen[rev]; dup {
			t.Fatalf("chat %d reuses revision %d of chat %d", chatID, rev, prev)
		}
		seen[rev] = chatID
	}
}

func TestMissingStreamSnapshotHasRevisionZero(t *testing.T) {
	t.Parallel()

	store := newRevisionTestStore()
	if rev := mustSnapshot(t, store, state.ConversationScope{ChatID: 99}).Revision; rev != 0 {
		t.Fatalf("expected revision 0 for a missing stream, got %d", rev)
	}
}
