// Package statetest holds the reusable contract suite of the conversation
// history store (docs/specs/history_storage_contract.md). Every backend of
// state.ConversationStore runs the same suite: the in-process memory store and,
// later, the remote client over an in-process server.
//
// The suite is black-box. It uses only the state.ConversationStore interface
// and the exported types of package state; resource limits are applied by the
// backend's factory. Message text appears in failure output only as the short
// literals the tests themselves use.
package statetest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

// Limits are the retention limits a test asks its store to apply. A zero field
// means the backend's generous default, which the tests that do not exercise
// retention rely on.
type Limits struct {
	HistoryMaxBytes   int64
	HistoryStreamsMax int
}

// Factory builds a fresh, empty store that applies the limits. Every subtest
// builds its own store, so the factory must not share state between calls.
type Factory func(t *testing.T, limits Limits) state.ConversationStore

// RunConversationStoreTests runs the contract suite against stores built by
// newStore.
func RunConversationStoreTests(t *testing.T, newStore Factory) {
	t.Helper()

	suite := []struct {
		name string
		run  func(*testing.T, Factory)
	}{
		{"ScopesAreIsolated", testScopesAreIsolated},
		{"AppendsKeepOrder", testAppendsKeepOrder},
		{"AppendIsIdempotent", testAppendIsIdempotent},
		{"SearchFindsRetainedMessages", testSearchFindsRetainedMessages},
		{"SummaryCompareAndSet", testSummaryCompareAndSet},
		{"SummaryRejectedAfterReset", testSummaryRejectedAfterReset},
		{"SequenceAndSummaryWatermark", testSequenceAndSummaryWatermark},
		{"TailWithoutSummary", testTailWithoutSummary},
		{"TailAfterSummary", testTailAfterSummary},
		{"TailClampsPartialRebuild", testTailClampsPartialRebuild},
		{"TailZeroLimitsReturnEverything", testTailZeroLimitsReturnEverything},
		{"RangeAfterSeq", testRangeAfterSeq},
		{"RangeIsCapped", testRangeIsCapped},
		{"OverviewOfMissingStream", testOverviewOfMissingStream},
		{"GetMessagesSkipsMissing", testGetMessagesSkipsMissing},
		{"WindowOrdersByMessageID", testWindowOrdersByMessageID},
		{"WindowEdges", testWindowEdges},
		{"ListRepliesBounded", testListRepliesBounded},
		{"ScanFilters", testScanFilters},
		{"ScanPagesToTheEnd", testScanPagesToTheEnd},
		{"HasURLMatchesUpperCaseAndQuotedText", testHasURLMatchesUpperCaseAndQuotedText},
		{"SearchReportsSearchedCount", testSearchReportsSearchedCount},
		{"SearchIsCapped", testSearchIsCapped},
		{"StatsAreContentFreeAggregates", testStatsAreContentFreeAggregates},
		{"UserReactionsReplaceAndRejectStale", testUserReactionsReplaceAndRejectStale},
		{"BotReactionIsIdempotent", testBotReactionIsIdempotent},
		{"SearchURLsBoundedAndDroppedWithStream", testSearchURLsBoundedAndDroppedWithStream},
		{"ResetAndResetChat", testResetAndResetChat},
		{"StreamCountEviction", testStreamCountEviction},
		{"ByteLimitTrimsOldest", testByteLimitTrimsOldest},
		{"ConcurrentAppendsAndReactions", testConcurrentAppendsAndReactions},
		{"CancelledContext", testCancelledContext},
	}
	for _, tc := range suite {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.run(t, newStore)
		})
	}
}

// tightByteLimit is a history byte limit that holds two bulky messages but not
// three, whatever the exact accounting of a backend adds on top of the text.
// It depends on the byte estimator charging roughly the text length plus a few
// hundred bytes per message (name, index, dedupe record): two bulky messages
// come to about 3.4 KB and three to about 5.1 KB, so both sides keep a margin of
// at least ~600 bytes against estimator drift. Revisit it if the estimate grows.
const tightByteLimit = 4000

// bulky returns about 1.5 KiB of text that starts with the marker, so a few of
// them overflow tightByteLimit while the search index stays small (the filler
// is one repeated word).
func bulky(marker string) string {
	return marker + " " + strings.Repeat("filler ", 210)
}

