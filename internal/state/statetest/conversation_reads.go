package statetest

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

func overview(t *testing.T, store state.ConversationStore, scope state.ConversationScope) state.Overview {
	t.Helper()

	got, err := store.Overview(t.Context(), scope)
	if err != nil {
		t.Fatalf("Overview(scope %+v): %v", scope, err)
	}

	return got
}

func readTail(t *testing.T, store state.ConversationStore, scope state.ConversationScope, q state.TailQuery) state.Tail {
	t.Helper()

	got, err := store.ReadTail(t.Context(), scope, q)
	if err != nil {
		t.Fatalf("ReadTail(scope %+v, %+v): %v", scope, q, err)
	}

	return got
}

func readRange(t *testing.T, store state.ConversationStore, scope state.ConversationScope, afterSeq int64, limit int) state.Range {
	t.Helper()

	got, err := store.ReadRange(t.Context(), scope, afterSeq, limit)
	if err != nil {
		t.Fatalf("ReadRange(scope %+v, after %d, limit %d): %v", scope, afterSeq, limit, err)
	}

	return got
}

// appendN stores n user messages with IDs and texts m1..mn.
func appendN(t *testing.T, store state.ConversationStore, scope state.ConversationScope, n int) {
	t.Helper()

	for id := 1; id <= n; id++ {
		mustStore(t, store, scope, userMsg(id, fmt.Sprintf("m%d", id)))
	}
}

func requireSeqs(t *testing.T, what string, messages []state.Message, want ...int64) {
	t.Helper()

	if got := seqs(messages); !slices.Equal(got, want) {
		t.Fatalf("%s seqs = %v, want %v", what, got, want)
	}
}

// requireOverview checks every overview field except the retained time bounds
// and requires the revision to match a full read of the same state.
func requireOverview(t *testing.T, store state.ConversationStore, scope state.ConversationScope, got state.Overview, want state.Overview) {
	t.Helper()

	want.Revision = readAll(t, store, scope).Revision
	got.Retained.Oldest, got.Retained.Newest = time.Time{}, time.Time{}
	if got != want {
		t.Fatalf("overview = %+v, want %+v", got, want)
	}
}

// requireSummaryText checks the summary text a tail or range read carries.
func requireSummaryText(t *testing.T, what, got, want string) {
	t.Helper()

	if got != want {
		t.Fatalf("%s summary = %q, want %q", what, got, want)
	}
}

func testTailWithoutSummary(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	scope := state.ConversationScope{ChatID: 1}
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	// Out of order on purpose: the bounds are the minimum and maximum time,
	// not the first and last message.
	offsets := []time.Duration{2 * time.Hour, 4 * time.Hour, 0, 3 * time.Hour, time.Hour}
	for i, offset := range offsets {
		msg := userMsg(i+1, fmt.Sprintf("m%d", i+1))
		msg.CreatedAt = base.Add(offset)
		mustStore(t, store, scope, msg)
	}

	tail := readTail(t, store, scope, state.TailQuery{RecentLimit: 2, SummaryTailLimit: 1})
	requireSeqs(t, "tail", tail.Messages, 4, 5)
	requireSummaryText(t, "tail without a summary", tail.Summary, "")
	if tail.Messages[0].Text != "m4" || tail.Messages[1].Text != "m5" {
		t.Fatalf("tail texts = %q, %q, want m4, m5", tail.Messages[0].Text, tail.Messages[1].Text)
	}
	want := state.Overview{Retained: state.RetainedInfo{Count: 5}, Unsummarized: 5, FirstSeq: 1, LastSeq: 5}
	requireOverview(t, store, scope, tail.Overview, want)
	if !tail.Retained.Oldest.Equal(base) || !tail.Retained.Newest.Equal(base.Add(4*time.Hour)) {
		t.Fatalf("retained bounds = %v..%v, want %v..%v", tail.Retained.Oldest, tail.Retained.Newest, base, base.Add(4*time.Hour))
	}
	if got := overview(t, store, scope); got != tail.Overview {
		t.Fatalf("Overview = %+v, want the tail's overview %+v", got, tail.Overview)
	}

	// A tail is a copy: changing it changes nothing stored.
	tail.Messages[0].Text = "changed"
	if got := readTail(t, store, scope, state.TailQuery{RecentLimit: 2}); got.Messages[0].Text != "m4" {
		t.Fatalf("a changed tail leaked into the store: %q", got.Messages[0].Text)
	}

	// A limit beyond the retained count returns everything.
	requireSeqs(t, "wide tail", readTail(t, store, scope, state.TailQuery{RecentLimit: 50}).Messages, 1, 2, 3, 4, 5)
}

