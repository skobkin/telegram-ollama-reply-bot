package memory

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

func newDedupeStores(cfg Config) *Stores {
	if cfg.ImageCacheMaxBytes == 0 {
		cfg.ImageCacheMaxBytes = 1 << 20
	}

	return New(cfg, slog.New(slog.NewJSONHandler(io.Discard, nil)))
}

func appendStatus(t testing.TB, store state.ConversationStore, scope state.ConversationScope, msg state.Message) state.AppendStatus {
	t.Helper()

	result, err := store.AppendMessage(t.Context(), scope, msg)
	if err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	return result.Status
}

// assertMessageIndexConsistent checks the dedupe index against the streams it
// describes: every record points to a retained message, every retained
// positive-ID message has exactly one record, and the byte totals add up.
func assertMessageIndexConsistent(t testing.TB, store *ConversationStore) {
	t.Helper()

	store.mu.RLock()
	defer store.mu.RUnlock()

	retained := 0
	var bucketBytes int64
	for key, bucket := range store.streams {
		bucketBytes += bucket.bytes
		for _, msg := range bucket.messages {
			if msg.MessageID <= 0 {
				continue
			}
			retained++
			if got := store.ids[bucket.scope.ChatID][msg.MessageID]; got != key {
				t.Fatalf("message %d of stream %q is indexed under %q", msg.MessageID, key, got)
			}
		}
	}

	indexed := 0
	for chatID, perChat := range store.ids {
		if len(perChat) == 0 {
			t.Fatalf("chat %d keeps an empty id map", chatID)
		}
		indexed += len(perChat)
	}
	if indexed != retained {
		t.Fatalf("index holds %d records for %d retained identified messages", indexed, retained)
	}
	if bucketBytes != store.totalBytes {
		t.Fatalf("bucket bytes %d do not add up to the store total %d", bucketBytes, store.totalBytes)
	}
}

func TestAppendSameMessageIDTwiceIsAlreadyPresent(t *testing.T) {
	t.Parallel()

	stores := newDedupeStores(Config{})
	store := stores.Conversations()
	scope := state.ConversationScope{ChatID: 10}

	if got := appendStatus(t, store, scope, state.Message{MessageID: 7, Text: "first"}); got != state.AppendStored {
		t.Fatalf("first append: want AppendStored, got %v", got)
	}
	before := mustSnapshot(t, store, scope)

	if got := appendStatus(t, store, scope, state.Message{MessageID: 7, Text: "second"}); got != state.AppendAlreadyPresent {
		t.Fatalf("repeat append: want AppendAlreadyPresent, got %v", got)
	}

	after := mustSnapshot(t, store, scope)
	if len(after.Messages) != 1 || after.Messages[0].Text != "first" {
		t.Fatalf("the first stored message must be kept unchanged: %#v", after.Messages)
	}
	if after.Revision != before.Revision || after.ApproxBytes != before.ApproxBytes {
		t.Fatalf("a duplicate must change nothing: before %+v, after %+v", before, after)
	}

	// The dedupe is chat-wide, not per topic.
	topic := state.ConversationScope{ChatID: 10, TopicID: 3}
	if got := appendStatus(t, store, topic, state.Message{MessageID: 7, Text: "other topic"}); got != state.AppendAlreadyPresent {
		t.Fatalf("same chat, other topic: want AppendAlreadyPresent, got %v", got)
	}
	if got := len(mustSnapshot(t, store, topic).Messages); got != 0 {
		t.Fatalf("a duplicate must not create or fill another topic stream, got %d messages", got)
	}
	assertMessageIndexConsistent(t, stores.conversations)
}

func TestAppendWithoutMessageIDIsNeverDeduplicated(t *testing.T) {
	t.Parallel()

	stores := newDedupeStores(Config{})
	store := stores.Conversations()
	scope := state.ConversationScope{ChatID: 10}

	for range 2 {
		if got := appendStatus(t, store, scope, state.Message{Text: "same"}); got != state.AppendStored {
			t.Fatalf("an append without a message ID must be stored, got %v", got)
		}
	}

	if got := len(mustSnapshot(t, store, scope).Messages); got != 2 {
		t.Fatalf("both ID-less messages must be kept, got %d", got)
	}
	if got := len(stores.conversations.ids); got != 0 {
		t.Fatalf("ID-less messages must not be indexed, got %d chats", got)
	}
	assertMessageIndexConsistent(t, stores.conversations)
}