func userMsg(id int, text string) state.Message {
	return state.Message{MessageID: id, Text: text, FromID: 1, Name: "Alice"}
}

func botMsg(id int, text string) state.Message {
	return state.Message{MessageID: id, Text: text, IsMe: true, Name: "Bot"}
}

// readAll is the one place the suite reads a scope's whole state back. The
// contract has no full-history read, so it pages through ReadRange from the
// overview's first sequence number and requires every page to agree with that
// overview. Fields no bounded read exposes (ApproxBytes, LastUpdatedAtUTC)
// stay zero.
func readAll(t *testing.T, store state.ConversationStore, scope state.ConversationScope) state.ConversationSnapshot {
	t.Helper()

	view := overview(t, store, scope)
	result := state.ConversationSnapshot{
		Messages:          make([]state.Message, 0, view.Retained.Count),
		SummarizedThrough: view.SummarizedThrough,
		Gap:               view.Gap,
		MessageCount:      view.Retained.Count,
		Revision:          view.Revision,
	}
	// The overview carries no text: the summary comes with the range pages,
	// and at least one page is read so that a summary with no retained
	// message is read back too.
	for after := max(view.FirstSeq-1, 0); ; {
		page := readRange(t, store, scope, after, state.MaxReadMessages)
		if page.Overview != view || (after < view.LastSeq && len(page.Messages) == 0) {
			t.Fatalf("scope %+v changed while it was read back: overview %+v, then %+v with %d messages", scope, view, page.Overview, len(page.Messages))
		}
		if page.HasSummary != (page.Summary != "") {
			t.Fatalf("scope %+v: HasSummary %t disagrees with a summary of %d bytes", scope, page.HasSummary, len(page.Summary))
		}
		result.EarlierSummary = page.Summary
		result.Messages = append(result.Messages, page.Messages...)
		if len(page.Messages) == 0 {
			break
		}
		after = page.Messages[len(page.Messages)-1].Seq
		if after >= view.LastSeq {
			break
		}
	}
	if len(result.Messages) != view.Retained.Count {
		t.Fatalf("scope %+v read back %d messages, overview counts %d", scope, len(result.Messages), view.Retained.Count)
	}

	return result
}

func appendMsg(t *testing.T, store state.ConversationStore, scope state.ConversationScope, msg state.Message) state.AppendStatus {
	t.Helper()

	result, err := store.AppendMessage(t.Context(), scope, msg)
	if err != nil {
		t.Fatalf("AppendMessage(scope %+v, id %d): %v", scope, msg.MessageID, err)
	}

	return result.Status
}

// mustStore appends and requires the message to be stored as new.
func mustStore(t *testing.T, store state.ConversationStore, scope state.ConversationScope, msg state.Message) {
	t.Helper()

	if got := appendMsg(t, store, scope, msg); got != state.AppendStored {
		t.Fatalf("AppendMessage(scope %+v, id %d) = %v, want AppendStored", scope, msg.MessageID, got)
	}
}

// commit reports whether the store accepted the summary. A stale rejection is
// false; any other error fails the test.
func commit(t *testing.T, store state.ConversationStore, scope state.ConversationScope, text string, through int64, revision int64) bool {
	t.Helper()

	err := store.SetEarlierSummary(t.Context(), scope, state.SummaryCommit{Text: text, FromSeq: 1, ThroughSeq: through, Revision: revision})
	if err != nil && !errors.Is(err, state.ErrStale) {
		t.Fatalf("SetEarlierSummary: %v", err)
	}

	return err == nil
}

func reactUser(t *testing.T, store state.ConversationStore, chatID int64, messageID int, userID, updateSeq int64, reactions []state.Reaction) state.ReactionStatus {
	t.Helper()

	result, err := store.SetMessageReactions(t.Context(), chatID, messageID, userID, updateSeq, reactions)
	if err != nil {
		t.Fatalf("SetMessageReactions(chat %d, id %d, user %d, seq %d): %v", chatID, messageID, userID, updateSeq, err)
	}

	return result.Status
}

func reactBot(t *testing.T, store state.ConversationStore, scope state.ConversationScope, messageID int, reaction state.Reaction) state.ReactionStatus {
	t.Helper()

	result, err := store.SetBotReaction(t.Context(), scope, messageID, reaction)
	if err != nil {
		t.Fatalf("SetBotReaction(scope %+v, id %d): %v", scope, messageID, err)
	}

	return result.Status
}

