package statetest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

// commitRange commits a summary of fromSeq..throughSeq and reports whether the
// store accepted it. A stale rejection is false; any other error fails the
// test.
func commitRange(t *testing.T, store state.ConversationStore, scope state.ConversationScope, text string, fromSeq, throughSeq, revision int64) bool {
	t.Helper()

	err := store.SetEarlierSummary(t.Context(), scope, state.SummaryCommit{Text: text, FromSeq: fromSeq, ThroughSeq: throughSeq, Revision: revision})
	if err != nil && !errors.Is(err, state.ErrStale) {
		t.Fatalf("SetEarlierSummary(%d..%d): %v", fromSeq, throughSeq, err)
	}

	return err == nil
}

func seqs(messages []state.Message) []int64 {
	result := make([]int64, 0, len(messages))
	for _, msg := range messages {
		result = append(result, msg.Seq)
	}

	return result
}

// requireSummary checks the summary state of a snapshot.
func requireSummary(t *testing.T, got state.ConversationSnapshot, text string, through int64, gap bool) {
	t.Helper()

	if got.EarlierSummary != text || got.SummarizedThrough != through || got.Gap != gap {
		t.Fatalf("summary state = (%q, through %d, gap %v), want (%q, through %d, gap %v); retained seqs %v",
			got.EarlierSummary, got.SummarizedThrough, got.Gap, text, through, gap, seqs(got.Messages))
	}
}

