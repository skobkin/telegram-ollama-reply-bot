package statetest

import (
	"fmt"
	"slices"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

func testAppendIsIdempotent(t *testing.T, newStore Factory) {
	t.Run("same chat and message ID across topics", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 10}
		mustStore(t, store, scope, userMsg(7, "first"))
		before := readAll(t, store, scope)

		if got := appendMsg(t, store, scope, userMsg(7, "second")); got != state.AppendAlreadyPresent {
			t.Fatalf("repeat append = %v, want AppendAlreadyPresent", got)
		}
		after := readAll(t, store, scope)
		if len(after.Messages) != 1 || after.Messages[0].Text != "first" {
			t.Fatalf("the first stored message must be kept unchanged, got %d messages", len(after.Messages))
		}
		if after.Revision != before.Revision {
			t.Fatalf("a duplicate must not change the revision: %d -> %d", before.Revision, after.Revision)
		}

		// The dedupe is chat-wide, not per topic, and creates no stream.
		topic := state.ConversationScope{ChatID: 10, TopicID: 3}
		if got := appendMsg(t, store, topic, userMsg(7, "other topic")); got != state.AppendAlreadyPresent {
			t.Fatalf("same chat, other topic = %v, want AppendAlreadyPresent", got)
		}
		assertEmpty(t, store, topic, "after a duplicate into another topic")
		if got := readAll(t, store, topic).Revision; got != 0 {
			t.Fatalf("a duplicate must not create the other topic's stream, revision %d", got)
		}
	})

	t.Run("message ID zero is never deduplicated", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 10}

		for range 2 {
			mustStore(t, store, scope, state.Message{Text: "same"})
		}
		if got := len(readAll(t, store, scope).Messages); got != 2 {
			t.Fatalf("both messages without an ID must be kept, got %d", got)
		}
	})

	t.Run("same message ID in another chat is stored", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		for _, chatID := range []int64{10, 11} {
			scope := state.ConversationScope{ChatID: chatID}
			mustStore(t, store, scope, userMsg(7, "hello"))
			if got := len(readAll(t, store, scope).Messages); got != 1 {
				t.Fatalf("chat %d: want 1 message, got %d", chatID, got)
			}
		}
	})

	t.Run("reset forgets message IDs", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		root := state.ConversationScope{ChatID: 1}
		topic := state.ConversationScope{ChatID: 1, TopicID: 9}
		mustStore(t, store, root, userMsg(5, "root"))
		mustStore(t, store, topic, userMsg(6, "topic"))

		reset(t, store, root)
		mustStore(t, store, root, userMsg(5, "again"))
		if got := appendMsg(t, store, topic, userMsg(6, "dup")); got != state.AppendAlreadyPresent {
			t.Fatalf("Reset of another scope must keep this scope's IDs, got %v", got)
		}

		resetChat(t, store, 1)
		mustStore(t, store, root, userMsg(5, "after chat reset"))
		mustStore(t, store, topic, userMsg(6, "after chat reset"))
	})

	t.Run("trimmed message ID can be stored again", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryMaxBytes: tightByteLimit})
		scope := state.ConversationScope{ChatID: 1}
		for id := 1; id <= 8; id++ {
			mustStore(t, store, scope, userMsg(id, bulky(fmt.Sprintf("m%d", id))))
		}
		retained := readAll(t, store, scope).Messages
		if len(retained) == 0 || len(retained) == 8 || retained[0].MessageID == 1 {
			t.Fatalf("the test needs a trimmed head, got %d of 8 messages retained", len(retained))
		}

		// A retained ID is still a duplicate; the trimmed one is new again.
		last := retained[len(retained)-1].MessageID
		if got := appendMsg(t, store, scope, userMsg(last, "dup")); got != state.AppendAlreadyPresent {
			t.Fatalf("retained ID %d = %v, want AppendAlreadyPresent", last, got)
		}
		mustStore(t, store, scope, userMsg(1, "again"))
		tail := readAll(t, store, scope).Messages
		if got := tail[len(tail)-1]; got.MessageID != 1 || got.Text != "again" {
			t.Fatalf("the re-stored message must be the newest, got id %d", got.MessageID)
		}
	})

	t.Run("evicted message ID can be stored again", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryStreamsMax: 1})
		first := state.ConversationScope{ChatID: 1}
		mustStore(t, store, first, userMsg(5, "old"))
		mustStore(t, store, state.ConversationScope{ChatID: 2}, userMsg(6, "newer"))

		mustStore(t, store, first, userMsg(5, "again"))
		if got := appendMsg(t, store, first, userMsg(5, "dup")); got != state.AppendAlreadyPresent {
			t.Fatalf("the re-stored ID must be deduplicated again, got %v", got)
		}
	})

	// An ID that left with its stream is free chat-wide, so it can come back in
	// a different topic of the same chat, and is deduplicated there.
	t.Run("evicted by stream count, stored in another topic", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryStreamsMax: 1})
		evicted := state.ConversationScope{ChatID: 1, TopicID: 1}
		other := state.ConversationScope{ChatID: 1, TopicID: 2}
		mustStore(t, store, evicted, userMsg(5, "old"))
		mustStore(t, store, state.ConversationScope{ChatID: 2}, userMsg(6, "pushes the first stream out"))
		assertEmpty(t, store, evicted, "after eviction")

		requireMovedTopic(t, store, 5, other, evicted)
	})

	t.Run("evicted by byte limit, stored in another topic", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryMaxBytes: tightByteLimit})
		evicted := state.ConversationScope{ChatID: 1, TopicID: 1}
		other := state.ConversationScope{ChatID: 1, TopicID: 2}
		mustStore(t, store, evicted, userMsg(5, bulky("old")))
		mustStore(t, store, state.ConversationScope{ChatID: 2}, userMsg(6, bulky("second")))
		mustStore(t, store, state.ConversationScope{ChatID: 3}, userMsg(7, bulky("third")))
		assertEmpty(t, store, evicted, "after the byte limit evicted the oldest stream")

		requireMovedTopic(t, store, 5, other, evicted)
	})
}