func search(t *testing.T, store state.ConversationStore, scope state.ConversationScope, query state.HistorySearchQuery) []state.HistorySearchMatch {
	t.Helper()

	return searchResult(t, store, scope, query).Matches
}

func searchResult(t *testing.T, store state.ConversationStore, scope state.ConversationScope, query state.HistorySearchQuery) state.SearchResult {
	t.Helper()

	result, err := store.Search(t.Context(), scope, query)
	if err != nil {
		t.Fatalf("Search(scope %+v): %v", scope, err)
	}

	return result
}

func rememberURLs(t *testing.T, store state.ConversationStore, scope state.ConversationScope, urls ...string) {
	t.Helper()

	if err := store.RememberSearchURLs(t.Context(), scope, urls); err != nil {
		t.Fatalf("RememberSearchURLs(scope %+v): %v", scope, err)
	}
}

func searchURLs(t *testing.T, store state.ConversationStore, scope state.ConversationScope) []string {
	t.Helper()

	urls, err := store.SearchURLs(t.Context(), scope)
	if err != nil {
		t.Fatalf("SearchURLs(scope %+v): %v", scope, err)
	}

	return urls
}

func reset(t *testing.T, store state.ConversationStore, scope state.ConversationScope) {
	t.Helper()

	if err := store.Reset(t.Context(), scope); err != nil {
		t.Fatalf("Reset(scope %+v): %v", scope, err)
	}
}

func resetChat(t *testing.T, store state.ConversationStore, chatID int64) {
	t.Helper()

	if err := store.ResetChat(t.Context(), chatID); err != nil {
		t.Fatalf("ResetChat(%d): %v", chatID, err)
	}
}

func messageIDs(messages []state.Message) []int {
	ids := make([]int, 0, len(messages))
	for _, msg := range messages {
		ids = append(ids, msg.MessageID)
	}

	return ids
}

func matchIDs(matches []state.HistorySearchMatch) []int {
	ids := make([]int, 0, len(matches))
	for _, match := range matches {
		ids = append(ids, match.Message.MessageID)
	}

	return ids
}

// assertEmpty requires that nothing is retained for the scope.
func assertEmpty(t *testing.T, store state.ConversationStore, scope state.ConversationScope, why string) {
	t.Helper()

	snapshot := readAll(t, store, scope)
	if len(snapshot.Messages) != 0 || snapshot.EarlierSummary != "" || snapshot.SummarizedThrough != 0 {
		t.Fatalf("%s: scope %+v still holds %d messages (summary %q)", why, scope, len(snapshot.Messages), snapshot.EarlierSummary)
	}
}

func testScopesAreIsolated(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	scopes := []state.ConversationScope{
		{ChatID: 1, TopicID: 0},
		{ChatID: 1, TopicID: 7},
		{ChatID: 2, TopicID: 0},
		{ChatID: 2, TopicID: 7},
	}
	for i, scope := range scopes {
		mustStore(t, store, scope, userMsg(i+1, fmt.Sprintf("needle from scope %d", i)))
	}

	// Chat, topic and the combination each select their own stream.
	for i, scope := range scopes {
		snapshot := readAll(t, store, scope)
		want := fmt.Sprintf("needle from scope %d", i)
		if len(snapshot.Messages) != 1 || snapshot.Messages[0].Text != want {
			t.Fatalf("scope %+v must hold only its own message, got %d messages", scope, len(snapshot.Messages))
		}
		matches := search(t, store, scope, state.HistorySearchQuery{Keywords: []string{"needle"}})
		if len(matches) != 1 || matches[0].Message.Text != want {
			t.Fatalf("search in scope %+v must see only its own message, got %d matches", scope, len(matches))
		}
	}

	// A summary belongs to one stream.
	if !commit(t, store, scopes[1], "topic summary", 1, readAll(t, store, scopes[1]).Revision) {
		t.Fatal("summary commit on a fresh revision must be accepted")
	}
	for i, scope := range scopes {
		if i == 1 {
			continue
		}
		if got := readAll(t, store, scope).EarlierSummary; got != "" {
			t.Fatalf("scope %+v picked up another stream's summary", scope)
		}
	}

	// Resetting one scope leaves the others alone.
	reset(t, store, scopes[1])
	assertEmpty(t, store, scopes[1], "after Reset")
	for i, scope := range scopes {
		if i == 1 {
			continue
		}
		if got := len(readAll(t, store, scope).Messages); got != 1 {
			t.Fatalf("Reset of one scope changed scope %+v: %d messages left", scope, got)
		}
	}

	// A scope without a conversation reads as empty with the reserved revision 0.
	missing := state.ConversationScope{ChatID: 3}
	snapshot := readAll(t, store, missing)
	if len(snapshot.Messages) != 0 || snapshot.Revision != 0 {
		t.Fatalf("a scope without a conversation must read as empty with revision 0, got %d messages, revision %d", len(snapshot.Messages), snapshot.Revision)
	}
	if got := search(t, store, missing, state.HistorySearchQuery{Keywords: []string{"needle"}}); len(got) != 0 {
		t.Fatalf("search in a scope without a conversation returned %d matches", len(got))
	}
}