func testTailAfterSummary(t *testing.T, newStore Factory) {
	t.Run("WatermarkInsideRetainedRun", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 1}
		appendN(t, store, scope, 6)
		if !commitRange(t, store, scope, "first three", 1, 3, readAll(t, store, scope).Revision) {
			t.Fatal("commit against the current revision must be accepted")
		}

		// RecentLimit applies only without a summary.
		tail := readTail(t, store, scope, state.TailQuery{RecentLimit: 1, SummaryTailLimit: 10})
		requireSeqs(t, "tail", tail.Messages, 4, 5, 6)
		want := state.Overview{Retained: state.RetainedInfo{Count: 6}, HasSummary: true, SummarizedThrough: 3, Unsummarized: 3, FirstSeq: 1, LastSeq: 6}
		requireOverview(t, store, scope, tail.Overview, want)
		requireSummaryText(t, "tail", tail.Summary, "first three")
		if got := overview(t, store, scope); got != tail.Overview {
			t.Fatalf("Overview = %+v, want the tail's overview %+v", got, tail.Overview)
		}
	})

	t.Run("WatermarkAtNewestMessage", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 1}
		appendN(t, store, scope, 3)
		if !commitRange(t, store, scope, "all", 1, 3, readAll(t, store, scope).Revision) {
			t.Fatal("commit against the current revision must be accepted")
		}

		tail := readTail(t, store, scope, state.TailQuery{RecentLimit: 2, SummaryTailLimit: 2})
		if len(tail.Messages) != 0 {
			t.Fatalf("a fully covered history must have an empty tail, got seqs %v", seqs(tail.Messages))
		}
		want := state.Overview{Retained: state.RetainedInfo{Count: 3}, HasSummary: true, SummarizedThrough: 3, FirstSeq: 1, LastSeq: 3}
		requireOverview(t, store, scope, tail.Overview, want)
		requireSummaryText(t, "tail", tail.Summary, "all")
		// A summary is carried even when no uncovered message remains to read.
		requireSummaryText(t, "range past the end", readRange(t, store, scope, 3, 10).Summary, "all")
	})

	t.Run("WatermarkBeforeRetainedRun", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryMaxBytes: tightByteLimit})
		scope := state.ConversationScope{ChatID: 1}
		mustStore(t, store, scope, userMsg(1, "one"))
		if !commitRange(t, store, scope, "one", 1, 1, readAll(t, store, scope).Revision) {
			t.Fatal("commit against the current revision must be accepted")
		}
		for id := 2; id <= 4; id++ {
			mustStore(t, store, scope, userMsg(id, bulky(fmt.Sprintf("marker%d", id))))
		}

		// Message 2 was trimmed uncovered: the tail starts at the first
		// retained message and reports the gap.
		tail := readTail(t, store, scope, state.TailQuery{RecentLimit: 1, SummaryTailLimit: 10})
		requireSeqs(t, "tail", tail.Messages, 3, 4)
		want := state.Overview{Retained: state.RetainedInfo{Count: 2}, HasSummary: true, SummarizedThrough: 1, Unsummarized: 2, FirstSeq: 3, LastSeq: 4, Gap: true}
		requireOverview(t, store, scope, tail.Overview, want)
		requireSummaryText(t, "tail", tail.Summary, "one")
	})
}

func testTailClampsPartialRebuild(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	scope := state.ConversationScope{ChatID: 1}
	appendN(t, store, scope, 8)
	if !commitRange(t, store, scope, "first two", 1, 2, readAll(t, store, scope).Revision) {
		t.Fatal("commit against the current revision must be accepted")
	}

	tail := readTail(t, store, scope, state.TailQuery{RecentLimit: 1, SummaryTailLimit: 3})
	requireSeqs(t, "clamped tail", tail.Messages, 6, 7, 8)
	// The overview counts the whole unsummarized run, not the clamped tail.
	want := state.Overview{Retained: state.RetainedInfo{Count: 8}, HasSummary: true, SummarizedThrough: 2, Unsummarized: 6, FirstSeq: 1, LastSeq: 8}
	requireOverview(t, store, scope, tail.Overview, want)
	requireSummaryText(t, "tail", tail.Summary, "first two")

	// A tail within the limit is not clamped.
	requireSeqs(t, "unclamped tail", readTail(t, store, scope, state.TailQuery{SummaryTailLimit: 6}).Messages, 3, 4, 5, 6, 7, 8)
}

