package memory

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

const (
	trimTestBudget int64 = 2 << 20
	trimTestChatID int64 = 900
)

var trimTestScope = state.ConversationScope{ChatID: trimTestChatID}

// trimTestText is about 1 KiB of shared words, so the token strings of the
// search index stay negligible.
var trimTestText = strings.Repeat("filler ", 146)

// trimWarnings collects the attributes of the head trim warnings.
type trimWarnings struct {
	records []map[string]int64
}

func (w *trimWarnings) Enabled(context.Context, slog.Level) bool { return true }

func (w *trimWarnings) Handle(_ context.Context, record slog.Record) error {
	if record.Level != slog.LevelWarn || record.Message != "trimming conversation stream head" {
		return nil
	}

	attrs := make(map[string]int64)
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Value.Kind() == slog.KindInt64 {
			attrs[attr.Key] = attr.Value.Int64()
		}

		return true
	})
	w.records = append(w.records, attrs)

	return nil
}

func (w *trimWarnings) WithAttrs([]slog.Attr) slog.Handler { return w }

func (w *trimWarnings) WithGroup(string) slog.Handler { return w }

func newTrimStore() (*ConversationStore, *trimWarnings) {
	warnings := &trimWarnings{}
	stores := New(Config{HistoryMaxBytes: trimTestBudget}, slog.New(warnings))

	return stores.conversations, warnings
}

// appendUntilFirstTrim appends ~1 KiB messages until a trim happens. It
// returns how many were appended, the last one included, and the largest
// accounted size among those appended before the trim.
func appendUntilFirstTrim(t *testing.T, store *ConversationStore) (int, int64) {
	t.Helper()

	var largest int64
	for appended := 1; appended <= 10_000; appended++ {
		before := store.totalBytes
		mustAppend(t, store, trimTestScope, state.Message{Text: trimTestText, FromID: 1, MessageID: appended})
		if store.counters.trimmedMessages > 0 {
			return appended, largest
		}
		largest = max(largest, store.totalBytes-before)
	}
	t.Fatal("no trim after 10000 messages")

	return 0, 0
}

func assertNewestRun(t *testing.T, store *ConversationStore, lastSeq int64) {
	t.Helper()

	messages := mustSnapshot(t, store, trimTestScope).Messages
	if len(messages) == 0 {
		t.Fatal("nothing retained")
	}
	first := lastSeq - int64(len(messages)) + 1
	for i, msg := range messages {
		if want := first + int64(i); msg.Seq != want {
			t.Fatalf("message %d has Seq %d, want %d: retention must be the newest contiguous run", i, msg.Seq, want)
		}
	}
}

func TestByteLimitTrimLeavesHeadroom(t *testing.T) {
	t.Parallel()

	store, warnings := newTrimStore()
	appended, _ := appendUntilFirstTrim(t, store)

	var added int64
	for range 200 {
		before := store.totalBytes
		seen := len(warnings.records)
		appended++
		mustAppend(t, store, trimTestScope, state.Message{Text: trimTestText, FromID: 1, MessageID: appended})
		after := store.totalBytes
		if len(warnings.records) > seen {
			// The size with the new message and before the trim.
			after = warnings.records[len(warnings.records)-1]["bytes_before"]
		}
		added += after - before
	}

	limit := 1 + added/(trimTestBudget/32)
	if got := int64(len(warnings.records) - 1); got > limit {
		t.Fatalf("%d trim warnings after the first for %d added bytes, want at most %d", got, added, limit)
	}
	var trimmed int64
	for _, record := range warnings.records {
		trimmed += record["trimmed_messages"]
		if record["bytes_after"] >= record["bytes_before"] {
			t.Fatalf("bytes_after %d must be below bytes_before %d", record["bytes_after"], record["bytes_before"])
		}
	}
	if trimmed != store.counters.trimmedMessages {
		t.Fatalf("warnings report %d trimmed messages, the counter says %d", trimmed, store.counters.trimmedMessages)
	}
	if got := mustSnapshot(t, store, trimTestScope).ApproxBytes; got > trimTestBudget {
		t.Fatalf("ApproxBytes = %d, above the budget %d", got, trimTestBudget)
	}
	assertNewestRun(t, store, int64(appended))
}

func TestByteLimitTrimDoesNotOverTrim(t *testing.T) {
	t.Parallel()

	store, _ := newTrimStore()
	appended, largest := appendUntilFirstTrim(t, store)

	snapshot := mustSnapshot(t, store, trimTestScope)
	if floor := trimTestBudget - trimTestBudget/32 - largest; snapshot.ApproxBytes < floor {
		t.Fatalf("ApproxBytes = %d after the first pass, want at least %d", snapshot.ApproxBytes, floor)
	}
	if before := appended - 1; len(snapshot.Messages) <= before/2 {
		t.Fatalf("%d of %d messages retained, want more than half", len(snapshot.Messages), before)
	}
}