func testAppendsKeepOrder(t *testing.T, newStore Factory) {
	t.Run("order and stamping", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 5, TopicID: 2}
		explicit := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)

		const count = 25
		for i := 1; i <= count; i++ {
			msg := userMsg(i, fmt.Sprintf("message %02d", i))
			// The scope, not the message, decides where it lands.
			msg.ChatID, msg.TopicID = 99, 99
			if i == 3 {
				msg.CreatedAt = explicit
			}
			mustStore(t, store, scope, msg)
		}

		snapshot := readAll(t, store, scope)
		if len(snapshot.Messages) != count {
			t.Fatalf("want %d messages, got %d", count, len(snapshot.Messages))
		}
		for i, msg := range snapshot.Messages {
			if want := i + 1; msg.MessageID != want || msg.Text != fmt.Sprintf("message %02d", want) {
				t.Fatalf("position %d holds message %d (%q), want message %d", i, msg.MessageID, msg.Text, want)
			}
			if msg.ChatID != scope.ChatID || msg.TopicID != scope.TopicID {
				t.Fatalf("message %d stamped with chat %d topic %d, want the scope's", msg.MessageID, msg.ChatID, msg.TopicID)
			}
			if msg.CreatedAt.IsZero() {
				t.Fatalf("message %d has no creation time", msg.MessageID)
			}
		}
		if !snapshot.Messages[2].CreatedAt.Equal(explicit) {
			t.Fatalf("an explicit creation time must be kept, got %v", snapshot.Messages[2].CreatedAt)
		}
		if snapshot.MessageCount != count {
			t.Fatalf("MessageCount = %d, want %d", snapshot.MessageCount, count)
		}
	})

	t.Run("message fields survive", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 5}
		mustStore(t, store, scope, state.Message{
			MessageID: 1, Name: "Alice", Username: "alice", Text: "question", FromID: 11, SharedSender: true,
		})
		mustStore(t, store, scope, state.Message{
			MessageID: 2, Name: "Bot", Username: "bot", Text: "answer", IsMe: true, IsUserRequest: true,
			ReplyTo:  &state.Message{MessageID: 1, Name: "Alice", Text: "question", FromID: 11},
			HasImage: true, Image: "a cat",
			ImageMeta: &state.ImageMeta{FileID: "f", FileUniqueID: "u", Width: 3, Height: 4, FileSize: 5},
			Attachment: &state.Attachment{
				Kind: state.AttachmentPoll, Label: "lunch?",
			},
		})

		got := readAll(t, store, scope).Messages
		if len(got) != 2 {
			t.Fatalf("want 2 messages, got %d", len(got))
		}
		first, second := got[0], got[1]
		if first.Name != "Alice" || first.Username != "alice" || first.FromID != 11 || !first.SharedSender || first.IsMe {
			t.Fatalf("user message fields lost: %+v", first)
		}
		if !second.IsMe || !second.IsUserRequest || !second.HasImage || second.Image != "a cat" {
			t.Fatalf("bot message flags lost: %+v", second)
		}
		if second.ReplyTo == nil || second.ReplyTo.Text != "question" || second.ReplyTo.MessageID != 1 {
			t.Fatalf("reply target lost: %+v", second.ReplyTo)
		}
		if second.ImageMeta == nil || *second.ImageMeta != (state.ImageMeta{FileID: "f", FileUniqueID: "u", Width: 3, Height: 4, FileSize: 5}) {
			t.Fatalf("image metadata lost: %+v", second.ImageMeta)
		}
		if second.Attachment == nil || second.Attachment.Kind != state.AttachmentPoll || second.Attachment.Label != "lunch?" {
			t.Fatalf("attachment lost: %+v", second.Attachment)
		}
	})

	t.Run("appends do not change the revision", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 1}
		mustStore(t, store, scope, userMsg(1, "one"))
		before := readAll(t, store, scope).Revision
		if before == 0 {
			t.Fatal("revision 0 is reserved for a missing stream")
		}

		mustStore(t, store, scope, userMsg(2, "two"))
		mustStore(t, store, scope, state.Message{Text: "no id"})

		if after := readAll(t, store, scope).Revision; after != before {
			t.Fatalf("appends changed the revision: %d -> %d", before, after)
		}
	})

	t.Run("revisions are unique across streams", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		seen := map[int64]int64{}
		for chatID := int64(1); chatID <= 20; chatID++ {
			scope := state.ConversationScope{ChatID: chatID}
			mustStore(t, store, scope, userMsg(1, "x"))

			revision := readAll(t, store, scope).Revision
			if revision == 0 {
				t.Fatalf("chat %d: revision 0 is reserved for missing streams", chatID)
			}
			if prev, dup := seen[revision]; dup {
				t.Fatalf("chat %d reuses revision %d of chat %d", chatID, revision, prev)
			}
			seen[revision] = chatID
		}
	})
}