// requireMovedTopic re-appends an evicted message ID into another topic of the
// same chat: it is stored there, deduplicated afterwards, and does not come
// back to the topic it was evicted from.
func requireMovedTopic(t *testing.T, store state.ConversationStore, id int, other, evicted state.ConversationScope) {
	t.Helper()

	mustStore(t, store, other, userMsg(id, "moved"))
	if got := readAll(t, store, other).Messages; len(got) != 1 || got[0].MessageID != id || got[0].Text != "moved" {
		t.Fatalf("the re-appended message must land in the other topic, got %d messages", len(got))
	}

	if got := appendMsg(t, store, other, userMsg(id, "dup")); got != state.AppendAlreadyPresent {
		t.Fatalf("same topic again = %v, want AppendAlreadyPresent", got)
	}
	if got := appendMsg(t, store, evicted, userMsg(id, "dup")); got != state.AppendAlreadyPresent {
		t.Fatalf("the original topic = %v, want AppendAlreadyPresent (the ID lives in the other topic now)", got)
	}
	if got := readAll(t, store, other).Messages; len(got) != 1 || got[0].Text != "moved" {
		t.Fatalf("a duplicate must keep the stored message, got %d messages", len(got))
	}
	assertEmpty(t, store, evicted, "after a duplicate into the original topic")
}