func TestByteLimitTrimUpdatesIndexOncePerPass(t *testing.T) {
	t.Parallel()

	store, warnings := newTrimStore()
	appended, _ := appendUntilFirstTrim(t, store)

	drops := countIndexDrops(store)
	trimmedBefore := store.counters.trimmedMessages
	warnedBefore := len(warnings.records)
	large := strings.Repeat("filler ", 40_000)
	mustAppend(t, store, trimTestScope, state.Message{Text: large, FromID: 1, MessageID: appended + 1})

	if dropped := store.counters.trimmedMessages - trimmedBefore; dropped < 100 {
		t.Fatalf("the test needs a pass that drops many messages, dropped %d", dropped)
	}
	if *drops != 1 {
		t.Fatalf("%d index operations in one pass, want 1", *drops)
	}
	if got := len(warnings.records) - warnedBefore; got != 1 {
		t.Fatalf("%d warnings in one pass, want 1", got)
	}
	assertNewestRun(t, store, int64(appended+1))
}

func TestByteLimitTrimAccountingStaysExact(t *testing.T) {
	t.Parallel()

	store, _ := newTrimStore()
	next := 0
	appendOne := func(isMe bool) int {
		next++
		mustAppend(t, store, trimTestScope, state.Message{Text: trimTestText, FromID: 1, MessageID: next, IsMe: isMe})

		return next
	}
	// A bot message takes a user reaction, a user message the bot's.
	var reacted []int
	appendReacted := func() {
		botID := appendOne(true)
		userID := appendOne(false)
		reaction := state.Reaction{UserID: 5, Name: "reactor", Emoji: "👍"}
		if !reactionResolved(t, store, trimTestChatID, botID, 5, int64(botID), []state.Reaction{reaction}) {
			t.Fatalf("no user reaction on message %d", botID)
		}
		if !botReactionResolved(t, store, trimTestScope, userID, state.Reaction{UserID: 99, Emoji: "🔥"}) {
			t.Fatalf("no bot reaction on message %d", userID)
		}
		reacted = append(reacted, botID, userID)
	}

	for range 5 {
		appendReacted()
	}
	mustRememberSearchURLs(t, store, trimTestScope, []string{"https://a.example/", "https://b.example/"})
	if !commitSummary(t, store, trimTestScope, "summary of the head", 8, mustSnapshot(t, store, trimTestScope).Revision) {
		t.Fatal("summary commit rejected")
	}
	for store.totalBytes < trimTestBudget-64<<10 {
		appendOne(false)
	}
	for range 5 {
		appendReacted()
	}
	if store.counters.trimmedMessages != 0 {
		t.Fatal("the setup must stay within the budget")
	}
	for store.counters.trimmedMessages == 0 {
		appendOne(false)
	}

	key := scopeKey(trimTestScope)
	bucket := store.streams[key]
	var expected int64
	retained := make(map[int]bool, len(bucket.messages))
	for _, msg := range bucket.messages {
		expected += messageApproxBytes(msg) + messageIDRecordApproxBytes
		retained[msg.MessageID] = true
	}
	expected += buildSearchIndex(bucket.messages).bytes
	expected += int64(len(bucket.reactionSeq)) * reactionSeqRecordApproxBytes
	expected += int64(len(bucket.earlierSummary))
	for _, url := range bucket.searchURLs {
		expected += int64(len(url))
	}
	if bucket.earlierSummary == "" || len(bucket.searchURLs) != 2 {
		t.Fatalf("the trim must keep the summary and the URLs, got %q and %d", bucket.earlierSummary, len(bucket.searchURLs))
	}
	if bucket.bytes != expected || store.totalBytes != expected {
		t.Fatalf("bucket.bytes = %d, totalBytes = %d, recomputed %d", bucket.bytes, store.totalBytes, expected)
	}

	trimmedReacted := 0
	for _, id := range reacted {
		if !retained[id] {
			trimmedReacted++
		}
	}
	if trimmedReacted != 10 {
		t.Fatalf("the first 10 reacted messages must be trimmed and the last 10 kept, trimmed %d", trimmedReacted)
	}
	if len(bucket.reactionSeq) != 5 {
		t.Fatalf("%d sequence records, want those of the 5 retained bot messages", len(bucket.reactionSeq))
	}
	for seqKey := range bucket.reactionSeq {
		if !retained[int(seqKey.messageID)] {
			t.Fatalf("a sequence record of trimmed message %d remains", seqKey.messageID)
		}
	}
	assertMessageIndexConsistent(t, store)

	result, err := store.AppendMessage(t.Context(), trimTestScope, state.Message{Text: "again", MessageID: reacted[0]})
	if err != nil || result.Status != state.AppendStored {
		t.Fatalf("re-appending a trimmed message ID = %v, %v; want AppendStored", result.Status, err)
	}
}