func testSearchFindsRetainedMessages(t *testing.T, newStore Factory) {
	seed := func(t *testing.T) (state.ConversationStore, state.ConversationScope) {
		t.Helper()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 10}
		mustStore(t, store, scope, userMsg(1, "the dentist appointment is on friday"))
		mustStore(t, store, scope, userMsg(2, "lunch at noon"))
		mustStore(t, store, scope, userMsg(3, "friday football match"))

		return store, scope
	}

	t.Run("keywords and match modes", func(t *testing.T) {
		t.Parallel()

		store, scope := seed(t)
		cases := []struct {
			name  string
			query state.HistorySearchQuery
			want  []int
		}{
			{"single keyword", state.HistorySearchQuery{Keywords: []string{"friday"}, MatchMode: state.HistorySearchMatchModeAll}, []int{1, 3}},
			{"case insensitive", state.HistorySearchQuery{Keywords: []string{"FRIDAY"}, MatchMode: state.HistorySearchMatchModeAny}, []int{1, 3}},
			{"all keywords", state.HistorySearchQuery{Keywords: []string{"friday", "dentist"}, MatchMode: state.HistorySearchMatchModeAll}, []int{1}},
			{"all keywords with no common message", state.HistorySearchQuery{Keywords: []string{"dentist", "noon"}, MatchMode: state.HistorySearchMatchModeAll}, nil},
			{"any keyword", state.HistorySearchQuery{Keywords: []string{"dentist", "noon"}, MatchMode: state.HistorySearchMatchModeAny}, []int{1, 2}},
			{"unknown keyword", state.HistorySearchQuery{Keywords: []string{"zebra"}, MatchMode: state.HistorySearchMatchModeAny}, nil},
			{"no keywords", state.HistorySearchQuery{MatchMode: state.HistorySearchMatchModeAny}, nil},
		}
		for _, tc := range cases {
			got := matchIDs(search(t, store, scope, tc.query))
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("%s: matched messages %v, want %v", tc.name, got, tc.want)
			}
		}

		limited := search(t, store, scope, state.HistorySearchQuery{Keywords: []string{"friday"}, Limit: 1})
		if len(limited) != 1 {
			t.Fatalf("Limit 1 returned %d matches", len(limited))
		}
	})

	t.Run("exact matches rank above fuzzy ones", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 10}
		mustStore(t, store, scope, userMsg(1, "the apointment was moved"))
		mustStore(t, store, scope, userMsg(2, "the appointment was moved"))

		matches := search(t, store, scope, state.HistorySearchQuery{Keywords: []string{"appointment"}, MatchMode: state.HistorySearchMatchModeAny})
		if got := matchIDs(matches); !slices.Equal(got, []int{2, 1}) {
			t.Fatalf("want the exact match (2) before the typo (1), got %v", got)
		}
		if matches[0].Score <= matches[1].Score {
			t.Fatalf("exact score %d must exceed fuzzy score %d", matches[0].Score, matches[1].Score)
		}
	})

	t.Run("covered messages stay searchable", func(t *testing.T) {
		t.Parallel()

		store, scope := seed(t)
		if !commit(t, store, scope, "summary of the first two", 2, readAll(t, store, scope).Revision) {
			t.Fatal("summary commit on a fresh revision must be accepted")
		}

		got := matchIDs(search(t, store, scope, state.HistorySearchQuery{Keywords: []string{"dentist"}}))
		if !slices.Equal(got, []int{1}) {
			t.Fatalf("a message covered by the summary must stay searchable, got %v", got)
		}
	})

	t.Run("attachment label", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 10}
		mustStore(t, store, scope, userMsg(1, "what should we eat?"))
		mustStore(t, store, scope, state.Message{
			Name: "Bot", IsMe: true, MessageID: 2,
			Attachment: &state.Attachment{Kind: state.AttachmentPoll, Label: `"Dinner?" — Pizza / Sushi`},
		})

		matches := search(t, store, scope, state.HistorySearchQuery{Keywords: []string{"sushi"}, MatchMode: state.HistorySearchMatchModeAny, Limit: 5})
		if len(matches) != 1 {
			t.Fatalf("want exactly the poll message, got %d matches", len(matches))
		}
		got := matches[0].Message
		if got.MessageID != 2 || !got.IsMe || got.Attachment == nil || got.Attachment.Kind != state.AttachmentPoll {
			t.Fatalf("search must return the original message with its attachment: %+v", got)
		}
	})

	t.Run("scope without a conversation", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		got := search(t, store, state.ConversationScope{ChatID: 404}, state.HistorySearchQuery{Keywords: []string{"anything"}})
		if len(got) != 0 {
			t.Fatalf("a scope without a conversation returned %d matches", len(got))
		}
	})
}