func TestSameMessageIDInAnotherChatIsStored(t *testing.T) {
	t.Parallel()

	stores := newDedupeStores(Config{})
	store := stores.Conversations()

	for _, chatID := range []int64{10, 11} {
		scope := state.ConversationScope{ChatID: chatID}
		if got := appendStatus(t, store, scope, state.Message{MessageID: 7, Text: "hello"}); got != state.AppendStored {
			t.Fatalf("chat %d: want AppendStored, got %v", chatID, got)
		}
		if got := len(mustSnapshot(t, store, scope).Messages); got != 1 {
			t.Fatalf("chat %d: want 1 message, got %d", chatID, got)
		}
	}
	assertMessageIndexConsistent(t, stores.conversations)
}

func TestMessageIDForgottenAfterTrimAndReset(t *testing.T) {
	t.Parallel()

	t.Run("stream eviction", func(t *testing.T) {
		t.Parallel()

		stores := newDedupeStores(Config{HistoryStreamsMax: 1})
		store := stores.Conversations()

		first := state.ConversationScope{ChatID: 1}
		appendStatus(t, store, first, state.Message{MessageID: 5, Text: "old"})
		appendStatus(t, store, state.ConversationScope{ChatID: 2}, state.Message{MessageID: 6, Text: "newer"})

		if got := appendStatus(t, store, first, state.Message{MessageID: 5, Text: "again"}); got != state.AppendStored {
			t.Fatalf("an evicted message ID must be storable again, got %v", got)
		}
		assertMessageIndexConsistent(t, stores.conversations)
	})

	t.Run("head trim", func(t *testing.T) {
		t.Parallel()

		stores := newDedupeStores(Config{HistoryMaxBytes: 1500})
		store := stores.Conversations()
		scope := state.ConversationScope{ChatID: 1}
		filler := strings.Repeat("x", 200)

		for id := 1; id <= 12; id++ {
			appendStatus(t, store, scope, state.Message{MessageID: id, Text: filler})
		}
		messages := mustSnapshot(t, store, scope).Messages
		if len(messages) == 0 || len(messages) == 12 || messages[0].MessageID == 1 {
			t.Fatalf("expected the head to be trimmed, got %d messages", len(messages))
		}
		assertMessageIndexConsistent(t, stores.conversations)

		if got := appendStatus(t, store, scope, state.Message{MessageID: 1, Text: "again"}); got != state.AppendStored {
			t.Fatalf("a trimmed message ID must be storable again, got %v", got)
		}
		assertMessageIndexConsistent(t, stores.conversations)
	})

	t.Run("reset", func(t *testing.T) {
		t.Parallel()

		stores := newDedupeStores(Config{})
		store := stores.Conversations()
		scope := state.ConversationScope{ChatID: 1}
		appendStatus(t, store, scope, state.Message{MessageID: 5, Text: "old"})

		mustReset(t, store, scope)
		if got := len(stores.conversations.ids); got != 0 {
			t.Fatalf("Reset must drop the index records, %d chats left", got)
		}
		if got := appendStatus(t, store, scope, state.Message{MessageID: 5, Text: "again"}); got != state.AppendStored {
			t.Fatalf("a reset message ID must be storable again, got %v", got)
		}
		assertMessageIndexConsistent(t, stores.conversations)
	})

	t.Run("reset chat", func(t *testing.T) {
		t.Parallel()

		stores := newDedupeStores(Config{})
		store := stores.Conversations()
		root := state.ConversationScope{ChatID: 1}
		topic := state.ConversationScope{ChatID: 1, TopicID: 9}
		appendStatus(t, store, root, state.Message{MessageID: 5, Text: "root"})
		appendStatus(t, store, topic, state.Message{MessageID: 6, Text: "topic"})

		mustResetChat(t, store, 1)
		if got := len(stores.conversations.ids); got != 0 {
			t.Fatalf("ResetChat must drop the index records, %d chats left", got)
		}
		for id, scope := range map[int]state.ConversationScope{5: root, 6: topic} {
			if got := appendStatus(t, store, scope, state.Message{MessageID: id, Text: "again"}); got != state.AppendStored {
				t.Fatalf("message %d must be storable after ResetChat, got %v", id, got)
			}
		}
		assertMessageIndexConsistent(t, stores.conversations)
	})
}