func TestByteLimitTrimKeepsNewestMessageWithinBudget(t *testing.T) {
	t.Parallel()

	t.Run("above the headroom target", func(t *testing.T) {
		t.Parallel()

		store, _ := newTrimStore()
		// Together with the large message these exceed the budget.
		for id := 1; id <= 100; id++ {
			mustAppend(t, store, trimTestScope, state.Message{Text: trimTestText, MessageID: id})
		}
		target := trimTestBudget - trimTestBudget/32
		large := strings.Repeat("filler ", int(target+16<<10)/7)
		mustAppend(t, store, trimTestScope, state.Message{Text: large, MessageID: 101})

		if store.counters.trimmedMessages != 100 {
			t.Fatalf("trimmed %d messages, want the 100 older ones", store.counters.trimmedMessages)
		}
		snapshot := mustSnapshot(t, store, trimTestScope)
		if len(snapshot.Messages) != 1 || snapshot.Messages[0].MessageID != 101 {
			t.Fatalf("only the newest message must remain, got %d", len(snapshot.Messages))
		}
		if snapshot.ApproxBytes <= target || snapshot.ApproxBytes > trimTestBudget {
			t.Fatalf("ApproxBytes = %d, want between the target %d and the budget %d", snapshot.ApproxBytes, target, trimTestBudget)
		}
	})

	t.Run("above the budget", func(t *testing.T) {
		t.Parallel()

		store, warnings := newTrimStore()
		for id := 1; id <= 100; id++ {
			mustAppend(t, store, trimTestScope, state.Message{Text: "small", MessageID: id})
		}
		large := strings.Repeat("filler ", int(trimTestBudget)/7+1)
		drops := countIndexDrops(store)
		mustAppend(t, store, trimTestScope, state.Message{Text: large, MessageID: 101})

		if got := len(mustSnapshot(t, store, trimTestScope).Messages); got != 0 {
			t.Fatalf("a message above the budget must leave the stream empty, got %d", got)
		}
		if store.totalBytes != 0 || store.counters.trimmedMessages != 101 {
			t.Fatalf("totalBytes = %d, trimmed = %d; want 0 and 101", store.totalBytes, store.counters.trimmedMessages)
		}
		if *drops != 1 {
			t.Fatalf("%d index operations in one pass, want 1", *drops)
		}
		if len(warnings.records) != 1 || warnings.records[0]["trimmed_messages"] != 101 {
			t.Fatalf("want one warning for 101 messages, got %v", warnings.records)
		}
	})
}

// What a pass frees is estimated exactly today. Should the accounting drift and
// leave the store over its budget with one message, that message goes too: the
// stream keeps its summary and search URLs instead of being evicted whole.
func TestByteLimitTrimAccountingDriftKeepsTheStream(t *testing.T) {
	t.Parallel()

	store, warnings := newTrimStore()
	for id := 1; id <= 100; id++ {
		mustAppend(t, store, trimTestScope, state.Message{Text: trimTestText, MessageID: id})
	}
	mustRememberSearchURLs(t, store, trimTestScope, []string{"https://a.example/"})

	// The first index operation frees less than estimated, by more than the
	// newest message leaves of the budget.
	drop := store.dropIndexHead
	drops := 0
	store.dropIndexHead = func(index *conversationSearchIndex, n int) {
		drop(index, n)
		if drops++; drops == 1 {
			index.bytes += trimTestBudget / 32
		}
	}
	target := trimTestBudget - trimTestBudget/32
	large := strings.Repeat("filler ", int(target+16<<10)/7)
	mustAppend(t, store, trimTestScope, state.Message{Text: large, MessageID: 101})

	if got := store.counters.streamEvictions; got != 0 {
		t.Fatalf("stream evictions = %d, want the stream kept", got)
	}
	if got := mustSearchURLs(t, store, trimTestScope); len(got) != 1 {
		t.Fatalf("search URLs = %q, want the remembered one", got)
	}
	if got := len(mustSnapshot(t, store, trimTestScope).Messages); got != 0 {
		t.Fatalf("%d messages retained, want none", got)
	}
	if store.totalBytes > trimTestBudget || store.counters.trimmedMessages != 101 {
		t.Fatalf("totalBytes = %d, trimmed = %d; want within the budget and 101", store.totalBytes, store.counters.trimmedMessages)
	}
	if len(warnings.records) != 1 || warnings.records[0]["trimmed_messages"] != 101 {
		t.Fatalf("want one warning for 101 messages, got %v", warnings.records)
	}
}

