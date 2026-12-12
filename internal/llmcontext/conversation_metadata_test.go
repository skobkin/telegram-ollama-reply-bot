package llmcontext

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/memory"
)

// tailStore serves one fixed history through ReadTail. It selects the tail
// with the rule every backend shares (state.ConversationSnapshot.TailStart) and
// reports retained as the retained metadata, as is.
type tailStore struct {
	state.ConversationStore
	snapshot state.ConversationSnapshot
	retained state.RetainedInfo
	calls    int
	scope    state.ConversationScope
	query    state.TailQuery
	err      error
}

func (s *tailStore) ReadTail(_ context.Context, scope state.ConversationScope, q state.TailQuery) (state.Tail, error) {
	s.calls++
	s.scope = scope
	s.query = q
	if s.err != nil {
		return state.Tail{}, s.err
	}

	start := s.snapshot.TailStart(q)

	return state.Tail{
		Overview: state.Overview{
			Retained:          s.retained,
			HasSummary:        s.snapshot.EarlierSummary != "",
			SummarizedThrough: s.snapshot.SummarizedThrough,
		},
		Summary:  s.snapshot.EarlierSummary,
		Messages: slices.Clone(s.snapshot.Messages[start:]),
	}, nil
}

func TestReplyMetadataUsesExactContextSnapshot(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	store := &tailStore{
		snapshot: state.ConversationSnapshot{EarlierSummary: "earlier", SummarizedThrough: 2},
		retained: state.RetainedInfo{Count: 5, Oldest: start, Newest: start.Add(4 * time.Hour)},
	}
	for i := 0; i < 5; i++ {
		store.snapshot.Messages = append(store.snapshot.Messages, state.Message{MessageID: i + 1, Seq: int64(i + 1), Text: "retained", CreatedAt: start.Add(time.Duration(i) * time.Hour)})
	}
	builder := NewReplyBuilder(store, func(_ context.Context, messages []state.Message, _ ImageRecognition) []state.Message { return messages })
	scope := state.ConversationScope{ChatID: 10, TopicID: 7}
	reply := mustBuildReplyContext(t, builder, ReplyInput{Scope: scope, CurrentMessage: state.Message{Text: "trigger"}, Window: Window{Recent: 2, SummaryTail: 1}})
	metadata := reply.RetainedHistory
	if store.query != (state.TailQuery{RecentLimit: 2, SummaryTailLimit: 1}) {
		t.Fatalf("tail query = %+v, want the builder's limits", store.query)
	}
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

	store := &tailStore{err: state.ErrUnavailable}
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

// TestReplyMetadataRendersStoreRetainedInfo proves the retained metadata of
// the reply context is the store's: an empty scope has no bounds, bounds are
// the earliest and latest time whatever the order, and a store that cannot
// assert bounds (a message without a time) yields none.
func TestReplyMetadataRendersStoreRetainedInfo(t *testing.T) {
	t.Parallel()

	identity := func(_ context.Context, messages []state.Message, _ ImageRecognition) []state.Message { return messages }
	store := memory.New(memory.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil))).Conversations()
	builder := NewReplyBuilder(store, identity)
	scope := state.ConversationScope{ChatID: 1}

	empty := mustBuildReplyContext(t, builder, ReplyInput{Scope: scope, Window: Window{Recent: 2, SummaryTail: 1}}).RetainedHistory
	if empty == nil || empty.RetainedMessages != 0 || !empty.OldestMessageAt.IsZero() || !empty.NewestMessageAt.IsZero() {
		t.Fatalf("empty scope metadata = %+v, want no messages and no bounds", empty)
	}

	now := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	for i, at := range []time.Time{now, now.Add(-time.Hour), now.Add(-30 * time.Minute)} {
		mustAppend(t, store, scope, state.Message{MessageID: i + 1, Text: "m", CreatedAt: at})
	}
	unordered := mustBuildReplyContext(t, builder, ReplyInput{Scope: scope, Window: Window{Recent: 2, SummaryTail: 1}}).RetainedHistory
	if unordered.RetainedMessages != 3 || !unordered.OldestMessageAt.Equal(now.Add(-time.Hour)) || !unordered.NewestMessageAt.Equal(now) {
		t.Fatalf("out-of-order metadata = %+v, want 3 messages %v..%v", unordered, now.Add(-time.Hour), now)
	}

	missing := &tailStore{
		snapshot: state.ConversationSnapshot{Messages: []state.Message{{Seq: 1, CreatedAt: now}, {Seq: 2}}},
		retained: state.RetainedInfo{Count: 2},
	}
	partial := mustBuildReplyContext(t, NewReplyBuilder(missing, identity), ReplyInput{Scope: scope, Window: Window{Recent: 2, SummaryTail: 1}}).RetainedHistory
	if partial.RetainedMessages != 2 || !partial.OldestMessageAt.IsZero() || !partial.NewestMessageAt.IsZero() {
		t.Fatalf("metadata without bounds = %+v, want 2 messages and no bounds", partial)
	}
}

// The decision cap is part of the store read, so the daemon never sends more
// than the decision keeps; a window of 0 (whole history) is capped as well.
func TestDecisionHistoryCapsTheStoreRead(t *testing.T) {
	cases := []struct {
		name   string
		window Window
		limit  int
		want   state.TailQuery
	}{
		{name: "cap below window", window: Window{Recent: 15, SummaryTail: 25}, limit: 10, want: state.TailQuery{RecentLimit: 10, SummaryTailLimit: 10}},
		{name: "window below cap", window: Window{Recent: 5, SummaryTail: 15}, limit: 10, want: state.TailQuery{RecentLimit: 5, SummaryTailLimit: 10}},
		{name: "whole history window", window: Window{}, limit: 10, want: state.TailQuery{RecentLimit: 10, SummaryTailLimit: 10}},
		{name: "no cap", window: Window{Recent: 15, SummaryTail: 25}, limit: 0, want: state.TailQuery{RecentLimit: 15, SummaryTailLimit: 25}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := &tailStore{}
			builder := NewReplyBuilder(store, func(_ context.Context, msgs []state.Message, _ ImageRecognition) []state.Message { return msgs })
			if _, _, err := builder.DecisionHistory(t.Context(), t.Context(), state.ConversationScope{ChatID: 1}, tc.window, tc.limit, ImageRecognition{}); err != nil {
				t.Fatalf("DecisionHistory: %v", err)
			}
			if store.query != tc.want {
				t.Fatalf("query = %+v, want %+v", store.query, tc.want)
			}
		})
	}
}