func testSearchURLsBoundedAndDroppedWithStream(t *testing.T, newStore Factory) {
	const (
		first  = "https://a.example/"
		second = "https://b.example/"
	)

	t.Run("scoped, ordered and deduplicated", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 1, TopicID: 2}
		others := []state.ConversationScope{{ChatID: 1, TopicID: 3}, {ChatID: 4, TopicID: 2}}
		for i, each := range append([]state.ConversationScope{scope}, others...) {
			mustStore(t, store, each, userMsg(i+1, "hi"))
		}

		rememberURLs(t, store, scope, first, second, first, "")

		// Oldest first; seeing a URL again makes it the newest.
		if got := searchURLs(t, store, scope); !slices.Equal(got, []string{second, first}) {
			t.Fatalf("search urls = %q", got)
		}
		for _, other := range others {
			if got := searchURLs(t, store, other); len(got) != 0 {
				t.Fatalf("scope %+v sees foreign urls: %q", other, got)
			}
		}
	})

	t.Run("newest entries win a fixed bound", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 1}
		mustStore(t, store, scope, userMsg(1, "hi"))

		// The store bounds the set at a fixed size well below this count; the
		// test only assumes that bound is smaller than 1000 entries.
		const total = 1000
		url := func(i int) string { return fmt.Sprintf("https://example.com/%04d", i) }
		for i := range total {
			rememberURLs(t, store, scope, url(i))
		}

		got := searchURLs(t, store, scope)
		if len(got) == 0 || len(got) >= total {
			t.Fatalf("the set must be bounded below %d and keep something, kept %d", total, len(got))
		}
		if got[len(got)-1] != url(total-1) || slices.Contains(got, url(0)) {
			t.Fatalf("the newest URLs must survive and the oldest drop, got %d urls from %q to %q", len(got), got[0], got[len(got)-1])
		}
		if !slices.IsSorted(got) {
			t.Fatal("URLs must stay in insertion order, oldest first")
		}
	})

	t.Run("a conversation is needed", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 1}

		rememberURLs(t, store, scope, first)

		if got := searchURLs(t, store, scope); len(got) != 0 {
			t.Fatalf("urls stored without a conversation: %q", got)
		}
		if got := readAll(t, store, scope); len(got.Messages) != 0 || got.Revision != 0 {
			t.Fatal("remembering URLs must not create a stream")
		}
	})

	dropped := map[string]func(t *testing.T, store state.ConversationStore, scope state.ConversationScope){
		"reset": func(t *testing.T, store state.ConversationStore, scope state.ConversationScope) {
			t.Helper()
			reset(t, store, scope)
		},
		"reset chat": func(t *testing.T, store state.ConversationStore, scope state.ConversationScope) {
			t.Helper()
			resetChat(t, store, scope.ChatID)
		},
	}
	for name, drop := range dropped {
		t.Run("dropped by "+name, func(t *testing.T) {
			t.Parallel()

			store := newStore(t, Limits{})
			scope := state.ConversationScope{ChatID: 1}
			mustStore(t, store, scope, userMsg(1, "hi"))
			rememberURLs(t, store, scope, first)

			drop(t, store, scope)
			mustStore(t, store, scope, userMsg(2, "again"))

			if got := searchURLs(t, store, scope); len(got) != 0 {
				t.Fatalf("%s kept urls: %q", name, got)
			}
		})
	}

	t.Run("dropped with an evicted stream", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryStreamsMax: 1})
		scope := state.ConversationScope{ChatID: 1}
		mustStore(t, store, scope, userMsg(1, "hi"))
		rememberURLs(t, store, scope, first)

		mustStore(t, store, state.ConversationScope{ChatID: 2}, userMsg(2, "pushes the first stream out"))
		mustStore(t, store, scope, userMsg(3, "back"))

		if got := searchURLs(t, store, scope); len(got) != 0 {
			t.Fatalf("eviction kept urls: %q", got)
		}
	})
}