func testSequenceAndSummaryWatermark(t *testing.T, newStore Factory) {
	t.Run("SequenceNumbersArePerStream", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		root := state.ConversationScope{ChatID: 1}
		topic := state.ConversationScope{ChatID: 1, TopicID: 7}
		for id := 1; id <= 3; id++ {
			msg := userMsg(id, fmt.Sprintf("m%d", id))
			msg.Seq = 99 // ignored on input
			mustStore(t, store, root, msg)
		}
		mustStore(t, store, root, userMsg(0, "no id"))
		if got := appendMsg(t, store, root, userMsg(2, "repeat")); got != state.AppendAlreadyPresent {
			t.Fatalf("repeat append = %v, want AppendAlreadyPresent", got)
		}
		mustStore(t, store, topic, userMsg(10, "topic"))

		if got := seqs(readAll(t, store, root).Messages); !slices.Equal(got, []int64{1, 2, 3, 4}) {
			t.Fatalf("root seqs = %v, want [1 2 3 4]", got)
		}
		if got := seqs(readAll(t, store, topic).Messages); !slices.Equal(got, []int64{1}) {
			t.Fatalf("topic seqs = %v, want [1]", got)
		}

		reset(t, store, root)
		mustStore(t, store, root, userMsg(20, "fresh"))
		if got := seqs(readAll(t, store, root).Messages); !slices.Equal(got, []int64{1}) {
			t.Fatalf("a recreated stream must start over at 1, got %v", got)
		}
	})

	t.Run("TrimOfCoveredMessagesKeepsSummaryWithoutGap", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryMaxBytes: tightByteLimit})
		scope := state.ConversationScope{ChatID: 1}
		mustStore(t, store, scope, userMsg(1, bulky("alpha")))
		mustStore(t, store, scope, userMsg(2, bulky("bravo")))
		if !commitRange(t, store, scope, "ab", 1, 2, readAll(t, store, scope).Revision) {
			t.Fatal("commit against the current revision must be accepted")
		}
		committed := readAll(t, store, scope)

		mustStore(t, store, scope, userMsg(3, bulky("charlie")))
		got := readAll(t, store, scope)
		if ids := seqs(got.Messages); !slices.Equal(ids, []int64{2, 3}) {
			t.Fatalf("retained seqs = %v, want [2 3]", ids)
		}
		requireSummary(t, got, "ab", 2, false)
		if got.Revision != committed.Revision {
			t.Fatalf("a head trim must not change the revision: %d -> %d", committed.Revision, got.Revision)
		}

		// The next trim removes the last covered message; the first uncovered
		// one is still retained.
		mustStore(t, store, scope, userMsg(4, bulky("delta")))
		requireSummary(t, readAll(t, store, scope), "ab", 2, false)
	})

	t.Run("TrimOfUncoveredMessagesKeepsSummaryAndReportsGap", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryMaxBytes: tightByteLimit})
		scope := state.ConversationScope{ChatID: 1}
		mustStore(t, store, scope, userMsg(1, "one"))
		if !commitRange(t, store, scope, "one", 1, 1, readAll(t, store, scope).Revision) {
			t.Fatal("commit against the current revision must be accepted")
		}
		committed := readAll(t, store, scope)
		requireSummary(t, committed, "one", 1, false)

		for id := 2; id <= 4; id++ {
			mustStore(t, store, scope, userMsg(id, bulky(fmt.Sprintf("marker%d", id))))
		}
		got := readAll(t, store, scope)
		if ids := seqs(got.Messages); !slices.Equal(ids, []int64{3, 4}) {
			t.Fatalf("retained seqs = %v, want [3 4]", ids)
		}
		// Message 2 was never covered and is gone: the summary stays, the
		// gap is reported.
		requireSummary(t, got, "one", 1, true)
		if got.Revision != committed.Revision {
			t.Fatalf("a head trim must not change the revision: %d -> %d", committed.Revision, got.Revision)
		}
	})

	t.Run("CommitSurvivesTrimDuringGeneration", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryMaxBytes: tightByteLimit})
		scope := state.ConversationScope{ChatID: 1}
		mustStore(t, store, scope, userMsg(1, bulky("alpha")))
		mustStore(t, store, scope, userMsg(2, bulky("bravo")))
		built := readAll(t, store, scope)

		// Message 1 is trimmed while the summary of 1..2 is generated.
		mustStore(t, store, scope, userMsg(3, bulky("charlie")))
		if !commitRange(t, store, scope, "ab", 1, 2, built.Revision) {
			t.Fatal("a commit with the pre-trim revision must be accepted")
		}
		requireSummary(t, readAll(t, store, scope), "ab", 2, false)

		// A trim reaching past the committed range leaves a gap.
		other := state.ConversationScope{ChatID: 2}
		mustStore(t, store, other, userMsg(11, bulky("alpha")))
		mustStore(t, store, other, userMsg(12, bulky("bravo")))
		built = readAll(t, store, other)
		mustStore(t, store, other, userMsg(13, bulky("charlie")))
		mustStore(t, store, other, userMsg(14, bulky("delta")))
		if !commitRange(t, store, other, "a", 1, 1, built.Revision) {
			t.Fatal("a commit with the pre-trim revision must be accepted")
		}
		requireSummary(t, readAll(t, store, other), "a", 1, true)
	})

	t.Run("GapStaysAfterLaterCommit", func(t *testing.T) {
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
		requireSummary(t, readAll(t, store, scope), "one", 1, true)

		// Folding the retained messages in does not bring message 2 back.
		if !commitRange(t, store, scope, "with three", 3, 3, readAll(t, store, scope).Revision) {
			t.Fatal("commit from the first retained message must be accepted")
		}
		requireSummary(t, readAll(t, store, scope), "with three", 3, true)
		if !commitRange(t, store, scope, "with four", 4, 4, readAll(t, store, scope).Revision) {
			t.Fatal("a later contiguous commit must be accepted")
		}
		requireSummary(t, readAll(t, store, scope), "with four", 4, true)

		mustStore(t, store, scope, userMsg(5, bulky("marker5")))
		requireSummary(t, readAll(t, store, scope), "with four", 4, true)
	})

	t.Run("SummaryWithNoRetainedMessagesDiffersFromEmptyStream", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryMaxBytes: tightByteLimit})
		scope := state.ConversationScope{ChatID: 1}
		mustStore(t, store, scope, userMsg(1, "one"))
		if !commitRange(t, store, scope, "one", 1, 1, readAll(t, store, scope).Revision) {
			t.Fatal("commit against the current revision must be accepted")
		}
		// A message larger than the whole limit trims everything, itself
		// included, but not the summary.
		mustStore(t, store, scope, userMsg(2, strings.Repeat(bulky("huge"), 3)))

		got := readAll(t, store, scope)
		if len(got.Messages) != 0 {
			t.Fatalf("every message must be trimmed, retained seqs %v", seqs(got.Messages))
		}
		requireSummary(t, got, "one", 1, true)
		if got.Revision == 0 {
			t.Fatal("a summary-only stream must not look like a missing one (revision 0)")
		}
		empty := readAll(t, store, state.ConversationScope{ChatID: 2})
		if empty.Revision != 0 || empty.EarlierSummary != "" || empty.Gap || empty.SummarizedThrough != 0 {
			t.Fatalf("an empty stream must have no summary state: %+v", empty)
		}

		// The stream lives on: numbering continues.
		mustStore(t, store, scope, userMsg(3, "three"))
		if got := seqs(readAll(t, store, scope).Messages); !slices.Equal(got, []int64{3}) {
			t.Fatalf("numbering must continue in a summary-only stream, got %v", got)
		}
	})

	t.Run("FirstSummaryAfterTrimHasNoGap", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryMaxBytes: tightByteLimit})
		scope := state.ConversationScope{ChatID: 1}
		for id := 1; id <= 32; id++ {
			mustStore(t, store, scope, userMsg(id, bulky(fmt.Sprintf("marker%d", id))))
		}
		before := readAll(t, store, scope)
		if ids := seqs(before.Messages); !slices.Equal(ids, []int64{31, 32}) {
			t.Fatalf("retained seqs = %v, want [31 32]", ids)
		}
		requireSummary(t, before, "", 0, false)

		if !commitRange(t, store, scope, "thirty-one", 31, 31, before.Revision) {
			t.Fatal("a first summary from the first retained message must be accepted")
		}
		requireSummary(t, readAll(t, store, scope), "thirty-one", 31, false)
	})

	t.Run("RebuildAfterReactionClearHasNoGap", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryMaxBytes: tightByteLimit})
		scope := state.ConversationScope{ChatID: 1}
		mustStore(t, store, scope, botMsg(1, "one"))
		if !commitRange(t, store, scope, "one", 1, 1, readAll(t, store, scope).Revision) {
			t.Fatal("commit against the current revision must be accepted")
		}
		for id := 2; id <= 4; id++ {
			mustStore(t, store, scope, botMsg(id, bulky(fmt.Sprintf("marker%d", id))))
		}
		if !commitRange(t, store, scope, "with three", 3, 3, readAll(t, store, scope).Revision) {
			t.Fatal("commit from the first retained message must be accepted")
		}
		requireSummary(t, readAll(t, store, scope), "with three", 3, true)

		// A reaction on a covered message clears summary, watermark and gap.
		if got := reactUser(t, store, 1, 3, 5, 1, like(5)); got != state.ReactionApplied {
			t.Fatalf("reaction on a covered message = %v, want ReactionApplied", got)
		}
		cleared := readAll(t, store, scope)
		requireSummary(t, cleared, "", 0, false)

		// The rebuild starts at the first retained message: no gap, although
		// messages before it were lost long ago.
		if !commitRange(t, store, scope, "rebuilt", 3, 3, cleared.Revision) {
			t.Fatal("the rebuild commit must be accepted")
		}
		requireSummary(t, readAll(t, store, scope), "rebuilt", 3, false)
	})

	t.Run("ReactionOnCoveredMessageClearsSummary", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 1}
		for id := 1; id <= 3; id++ {
			mustStore(t, store, scope, botMsg(id, fmt.Sprintf("m%d", id)))
		}
		if !commitRange(t, store, scope, "one and two", 1, 2, readAll(t, store, scope).Revision) {
			t.Fatal("commit against the current revision must be accepted")
		}
		committed := readAll(t, store, scope)

		// An uncovered message: the summary stays, the revision moves.
		if got := reactUser(t, store, 1, 3, 5, 1, like(5)); got != state.ReactionApplied {
			t.Fatalf("reaction = %v, want ReactionApplied", got)
		}
		afterUncovered := readAll(t, store, scope)
		requireSummary(t, afterUncovered, "one and two", 2, false)
		if afterUncovered.Revision == committed.Revision {
			t.Fatal("an applied reaction must change the revision")
		}

		// The last covered message: the summary goes.
		if got := reactUser(t, store, 1, 2, 5, 2, like(5)); got != state.ReactionApplied {
			t.Fatalf("reaction = %v, want ReactionApplied", got)
		}
		requireSummary(t, readAll(t, store, scope), "", 0, false)
	})

	t.Run("NonAdvancingCommitIsStale", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 1}
		for id := 1; id <= 3; id++ {
			mustStore(t, store, scope, userMsg(id, fmt.Sprintf("m%d", id)))
		}
		if !commitRange(t, store, scope, "one and two", 1, 2, readAll(t, store, scope).Revision) {
			t.Fatal("commit against the current revision must be accepted")
		}
		current := readAll(t, store, scope)
		for _, through := range []int64{1, 2} {
			err := store.SetEarlierSummary(t.Context(), scope, state.SummaryCommit{Text: "again", FromSeq: 1, ThroughSeq: through, Revision: current.Revision})
			if !errors.Is(err, state.ErrStale) {
				t.Fatalf("commit through %d after a summary through 2 = %v, want ErrStale", through, err)
			}
		}
		requireSummary(t, readAll(t, store, scope), "one and two", 2, false)
		if !commitRange(t, store, scope, "all", 3, 3, current.Revision) {
			t.Fatal("an advancing commit must be accepted")
		}
		requireSummary(t, readAll(t, store, scope), "all", 3, false)
	})

	t.Run("EmptySummaryTextIsInvalid", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 1}
		mustStore(t, store, scope, userMsg(1, "one"))
		mustStore(t, store, scope, userMsg(2, "two"))
		built := readAll(t, store, scope)

		invalid := map[string]state.SummaryCommit{
			"empty text":            {Text: "", FromSeq: 1, ThroughSeq: 1, Revision: built.Revision},
			"from after through":    {Text: "x", FromSeq: 2, ThroughSeq: 1, Revision: built.Revision},
			"from below one":        {Text: "x", FromSeq: 0, ThroughSeq: 1, Revision: built.Revision},
			"through past the last": {Text: "x", FromSeq: 1, ThroughSeq: 3, Revision: built.Revision},
		}
		for name, commit := range invalid {
			if err := store.SetEarlierSummary(t.Context(), scope, commit); !errors.Is(err, state.ErrInvalid) {
				t.Fatalf("%s: commit = %v, want ErrInvalid", name, err)
			}
		}
		after := readAll(t, store, scope)
		requireSummary(t, after, "", 0, false)
		if after.Revision != built.Revision {
			t.Fatalf("an invalid commit must change nothing: revision %d -> %d", built.Revision, after.Revision)
		}
	})
}