func testTailZeroLimitsReturnEverything(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	scope := state.ConversationScope{ChatID: 1}
	appendN(t, store, scope, 5)

	requireSeqs(t, "tail without summary", readTail(t, store, scope, state.TailQuery{}).Messages, 1, 2, 3, 4, 5)

	if !commitRange(t, store, scope, "first two", 1, 2, readAll(t, store, scope).Revision) {
		t.Fatal("commit against the current revision must be accepted")
	}
	requireSeqs(t, "tail after summary", readTail(t, store, scope, state.TailQuery{}).Messages, 3, 4, 5)
}

func testRangeAfterSeq(t *testing.T, newStore Factory) {
	t.Run("ReadsFromSequenceNumber", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 1}
		appendN(t, store, scope, 6)
		if !commitRange(t, store, scope, "first two", 1, 2, readAll(t, store, scope).Revision) {
			t.Fatal("commit against the current revision must be accepted")
		}

		got := readRange(t, store, scope, 2, 3)
		requireSeqs(t, "range after 2", got.Messages, 3, 4, 5)
		if got.Messages[0].Text != "m3" {
			t.Fatalf("range text = %q, want m3", got.Messages[0].Text)
		}
		want := state.Overview{Retained: state.RetainedInfo{Count: 6}, HasSummary: true, SummarizedThrough: 2, Unsummarized: 4, FirstSeq: 1, LastSeq: 6}
		requireOverview(t, store, scope, got.Overview, want)
		requireSummaryText(t, "range", got.Summary, "first two")

		// Covered messages are still readable: a range is raw history.
		requireSeqs(t, "range after 0", readRange(t, store, scope, 0, 2).Messages, 1, 2)
		requireSeqs(t, "range past the end", readRange(t, store, scope, 4, 10).Messages, 5, 6)
		if extra := readRange(t, store, scope, 6, 10).Messages; len(extra) != 0 {
			t.Fatalf("range after the newest message = seqs %v, want none", seqs(extra))
		}
	})

	t.Run("StartsAtFirstRetainedAfterTrim", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryMaxBytes: tightByteLimit})
		scope := state.ConversationScope{ChatID: 1}
		for id := 1; id <= 4; id++ {
			mustStore(t, store, scope, userMsg(id, bulky(fmt.Sprintf("marker%d", id))))
		}

		got := readRange(t, store, scope, 1, 10)
		requireSeqs(t, "range after a trimmed run", got.Messages, 3, 4)
		if got.FirstSeq != 3 || got.LastSeq != 4 {
			t.Fatalf("range bounds = %d..%d, want 3..4", got.FirstSeq, got.LastSeq)
		}
	})
}

func testRangeIsCapped(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	scope := state.ConversationScope{ChatID: 1}
	total := state.MaxReadMessages + 5
	appendN(t, store, scope, total)

	for _, limit := range []int{total, 0, -1} {
		got := readRange(t, store, scope, 0, limit)
		if len(got.Messages) != state.MaxReadMessages || got.Messages[0].Seq != 1 || got.Messages[len(got.Messages)-1].Seq != state.MaxReadMessages {
			t.Fatalf("ReadRange(limit %d) returned %d messages, want seqs 1..%d", limit, len(got.Messages), state.MaxReadMessages)
		}
		if got.LastSeq != int64(total) {
			t.Fatalf("a capped range must still report the newest retained seq: %d, want %d", got.LastSeq, total)
		}
	}
	requireSeqs(t, "rest", readRange(t, store, scope, state.MaxReadMessages, total).Messages, 201, 202, 203, 204, 205)
}

func testOverviewOfMissingStream(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	missing := state.ConversationScope{ChatID: 1}

	requireMissing := func(what string) {
		t.Helper()

		if got := overview(t, store, missing); got != (state.Overview{}) {
			t.Fatalf("%s: Overview = %+v, want the zero overview", what, got)
		}
		if got := readTail(t, store, missing, state.TailQuery{}); got.Overview != (state.Overview{}) || got.Summary != "" || len(got.Messages) != 0 {
			t.Fatalf("%s: ReadTail = %+v with %d messages, want nothing", what, got.Overview, len(got.Messages))
		}
		if got := readRange(t, store, missing, 0, 10); got.Overview != (state.Overview{}) || got.Summary != "" || len(got.Messages) != 0 {
			t.Fatalf("%s: ReadRange = %+v with %d messages, want nothing", what, got.Overview, len(got.Messages))
		}
	}

	requireMissing("never written")

	appendN(t, store, missing, 2)
	reset(t, store, missing)
	requireMissing("after reset")
}