func testResetAndResetChat(t *testing.T, newStore Factory) {
	// populated builds chat 1 (root and topic 42) and chat 2, each with a
	// summary, remembered URLs and a bot message that can be reacted to.
	populated := func(t *testing.T) (store state.ConversationStore, root, topic, other state.ConversationScope) {
		t.Helper()

		store = newStore(t, Limits{})
		root = state.ConversationScope{ChatID: 1}
		topic = state.ConversationScope{ChatID: 1, TopicID: 42}
		other = state.ConversationScope{ChatID: 2}
		for i, scope := range []state.ConversationScope{root, topic, other} {
			mustStore(t, store, scope, botMsg(10+i, "unique marker"))
			mustStore(t, store, scope, userMsg(20+i, "second message"))
			if !commit(t, store, scope, "summary", 1, readAll(t, store, scope).Revision) {
				t.Fatalf("seeding a summary for %+v failed", scope)
			}
			rememberURLs(t, store, scope, "https://a.example/")
		}

		return store, root, topic, other
	}

	requireGone := func(t *testing.T, store state.ConversationStore, scope state.ConversationScope, botID int) {
		t.Helper()

		assertEmpty(t, store, scope, "after the reset")
		if got := search(t, store, scope, state.HistorySearchQuery{Keywords: []string{"unique"}}); len(got) != 0 {
			t.Fatalf("scope %+v still searchable after the reset: %d matches", scope, len(got))
		}
		if got := searchURLs(t, store, scope); len(got) != 0 {
			t.Fatalf("scope %+v kept URLs after the reset: %q", scope, got)
		}
		like := []state.Reaction{{UserID: 5, Emoji: "👍"}}
		if got := reactUser(t, store, scope.ChatID, botID, 5, 1, like); got != state.ReactionTargetMissing {
			t.Fatalf("a reaction on a reset message = %v, want ReactionTargetMissing", got)
		}
	}

	requireKept := func(t *testing.T, store state.ConversationStore, scope state.ConversationScope) {
		t.Helper()

		snapshot := readAll(t, store, scope)
		if len(snapshot.Messages) != 2 || snapshot.EarlierSummary != "summary" {
			t.Fatalf("scope %+v must be untouched: %d messages, summary %q", scope, len(snapshot.Messages), snapshot.EarlierSummary)
		}
		if got := search(t, store, scope, state.HistorySearchQuery{Keywords: []string{"unique"}}); len(got) != 1 {
			t.Fatalf("scope %+v lost its search index: %d matches", scope, len(got))
		}
		if got := searchURLs(t, store, scope); len(got) != 1 {
			t.Fatalf("scope %+v lost its URLs: %q", scope, got)
		}
	}

	t.Run("reset drops one scope", func(t *testing.T) {
		t.Parallel()

		store, root, topic, other := populated(t)
		before := readAll(t, store, root).Revision

		reset(t, store, topic)

		requireGone(t, store, topic, 11)
		requireKept(t, store, root)
		requireKept(t, store, other)
		if got := readAll(t, store, root).Revision; got != before {
			t.Fatalf("a reset of another scope changed the revision: %d -> %d", before, got)
		}
	})

	t.Run("reset chat drops every topic of the chat", func(t *testing.T) {
		t.Parallel()

		store, root, topic, other := populated(t)

		resetChat(t, store, 1)

		requireGone(t, store, root, 10)
		requireGone(t, store, topic, 11)
		requireKept(t, store, other)
	})

	t.Run("a reset scope starts over", func(t *testing.T) {
		t.Parallel()

		store, root, _, _ := populated(t)
		old := readAll(t, store, root).Revision

		reset(t, store, root)
		mustStore(t, store, root, userMsg(10, "fresh"))

		fresh := readAll(t, store, root)
		if len(fresh.Messages) != 1 || fresh.EarlierSummary != "" {
			t.Fatalf("a reset scope must start empty, got %d messages and summary %q", len(fresh.Messages), fresh.EarlierSummary)
		}
		if fresh.Revision == 0 || fresh.Revision == old {
			t.Fatalf("revision after a reset = %d, must be new (old %d) and not 0", fresh.Revision, old)
		}
	})

	t.Run("resetting nothing is fine", func(t *testing.T) {
		t.Parallel()

		store, root, topic, _ := populated(t)

		reset(t, store, state.ConversationScope{ChatID: 99})
		resetChat(t, store, 99)
		reset(t, store, topic)
		reset(t, store, topic)
		resetChat(t, store, 1)
		resetChat(t, store, 1)

		assertEmpty(t, store, root, "after the chat reset")
	})
}

