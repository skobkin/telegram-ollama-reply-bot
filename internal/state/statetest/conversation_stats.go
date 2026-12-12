package statetest

import (
	"context"
	"errors"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

func conversationStats(t *testing.T, store state.ConversationStore) state.ConversationStats {
	t.Helper()

	got, err := store.Stats(t.Context())
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if got.Streams < 0 || got.Messages < 0 || got.ApproxBytes < 0 || got.StreamEvictions < 0 ||
		got.TrimmedMessages < 0 || got.SummaryCommits < 0 || got.SummaryRejections < 0 {
		t.Fatalf("Stats = %+v, want no negative aggregate", got)
	}

	return got
}

func testStatsAreContentFreeAggregates(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	if got := conversationStats(t, store); got != (state.ConversationStats{}) {
		t.Fatalf("Stats of a new store = %+v, want zero", got)
	}

	first := state.ConversationScope{ChatID: 1}
	second := state.ConversationScope{ChatID: 2, TopicID: 7}
	mustStore(t, store, first, userMsg(1, "one"))
	mustStore(t, store, first, userMsg(2, "two"))
	mustStore(t, store, second, userMsg(3, "three"))

	filled := conversationStats(t, store)
	if filled.Streams != 2 || filled.Messages != 3 || filled.ApproxBytes <= 0 {
		t.Fatalf("Stats after 3 appends to 2 scopes = %+v, want 2 streams, 3 messages and some bytes", filled)
	}

	view := overview(t, store, first)
	if !commit(t, store, first, "sum", view.LastSeq, view.Revision) {
		t.Fatal("a fresh summary commit was rejected")
	}
	if commit(t, store, first, "sum", view.LastSeq, view.Revision) {
		t.Fatal("a commit against a superseded revision was accepted")
	}
	counted := conversationStats(t, store)
	if counted.SummaryCommits != 1 || counted.SummaryRejections != 1 {
		t.Fatalf("Stats after one accepted and one stale commit = %+v", counted)
	}

	// A cancelled context returns its error and changes nothing.
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := store.Stats(cancelled)
	if !errors.Is(err, context.Canceled) || got != (state.ConversationStats{}) {
		t.Fatalf("Stats on a cancelled context = %+v, %v; want zero and context.Canceled", got, err)
	}
	if again := conversationStats(t, store); again != counted {
		t.Fatalf("Stats changed across a cancelled call: %+v, then %+v", counted, again)
	}

	reset(t, store, first)
	afterReset := conversationStats(t, store)
	if afterReset.Streams != 1 || afterReset.Messages != 1 || afterReset.ApproxBytes >= counted.ApproxBytes {
		t.Fatalf("Stats after resetting one scope = %+v (before %+v), want 1 stream, 1 message and fewer bytes", afterReset, counted)
	}
	// A reset is not an eviction, and counters never go back.
	if afterReset.StreamEvictions != 0 || afterReset.SummaryCommits != 1 || afterReset.SummaryRejections != 1 {
		t.Fatalf("Stats counters after a reset = %+v, want them unchanged", afterReset)
	}
}