// The backing array outlives the reslice, so a trim must zero what it drops.
func TestByteLimitTrimReleasesDroppedMessages(t *testing.T) {
	t.Parallel()

	store, _ := newTrimStore()
	for id := 1; id <= 3; id++ {
		mustAppend(t, store, trimTestScope, state.Message{Text: "small", MessageID: id})
	}
	key := scopeKey(trimTestScope)
	bucket := store.streams[key]
	backing := bucket.messages

	store.trimBucketHead(key, bucket)

	if !reflect.DeepEqual(backing[0], state.Message{}) {
		t.Fatal("the trimmed message is still referenced by the backing array")
	}
	if len(bucket.messages) != 2 || bucket.messages[0].MessageID != 2 {
		t.Fatalf("unexpected retained messages: %d", len(bucket.messages))
	}
}

// countIndexDrops counts the passes' search index operations.
func countIndexDrops(store *ConversationStore) *int {
	drops := new(int)
	drop := store.dropIndexHead
	store.dropIndexHead = func(index *conversationSearchIndex, n int) {
		*drops++
		drop(index, n)
	}

	return drops
}

// A small budget has no headroom, so a pass must drop exactly as many messages
// as trimming one at a time on the real size does.
func TestByteLimitTrimSmallBudgetDropsNoMoreThanNeeded(t *testing.T) {
	t.Parallel()

	const budget = 4 << 10
	uniqueText := func(id int) string {
		var text strings.Builder
		for word := range 20 {
			fmt.Fprintf(&text, "u%dx%d ", id, word)
		}

		return text.String()
	}
	// newPair returns the store under test and a reference that never trims by
	// itself, with a check that trims the reference one message at a time and
	// compares the two.
	newPair := func() (*ConversationStore, *ConversationStore, func(t *testing.T)) {
		discard := slog.New(slog.NewTextHandler(io.Discard, nil))
		store := New(Config{HistoryMaxBytes: budget}, discard).conversations
		reference := New(Config{}, discard).conversations
		key := scopeKey(trimTestScope)

		return store, reference, func(t *testing.T) {
			t.Helper()

			for reference.totalBytes > budget {
				reference.trimBucketHead(key, reference.streams[key])
			}
			got, want := len(store.streams[key].messages), len(reference.streams[key].messages)
			if got != want || store.totalBytes != reference.totalBytes {
				t.Fatalf("%d messages and %d bytes retained, want %d and %d",
					got, store.totalBytes, want, reference.totalBytes)
			}
		}
	}

	texts := map[string]func(id int) string{
		"unique tokens":            uniqueText,
		"unique and shared tokens": func(id int) string { return uniqueText(id%3) + fmt.Sprintf("n%d", id) },
	}
	for name, text := range texts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			store, reference, check := newPair()
			for id := 1; id <= 60; id++ {
				for _, each := range []*ConversationStore{store, reference} {
					mustAppend(t, each, trimTestScope, state.Message{Text: text(id), MessageID: id})
				}
				check(t)
			}
			if store.counters.trimmedMessages == 0 {
				t.Fatal("the test needs trims")
			}
		})
	}

	// The oldest message carries many reaction records; the newest one is sized
	// across the range where dropping the oldest is only just enough.
	t.Run("reaction records", func(t *testing.T) {
		t.Parallel()

		for length := 100; length <= 3500; length += 100 {
			store, reference, check := newPair()
			for _, each := range []*ConversationStore{store, reference} {
				mustAppend(t, each, trimTestScope, state.Message{Text: "answer", MessageID: 1, IsMe: true})
				for user := int64(1); user <= 20; user++ {
					reactionResolved(t, each, trimTestChatID, 1, user, 1, []state.Reaction{{UserID: user, Emoji: "👍"}})
				}
				mustAppend(t, each, trimTestScope, state.Message{Text: "answer", MessageID: 2})
			}
			check(t)
			for _, each := range []*ConversationStore{store, reference} {
				mustAppend(t, each, trimTestScope, state.Message{Text: strings.Repeat(".", length), MessageID: 3})
			}
			check(t)
		}
	})
}