func TestMessageIDIndexIsAccounted(t *testing.T) {
	t.Parallel()

	const count = 5
	identified := newDedupeStores(Config{})
	plain := newDedupeStores(Config{})
	scope := state.ConversationScope{ChatID: 10}

	for i := 1; i <= count; i++ {
		appendStatus(t, identified.Conversations(), scope, state.Message{MessageID: i, Text: "same text"})
		appendStatus(t, plain.Conversations(), scope, state.Message{Text: "same text"})
	}

	withIDs := mustSnapshot(t, identified.Conversations(), scope).ApproxBytes
	withoutIDs := mustSnapshot(t, plain.Conversations(), scope).ApproxBytes
	if got, want := withIDs-withoutIDs, int64(count*messageIDRecordApproxBytes); got != want {
		t.Fatalf("the index must cost %d bytes per identified message: got %d extra bytes, want %d", messageIDRecordApproxBytes, got, want)
	}
	if got := identified.conversations.totalBytes; got != withIDs {
		t.Fatalf("store total %d must equal the only stream's bytes %d", got, withIDs)
	}

	mustReset(t, identified.Conversations(), scope)
	if got := identified.conversations.totalBytes; got != 0 {
		t.Fatalf("resetting the only stream must return the total to 0, got %d", got)
	}
	assertMessageIndexConsistent(t, identified.conversations)
}

func TestMessageIDIndexBytesReturnAfterEvictionAndTrim(t *testing.T) {
	t.Parallel()

	stores := newDedupeStores(Config{HistoryMaxBytes: 1500})
	store := stores.Conversations()
	scope := state.ConversationScope{ChatID: 1}
	filler := strings.Repeat("x", 200)

	for id := 1; id <= 30; id++ {
		appendStatus(t, store, scope, state.Message{MessageID: id, Text: filler})
		assertMessageIndexConsistent(t, stores.conversations)
	}

	mustResetChat(t, store, 1)
	if got := stores.conversations.totalBytes; got != 0 {
		t.Fatalf("total must return to 0 after trims and a reset, got %d", got)
	}
}

func TestMessageIDIndexIsRebuiltAfterSubstantialPrune(t *testing.T) {
	t.Parallel()

	stores := newDedupeStores(Config{HistoryMaxBytes: 1 << 20})
	store := stores.Conversations()
	conversations := stores.conversations
	const total = 64

	topics := make([]state.ConversationScope, 0, total)
	for i := 1; i <= total; i++ {
		scope := state.ConversationScope{ChatID: 1, TopicID: i}
		topics = append(topics, scope)
		appendStatus(t, store, scope, state.Message{MessageID: i, Text: "m"})
	}
	if got := conversations.idsPeak[1]; got != total {
		t.Fatalf("peak must track the high-water record count, got %d", got)
	}

	for _, scope := range topics[:total-4] {
		mustReset(t, store, scope)
	}

	if got := conversations.idsPeak[1]; got >= total {
		t.Fatalf("a substantial prune must rebuild the map and reset the peak, got %d", got)
	}
	if got := len(conversations.ids[1]); got != 4 {
		t.Fatalf("the survivors must be kept, got %d", got)
	}
	assertMessageIndexConsistent(t, conversations)

	for _, scope := range topics[total-4:] {
		mustReset(t, store, scope)
	}
	if len(conversations.ids) != 0 || len(conversations.idsPeak) != 0 {
		t.Fatalf("an emptied chat must leave no index state: ids=%d peak=%d", len(conversations.ids), len(conversations.idsPeak))
	}
}

func TestSetMessageReactionsFindsBucketThroughIndex(t *testing.T) {
	t.Parallel()

	stores := newDedupeStores(Config{})
	store := stores.Conversations()
	// Same message ID in another chat must never be touched.
	appendStatus(t, store, state.ConversationScope{ChatID: 2}, state.Message{MessageID: 9, IsMe: true, Text: "other chat"})
	topic := state.ConversationScope{ChatID: 1, TopicID: 4}
	appendStatus(t, store, topic, state.Message{MessageID: 9, IsMe: true, Text: "answer"})

	if !reactionResolved(t, store, 1, 9, 5, 1, []state.Reaction{{UserID: 5, Emoji: "👍"}}) {
		t.Fatal("reaction on an indexed message must resolve")
	}
	if got := mustSnapshot(t, store, topic).Messages[0].Reactions; len(got) != 1 {
		t.Fatalf("reaction must land in the topic stream, got %#v", got)
	}
	if got := mustSnapshot(t, store, state.ConversationScope{ChatID: 2}).Messages[0].Reactions; len(got) != 0 {
		t.Fatalf("another chat must stay untouched, got %#v", got)
	}

	// A user message with that ID is not a reaction target for incoming updates.
	appendStatus(t, store, state.ConversationScope{ChatID: 3}, state.Message{MessageID: 9, Text: "user"})
	if reactionResolved(t, store, 3, 9, 5, 1, []state.Reaction{{UserID: 5, Emoji: "👍"}}) {
		t.Fatal("SetMessageReactions must still require the bot's own message")
	}
}
