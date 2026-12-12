package memory

import (
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

// A snapshot is a copy: neither mutating it nor mutating the message the caller
// appended may reach the stored history. It is memory-specific (a remote store
// copies by serialization), so it lives here, not in the shared suite.
func TestSnapshotIsACopy(t *testing.T) {
	t.Parallel()

	store := newRevisionTestStore()
	scope := state.ConversationScope{ChatID: 1}

	original := state.Message{
		MessageID: 1, Text: "stored", FromID: 1, IsMe: true,
		ReplyTo:   &state.Message{Text: "quoted"},
		Reactions: []state.Reaction{{UserID: 5, Emoji: "👍"}},
	}
	mustAppend(t, store, scope, original)

	// The caller's own message must not alias stored state.
	original.Text = "mutated by the caller"
	original.ReplyTo.Text = "mutated by the caller"
	original.Reactions[0].Emoji = "👎"

	snapshot := mustSnapshot(t, store, scope)
	snapshot.Messages[0].Text = "mutated via snapshot"
	snapshot.Messages[0].ReplyTo.Text = "mutated via snapshot"
	snapshot.Messages[0].Reactions[0].Emoji = "🔥"
	snapshot.Messages = snapshot.Messages[:0]

	again := mustSnapshot(t, store, scope)
	if len(again.Messages) != 1 {
		t.Fatalf("snapshot aliased the stored message list: %d messages", len(again.Messages))
	}
	got := again.Messages[0]
	if got.Text != "stored" || got.ReplyTo == nil || got.ReplyTo.Text != "quoted" ||
		len(got.Reactions) != 1 || got.Reactions[0].Emoji != "👍" {
		t.Fatalf("stored history changed through a copy: %+v", got)
	}
}