func testStreamCountEviction(t *testing.T, newStore Factory) {
	t.Run("oldest chat is evicted", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryStreamsMax: 2})
		first := state.ConversationScope{ChatID: 1}
		second := state.ConversationScope{ChatID: 2}
		third := state.ConversationScope{ChatID: 3}
		mustStore(t, store, first, botMsg(10, "unique marker"))
		if !commit(t, store, first, "summary", 1, readAll(t, store, first).Revision) {
			t.Fatal("seeding a summary failed")
		}
		rememberURLs(t, store, first, "https://a.example/")
		stale := readAll(t, store, first).Revision
		mustStore(t, store, second, userMsg(20, "second"))

		mustStore(t, store, third, userMsg(30, "third"))

		assertEmpty(t, store, first, "after the stream-count eviction")
		if got := search(t, store, first, state.HistorySearchQuery{Keywords: []string{"unique"}}); len(got) != 0 {
			t.Fatalf("an evicted stream is still searchable: %d matches", len(got))
		}
		if got := searchURLs(t, store, first); len(got) != 0 {
			t.Fatalf("an evicted stream kept its URLs: %q", got)
		}
		if got := reactUser(t, store, 1, 10, 5, 1, []state.Reaction{{UserID: 5, Emoji: "👍"}}); got != state.ReactionTargetMissing {
			t.Fatalf("a reaction on an evicted message = %v, want ReactionTargetMissing", got)
		}
		if commit(t, store, first, "late", 1, stale) {
			t.Fatal("a summary commit against an evicted stream must be rejected")
		}
		for _, scope := range []state.ConversationScope{second, third} {
			if got := len(readAll(t, store, scope).Messages); got != 1 {
				t.Fatalf("scope %+v must be retained, holds %d messages", scope, got)
			}
		}
	})

	t.Run("topics count as streams", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryStreamsMax: 2})
		for topic := range 3 {
			mustStore(t, store, state.ConversationScope{ChatID: 1, TopicID: topic}, userMsg(topic+1, "hi"))
		}

		assertEmpty(t, store, state.ConversationScope{ChatID: 1, TopicID: 0}, "after eviction")
		for topic := 1; topic <= 2; topic++ {
			if got := len(readAll(t, store, state.ConversationScope{ChatID: 1, TopicID: topic}).Messages); got != 1 {
				t.Fatalf("topic %d must be retained, holds %d messages", topic, got)
			}
		}
	})

	t.Run("an evicted scope can start again", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryStreamsMax: 1})
		first := state.ConversationScope{ChatID: 1}
		mustStore(t, store, first, userMsg(1, "old"))
		old := readAll(t, store, first).Revision
		mustStore(t, store, state.ConversationScope{ChatID: 2}, userMsg(2, "newer"))

		mustStore(t, store, first, userMsg(3, "back"))

		snapshot := readAll(t, store, first)
		if len(snapshot.Messages) != 1 || snapshot.Messages[0].Text != "back" {
			t.Fatalf("an evicted scope must restart empty, got %d messages", len(snapshot.Messages))
		}
		if snapshot.Revision == old {
			t.Fatalf("a recreated stream repeated revision %d", old)
		}
	})
}