func testSummaryCompareAndSet(t *testing.T, newStore Factory) {
	t.Run("missing stream", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		err := store.SetEarlierSummary(t.Context(), state.ConversationScope{ChatID: 1}, state.SummaryCommit{Text: "gone", FromSeq: 1, ThroughSeq: 1, Revision: 1})
		if !errors.Is(err, state.ErrStale) {
			t.Fatalf("commit on a missing stream = %v, want ErrStale", err)
		}
		assertEmpty(t, store, state.ConversationScope{ChatID: 1}, "after a rejected commit")
	})

	t.Run("one commit per revision", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 1}
		mustStore(t, store, scope, userMsg(1, "one"))
		mustStore(t, store, scope, userMsg(2, "two"))
		built := readAll(t, store, scope)

		if err := store.SetEarlierSummary(t.Context(), scope, state.SummaryCommit{Text: "wrong", FromSeq: 1, ThroughSeq: 1, Revision: built.Revision + 1}); !errors.Is(err, state.ErrStale) {
			t.Fatalf("commit against a wrong revision = %v, want ErrStale", err)
		}
		if got := readAll(t, store, scope).EarlierSummary; got != "" {
			t.Fatal("a rejected commit must not store anything")
		}

		if err := store.SetEarlierSummary(t.Context(), scope, state.SummaryCommit{Text: "first", FromSeq: 1, ThroughSeq: 1, Revision: built.Revision}); err != nil {
			t.Fatalf("commit against the current revision = %v", err)
		}
		committed := readAll(t, store, scope)
		if committed.EarlierSummary != "first" || committed.SummarizedThrough != 1 {
			t.Fatalf("summary not stored: %q covering %d", committed.EarlierSummary, committed.SummarizedThrough)
		}
		if committed.Revision <= built.Revision {
			t.Fatalf("a commit must advance the revision: %d -> %d", built.Revision, committed.Revision)
		}

		// A second commit rendered from the same snapshot loses.
		if commit(t, store, scope, "second", 1, built.Revision) {
			t.Fatal("a second commit with the same revision must be rejected")
		}
		if got := readAll(t, store, scope).EarlierSummary; got != "first" {
			t.Fatalf("the first summary must stay, got %q", got)
		}
	})

	t.Run("appends keep a summary of an earlier prefix valid", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 1}
		mustStore(t, store, scope, userMsg(1, "one"))
		if !commit(t, store, scope, "first", 1, readAll(t, store, scope).Revision) {
			t.Fatal("commit against the current revision must be accepted")
		}
		committed := readAll(t, store, scope)

		mustStore(t, store, scope, userMsg(2, "two"))

		after := readAll(t, store, scope)
		if after.EarlierSummary != "first" || after.SummarizedThrough != 1 || len(after.Messages) != 2 {
			t.Fatalf("an append must keep the summary: %q covering %d of %d messages", after.EarlierSummary, after.SummarizedThrough, len(after.Messages))
		}
		if after.Revision != committed.Revision {
			t.Fatalf("an append must not change the revision: %d -> %d", committed.Revision, after.Revision)
		}

		// The summary can be replaced against that same revision.
		if !commit(t, store, scope, "both", 2, after.Revision) {
			t.Fatal("a commit rendered after the append must be accepted")
		}
		if got := readAll(t, store, scope); got.EarlierSummary != "both" || got.SummarizedThrough != 2 {
			t.Fatalf("replacement summary not stored: %q covering %d", got.EarlierSummary, got.SummarizedThrough)
		}
	})

	t.Run("topics keep their own summaries", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		root := state.ConversationScope{ChatID: 100}
		topic := state.ConversationScope{ChatID: 100, TopicID: 77}
		mustStore(t, store, root, userMsg(1, "chat-root"))
		mustStore(t, store, topic, userMsg(2, "topic-only"))

		if !commit(t, store, topic, "topic-summary", 1, readAll(t, store, topic).Revision) {
			t.Fatal("topic summary commit must be accepted")
		}
		// A revision of another stream is no authority over this one.
		if commit(t, store, root, "root-summary", 1, readAll(t, store, topic).Revision) {
			t.Fatal("a commit carrying another stream's revision must be rejected")
		}

		if got := readAll(t, store, topic); got.EarlierSummary != "topic-summary" || got.SummarizedThrough != 1 {
			t.Fatalf("unexpected topic summary state: %q covering %d", got.EarlierSummary, got.SummarizedThrough)
		}
		if got := readAll(t, store, root).EarlierSummary; got != "" {
			t.Fatalf("root scope picked up a summary: %q", got)
		}
	})
}

