package llmcontext

import (
	"context"
	"errors"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

type snapshotStore struct {
	state.ConversationStore
	snapshot state.ConversationSnapshot
	calls    int
	scope    state.ConversationScope
	err      error
}

func (s *snapshotStore) Snapshot(_ context.Context, scope state.ConversationScope) (state.ConversationSnapshot, error) {
	s.calls++
	s.scope = scope
	if s.err != nil {
		return state.ConversationSnapshot{}, s.err
	}

	return s.snapshot, nil
}

func TestReplyMetadataUsesExactContextSnapshot(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	store := &snapshotStore{snapshot: state.ConversationSnapshot{EarlierSummary: "earlier", SummaryMessageCount: 2}}
	for i := 0; i < 5; i++ {
		store.snapshot.Messages = append(store.snapshot.Messages, state.Message{MessageID: i + 1, Text: "retained", CreatedAt: start.Add(time.Duration(i) * time.Hour)})
	}
	builder := NewReplyBuilder(store, func(_ context.Context, messages []state.Message, _ ImageRecognition) []state.Message { return messages })
	scope := state.ConversationScope{ChatID: 10, TopicID: 7}
	reply := mustBuildReplyContext(t, builder, ReplyInput{Scope: scope, CurrentMessage: state.Message{Text: "trigger"}, Window: Window{Recent: 2, SummaryTail: 1}})
	metadata := reply.RetainedHistory
	if store.calls != 1 || store.scope != scope || metadata == nil || metadata.RetainedMessages != 5 || len(reply.History) != 1 || !metadata.OldestMessageAt.Equal(start) || !metadata.NewestMessageAt.Equal(start.Add(4*time.Hour)) || reply.EarlierSummary != "earlier" {
		t.Fatalf("reply=%+v metadata=%+v calls=%d", reply, metadata, store.calls)
	}
	store.snapshot.Messages = nil
	if metadata.RetainedMessages != 5 || len(reply.History) != 1 {
		t.Fatal("captured context changed with store")
	}
}

func TestReplyContextReturnsSnapshotError(t *testing.T) {
	t.Parallel()

	store := &snapshotStore{err: state.ErrUnavailable}
	hydrated := false
	builder := NewReplyBuilder(store, func(_ context.Context, messages []state.Message, _ ImageRecognition) []state.Message {
		hydrated = true

		return messages
	})

	reply, err := builder.BuildReplyContext(t.Context(), ReplyInput{Scope: state.ConversationScope{ChatID: 1}, Window: Window{Recent: 2, SummaryTail: 1}})
	if !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("BuildReplyContext error = %v, want ErrUnavailable", err)
	}
	if len(reply.History) != 0 || reply.RetainedHistory != nil || reply.SystemHint != "" {
		t.Fatalf("BuildReplyContext returned a context with an error: %+v", reply)
	}

	messages, summary, err := builder.DecisionHistory(t.Context(), t.Context(), state.ConversationScope{ChatID: 1}, Window{Recent: 2, SummaryTail: 1}, 0, ImageRecognition{})
	if !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("DecisionHistory error = %v, want ErrUnavailable", err)
	}
	if messages != nil || summary != "" {
		t.Fatalf("DecisionHistory returned data with an error: %v %q", messages, summary)
	}
	if hydrated {
		t.Fatal("history was hydrated although it could not be read")
	}
}

func TestRetainedMetadataEmptyMissingAndOutOfOrderTimes(t *testing.T) {
	now := time.Now().UTC()
	empty := retainedMetadata(nil)
	if empty.RetainedMessages != 0 || !empty.OldestMessageAt.IsZero() {
		t.Fatal(empty)
	}
	partial := retainedMetadata([]state.Message{{CreatedAt: now}, {}})
	if partial.RetainedMessages != 2 || !partial.OldestMessageAt.IsZero() || !partial.NewestMessageAt.IsZero() {
		t.Fatal(partial)
	}
	unordered := retainedMetadata([]state.Message{{CreatedAt: now}, {CreatedAt: now.Add(-time.Hour)}})
	if !unordered.OldestMessageAt.Equal(now.Add(-time.Hour)) || !unordered.NewestMessageAt.Equal(now) {
		t.Fatal(unordered)
	}
}