func testByteLimitTrimsOldest(t *testing.T, newStore Factory) {
	t.Run("a single stream loses its head", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryMaxBytes: tightByteLimit})
		scope := state.ConversationScope{ChatID: 1}
		mustStore(t, store, scope, botMsg(1, bulky("alpha")))
		mustStore(t, store, scope, userMsg(2, bulky("bravo")))
		before := readAll(t, store, scope)
		if len(before.Messages) != 2 {
			t.Fatalf("two bulky messages must fit the limit, %d retained", len(before.Messages))
		}

		for id := 3; id <= 8; id++ {
			mustStore(t, store, scope, userMsg(id, bulky(fmt.Sprintf("marker%d", id))))
		}

		snapshot := readAll(t, store, scope)
		ids := messageIDs(snapshot.Messages)
		if len(ids) == 0 || len(ids) >= 8 {
			t.Fatalf("the head must be trimmed but not everything, retained %v", ids)
		}
		// What is retained is the newest contiguous run, in order.
		want := make([]int, 0, len(ids))
		for id := 9 - len(ids); id <= 8; id++ {
			want = append(want, id)
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("retained %v, want the newest run %v", ids, want)
		}

		// Trimmed messages are gone from search, reactions and the dedupe index.
		if got := search(t, store, scope, state.HistorySearchQuery{Keywords: []string{"alpha"}}); len(got) != 0 {
			t.Fatalf("a trimmed message is still searchable: %v", matchIDs(got))
		}
		// Fuzzy matching may add its neighbours (marker7), so only the hit matters.
		if got := search(t, store, scope, state.HistorySearchQuery{Keywords: []string{"marker8"}}); len(got) == 0 || got[0].Message.MessageID != 8 {
			t.Fatalf("the newest message must stay searchable and rank first, got %v", matchIDs(got))
		}
		if got := reactUser(t, store, 1, 1, 5, 1, []state.Reaction{{UserID: 5, Emoji: "👍"}}); got != state.ReactionTargetMissing {
			t.Fatalf("a reaction on a trimmed message = %v, want ReactionTargetMissing", got)
		}
	})

	t.Run("the oldest stream goes first", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryMaxBytes: tightByteLimit})
		scopes := []state.ConversationScope{{ChatID: 1}, {ChatID: 2}, {ChatID: 3}}
		for i, scope := range scopes {
			mustStore(t, store, scope, botMsg(i+1, bulky(fmt.Sprintf("stream%d", i+1))))
		}

		assertEmpty(t, store, scopes[0], "after the byte limit evicted the oldest stream")
		if got := reactUser(t, store, 1, 1, 5, 1, []state.Reaction{{UserID: 5, Emoji: "👍"}}); got != state.ReactionTargetMissing {
			t.Fatalf("a reaction on an evicted message = %v, want ReactionTargetMissing", got)
		}
		for _, scope := range scopes[1:] {
			if got := len(readAll(t, store, scope).Messages); got != 1 {
				t.Fatalf("scope %+v must be retained, holds %d messages", scope, got)
			}
		}
	})

	t.Run("reactions count toward the limit", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{HistoryMaxBytes: tightByteLimit})
		scope := state.ConversationScope{ChatID: 1}
		mustStore(t, store, scope, botMsg(1, bulky("one")))
		mustStore(t, store, scope, botMsg(2, bulky("two")))
		if got := len(readAll(t, store, scope).Messages); got != 2 {
			t.Fatalf("two bulky messages must fit the limit, %d retained", got)
		}

		// Reactions carry text-sized payloads; a few of them push the stream
		// over the limit and trim its head, but not the reacted message itself.
		for user := int64(1); user <= 6; user++ {
			reaction := state.Reaction{UserID: user, Name: bulky("reactor")[:200], Username: "user", Emoji: "👍"}
			reactUser(t, store, 1, 2, user, 1, []state.Reaction{reaction})
		}

		ids := messageIDs(readAll(t, store, scope).Messages)
		if len(ids) == 0 || ids[0] == 1 {
			t.Fatalf("reaction bytes must count toward the limit and trim the head, retained %v", ids)
		}
	})
}