func testSummaryRejectedAfterReset(t *testing.T, newStore Factory) {
	// stale builds a stream with a summary-ready snapshot, lets the caller
	// destroy the stream, recreates it, and checks the old revision is dead.
	stale := func(t *testing.T, limits Limits, destroy func(store state.ConversationStore, scope state.ConversationScope)) {
		t.Helper()

		store := newStore(t, limits)
		scope := state.ConversationScope{ChatID: 1}
		mustStore(t, store, scope, userMsg(1, "one"))
		built := readAll(t, store, scope)

		destroy(store, scope)

		// Nothing to commit against: no summary-only stream is resurrected.
		if commit(t, store, scope, "orphan", 1, built.Revision) {
			t.Fatal("a summary commit after the stream is gone must be rejected")
		}
		assertEmpty(t, store, scope, "after a rejected commit")

		// A recreated stream never repeats the old revision.
		mustStore(t, store, scope, userMsg(5, "fresh"))
		if got := readAll(t, store, scope).Revision; got == built.Revision || got == 0 {
			t.Fatalf("recreated stream revision %d must differ from %d and from 0", got, built.Revision)
		}
		if commit(t, store, scope, "old", 1, built.Revision) {
			t.Fatal("a summary commit with a pre-reset revision must be rejected")
		}
		if got := readAll(t, store, scope).EarlierSummary; got != "" {
			t.Fatalf("a rejected commit left a summary behind: %q", got)
		}
		if !commit(t, store, scope, "new", 1, readAll(t, store, scope).Revision) {
			t.Fatal("a commit against the recreated stream's own revision must be accepted")
		}
	}

	t.Run("reset", func(t *testing.T) {
		t.Parallel()

		stale(t, Limits{}, func(store state.ConversationStore, scope state.ConversationScope) {
			reset(t, store, scope)
		})
	})

	t.Run("reset chat", func(t *testing.T) {
		t.Parallel()

		stale(t, Limits{}, func(store state.ConversationStore, scope state.ConversationScope) {
			resetChat(t, store, scope.ChatID)
		})
	})

	t.Run("eviction", func(t *testing.T) {
		t.Parallel()

		stale(t, Limits{HistoryStreamsMax: 1}, func(store state.ConversationStore, _ state.ConversationScope) {
			mustStore(t, store, state.ConversationScope{ChatID: 2}, userMsg(9, "pushes the first stream out"))
		})
	})
}
