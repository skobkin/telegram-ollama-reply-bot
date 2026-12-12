package statetest

import (
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

func like(userID int64) []state.Reaction {
	return []state.Reaction{{UserID: userID, Emoji: "👍"}}
}

func testUserReactionsReplaceAndRejectStale(t *testing.T, newStore Factory) {
	t.Run("found across topics, user messages are no target", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		root := state.ConversationScope{ChatID: 100}
		topic := state.ConversationScope{ChatID: 100, TopicID: 77}
		mustStore(t, store, root, userMsg(10, "user question"))
		mustStore(t, store, topic, botMsg(11, "bot answer"))
		// The same ID in another chat must never be touched.
		mustStore(t, store, state.ConversationScope{ChatID: 101}, botMsg(11, "other chat"))

		// Reaction updates carry no topic: the lookup spans the chat's streams.
		reactions := []state.Reaction{{UserID: 42, Name: "Alice", Emoji: "👍"}}
		if got := reactUser(t, store, 100, 11, 42, 10, reactions); got != state.ReactionApplied {
			t.Fatalf("reaction on the bot message = %v, want ReactionApplied", got)
		}

		got := readAll(t, store, topic).Messages[0].Reactions
		if len(got) != 1 || got[0].UserID != 42 || got[0].Emoji != "👍" || got[0].Name != "Alice" {
			t.Fatalf("unexpected reactions on the bot reply: %+v", got)
		}
		if got[0].UpdatedAt.IsZero() {
			t.Fatal("the reaction timestamp must be set")
		}
		if got := readAll(t, store, state.ConversationScope{ChatID: 101}).Messages[0].Reactions; len(got) != 0 {
			t.Fatalf("another chat must stay untouched: %+v", got)
		}

		if got := reactUser(t, store, 100, 10, 42, 11, []state.Reaction{{UserID: 42, Emoji: "👎"}}); got != state.ReactionTargetMissing {
			t.Fatalf("reaction on a user message = %v, want ReactionTargetMissing", got)
		}
		if got := readAll(t, store, root).Messages[0].Reactions; len(got) != 0 {
			t.Fatalf("a user message must not gain reactions: %+v", got)
		}
	})

	t.Run("per user replace and remove", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 200}
		mustStore(t, store, scope, botMsg(20, "answer"))

		reactUser(t, store, 200, 20, 1, 20, []state.Reaction{{UserID: 1, Emoji: "👍"}})
		reactUser(t, store, 200, 20, 1, 21, []state.Reaction{{UserID: 1, Emoji: "👎"}})
		reactUser(t, store, 200, 20, 2, 22, []state.Reaction{{UserID: 2, Emoji: "🔥"}})

		reactions := readAll(t, store, scope).Messages[0].Reactions
		if len(reactions) != 2 || reactions[0].UserID != 1 || reactions[0].Emoji != "👎" || reactions[1].UserID != 2 || reactions[1].Emoji != "🔥" {
			t.Fatalf("per-user replace failed: %+v", reactions)
		}

		// A set of several emoji replaces wholesale too.
		reactUser(t, store, 200, 20, 2, 23, []state.Reaction{{UserID: 2, Emoji: "🎉"}, {UserID: 2, Emoji: "🙏"}})
		if got := countByUser(readAll(t, store, scope).Messages[0].Reactions, 2); got != 2 {
			t.Fatalf("user 2 must hold the two reactions of the last update, got %d", got)
		}

		// An empty slice removes only that user's reactions.
		if got := reactUser(t, store, 200, 20, 1, 24, nil); got != state.ReactionApplied {
			t.Fatalf("removal = %v, want ReactionApplied", got)
		}
		reactions = readAll(t, store, scope).Messages[0].Reactions
		if countByUser(reactions, 1) != 0 || countByUser(reactions, 2) != 2 {
			t.Fatalf("removal must keep other users: %+v", reactions)
		}
	})

	t.Run("unmapped targets", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 300}
		mustStore(t, store, scope, botMsg(30, "answer"))
		before := readAll(t, store, scope)

		cases := []struct {
			name      string
			chatID    int64
			messageID int
		}{
			{"unknown message", 300, 999},
			{"other chat", 400, 30},
			{"zero message ID", 300, 0},
			{"negative message ID", 300, -5},
		}
		for i, tc := range cases {
			if got := reactUser(t, store, tc.chatID, tc.messageID, 1, int64(30+i), like(1)); got != state.ReactionTargetMissing {
				t.Fatalf("%s = %v, want ReactionTargetMissing", tc.name, got)
			}
		}

		after := readAll(t, store, scope)
		if len(after.Messages[0].Reactions) != 0 || after.Revision != before.Revision {
			t.Fatalf("unmapped targets must not modify history: %+v, revision %d -> %d", after.Messages[0].Reactions, before.Revision, after.Revision)
		}
	})

	t.Run("stale updates are rejected", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 600}
		mustStore(t, store, scope, botMsg(60, "answer"))

		react := func(seq int64, emoji string) state.ReactionStatus {
			return reactUser(t, store, 600, 60, 1, seq, []state.Reaction{{UserID: 1, Emoji: emoji}})
		}
		current := func() []state.Reaction { return readAll(t, store, scope).Messages[0].Reactions }

		if got := react(5, "👍"); got != state.ReactionApplied {
			t.Fatalf("first update = %v, want ReactionApplied", got)
		}
		applied := readAll(t, store, scope).Revision

		// The same or an older update ID is settled but not applied.
		if got := react(5, "👎"); got != state.ReactionStale {
			t.Fatalf("repeated update ID = %v, want ReactionStale", got)
		}
		if got := react(3, "👎"); got != state.ReactionStale {
			t.Fatalf("older update ID = %v, want ReactionStale", got)
		}
		if got := current(); len(got) != 1 || got[0].Emoji != "👍" {
			t.Fatalf("stale updates must not change reactions: %+v", got)
		}
		if got := readAll(t, store, scope).Revision; got != applied {
			t.Fatalf("a stale update must not change the revision: %d -> %d", applied, got)
		}

		// Staleness is per user: another user's older update ID still applies.
		if got := reactUser(t, store, 600, 60, 2, 1, like(2)); got != state.ReactionApplied {
			t.Fatalf("another user's update = %v, want ReactionApplied", got)
		}

		// A newer change applies, including a removal, and the removal keeps
		// its update ID so a later stale addition cannot resurrect the reaction.
		if got := react(6, "👎"); got != state.ReactionApplied {
			t.Fatalf("newer update = %v, want ReactionApplied", got)
		}
		if got := reactUser(t, store, 600, 60, 1, 7, nil); got != state.ReactionApplied {
			t.Fatalf("newer removal = %v, want ReactionApplied", got)
		}
		if got := react(2, "👍"); got != state.ReactionStale {
			t.Fatalf("stale addition after a removal = %v, want ReactionStale", got)
		}
		if countByUser(current(), 1) != 0 {
			t.Fatalf("the removed reaction must stay removed: %+v", current())
		}
		if countByUser(current(), 2) != 1 {
			t.Fatalf("the other user's reaction must stay: %+v", current())
		}
	})

	t.Run("a reaction inside the summarized prefix invalidates the summary", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 700}
		mustStore(t, store, scope, botMsg(70, "summarized answer"))
		mustStore(t, store, scope, botMsg(71, "later bot answer"))
		if !commit(t, store, scope, "summary mentioning no reactions", 1, readAll(t, store, scope).Revision) {
			t.Fatal("summary commit must be accepted")
		}

		// The summary embeds the old reaction rendering, so it is dropped.
		if got := reactUser(t, store, 700, 70, 1, 10, like(1)); got != state.ReactionApplied {
			t.Fatalf("reaction = %v, want ReactionApplied", got)
		}
		snapshot := readAll(t, store, scope)
		if snapshot.EarlierSummary != "" || snapshot.SummaryMessageCount != 0 {
			t.Fatal("a reaction inside the summarized prefix must invalidate the summary")
		}

		// A reaction outside the prefix leaves the summary intact.
		if !commit(t, store, scope, "fresh summary", 1, snapshot.Revision) {
			t.Fatal("a commit against unchanged history must be accepted")
		}
		if got := reactUser(t, store, 700, 71, 2, 11, like(2)); got != state.ReactionApplied {
			t.Fatalf("reaction = %v, want ReactionApplied", got)
		}
		snapshot = readAll(t, store, scope)
		if snapshot.EarlierSummary != "fresh summary" || snapshot.SummaryMessageCount != 1 {
			t.Fatal("a reaction outside the summarized prefix must keep the summary")
		}
	})

	t.Run("a reaction rejects an in-flight summary commit", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 800}
		mustStore(t, store, scope, botMsg(80, "answer with reactions"))
		mustStore(t, store, scope, userMsg(81, "later"))
		built := readAll(t, store, scope)

		// The reaction arrives while the summarizer awaits the LLM.
		reactUser(t, store, 800, 80, 1, 10, like(1))

		if commit(t, store, scope, "stale summary", 2, built.Revision) {
			t.Fatal("a summary commit after a reaction change must be rejected")
		}
		snapshot := readAll(t, store, scope)
		if snapshot.EarlierSummary != "" || snapshot.SummaryMessageCount != 0 {
			t.Fatal("a stale summary must not be restored")
		}
		if snapshot.Revision == built.Revision {
			t.Fatal("an applied reaction must change the revision")
		}
		if !commit(t, store, scope, "fresh summary", 2, snapshot.Revision) {
			t.Fatal("a commit against the post-change revision must be accepted")
		}
	})
}

func countByUser(reactions []state.Reaction, userID int64) int {
	count := 0
	for _, reaction := range reactions {
		if reaction.UserID == userID {
			count++
		}
	}

	return count
}

// botActor is the bot identity the SetBotReaction tests react as.
var botActor = state.Reaction{UserID: 999, Name: "MyBot", Username: "mybot"}

func botWith(emoji string) state.Reaction {
	reaction := botActor
	reaction.Emoji = emoji

	return reaction
}

func testBotReactionIsIdempotent(t *testing.T, newStore Factory) {
	t.Run("recorded on a user message only", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 900}
		mustStore(t, store, scope, userMsg(90, "terrible pun"))

		if got := reactBot(t, store, scope, 90, botWith("😂")); got != state.ReactionApplied {
			t.Fatalf("bot reaction = %v, want ReactionApplied", got)
		}

		msg := readAll(t, store, scope).Messages[0]
		if len(msg.Reactions) != 1 {
			t.Fatalf("want exactly one reaction, got %+v", msg.Reactions)
		}
		got := msg.Reactions[0]
		if got.UserID != 999 || got.Name != "MyBot" || got.Username != "mybot" || got.Emoji != "😂" {
			t.Fatalf("unexpected bot reaction: %+v", got)
		}
		if got.UpdatedAt.IsZero() {
			t.Fatal("the reaction timestamp must be set")
		}
		if msg.Text != "terrible pun" || msg.FromID != 1 || msg.IsMe {
			t.Fatalf("a bot reaction must not touch the message itself: %+v", msg)
		}

		// Bot messages are never targets of the outgoing path.
		mustStore(t, store, scope, botMsg(91, "bot answer"))
		if got := reactBot(t, store, scope, 91, botWith("👍")); got != state.ReactionTargetMissing {
			t.Fatalf("bot reaction on a bot message = %v, want ReactionTargetMissing", got)
		}
		if got := readAll(t, store, scope).Messages[1].Reactions; len(got) != 0 {
			t.Fatalf("a bot message must not gain reactions: %+v", got)
		}
	})

	t.Run("replaces only the bot entry", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 910}
		// A user message that already carries another user's reaction and the
		// bot's previous one.
		mustStore(t, store, scope, state.Message{
			MessageID: 92, Text: "question", FromID: 1,
			Reactions: []state.Reaction{
				{UserID: 7, Name: "Alice", Emoji: "🔥"},
				botWith("😐"),
			},
		})

		if got := reactBot(t, store, scope, 92, botWith("👍")); got != state.ReactionApplied {
			t.Fatalf("bot reaction = %v, want ReactionApplied", got)
		}

		reactions := readAll(t, store, scope).Messages[0].Reactions
		if len(reactions) != 2 {
			t.Fatalf("the bot entry must be replaced, not added: %+v", reactions)
		}
		if reactions[0].UserID != 7 || reactions[0].Emoji != "🔥" {
			t.Fatalf("other users' reactions must be preserved: %+v", reactions)
		}
		if reactions[1].UserID != 999 || reactions[1].Emoji != "👍" {
			t.Fatalf("the bot entry must be replaced, not duplicated: %+v", reactions)
		}
	})

	t.Run("identical reaction changes nothing", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 920}
		mustStore(t, store, scope, userMsg(93, "thanks"))

		if got := reactBot(t, store, scope, 93, botWith("🙏")); got != state.ReactionApplied {
			t.Fatalf("first record = %v, want ReactionApplied", got)
		}
		before := readAll(t, store, scope)

		if got := reactBot(t, store, scope, 93, botWith("🙏")); got != state.ReactionUnchanged {
			t.Fatalf("identical re-record = %v, want ReactionUnchanged", got)
		}
		after := readAll(t, store, scope)
		if after.Revision != before.Revision {
			t.Fatalf("an identical re-record must not change the revision: %d -> %d", before.Revision, after.Revision)
		}
		if got := len(after.Messages[0].Reactions); got != 1 {
			t.Fatalf("an identical re-record must not duplicate entries, got %d", got)
		}

		// A renamed bot with the same emoji is a real change.
		renamed := botWith("🙏")
		renamed.Name = "MyBot v2"
		if got := reactBot(t, store, scope, 93, renamed); got != state.ReactionApplied {
			t.Fatalf("renamed re-record = %v, want ReactionApplied", got)
		}
		changed := readAll(t, store, scope)
		if changed.Revision <= before.Revision {
			t.Fatalf("an applied change must advance the revision: %d -> %d", before.Revision, changed.Revision)
		}
		if got := changed.Messages[0].Reactions; len(got) != 1 || got[0].Name != "MyBot v2" {
			t.Fatalf("a renamed re-record must update the entry: %+v", got)
		}
	})

	t.Run("unmapped targets", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 930}
		mustStore(t, store, scope, userMsg(94, "hello"))
		before := readAll(t, store, scope)

		cases := []struct {
			name      string
			scope     state.ConversationScope
			messageID int
		}{
			{"unknown message", scope, 999},
			{"other chat", state.ConversationScope{ChatID: 999}, 94},
			{"other topic of the chat", state.ConversationScope{ChatID: 930, TopicID: 5}, 94},
			{"zero message ID", scope, 0},
			{"negative message ID", scope, -5},
		}
		for _, tc := range cases {
			if got := reactBot(t, store, tc.scope, tc.messageID, botWith("👍")); got != state.ReactionTargetMissing {
				t.Fatalf("%s = %v, want ReactionTargetMissing", tc.name, got)
			}
		}

		after := readAll(t, store, scope)
		if len(after.Messages[0].Reactions) != 0 || after.Revision != before.Revision {
			t.Fatal("unmapped targets must not modify history")
		}
		assertEmpty(t, store, state.ConversationScope{ChatID: 930, TopicID: 5}, "after a missed bot reaction")
	})

	t.Run("a reaction inside the summarized prefix invalidates the summary", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 940}
		mustStore(t, store, scope, userMsg(95, "summarized question"))
		mustStore(t, store, scope, userMsg(96, "later question"))
		if !commit(t, store, scope, "summary mentioning no reactions", 1, readAll(t, store, scope).Revision) {
			t.Fatal("summary commit must be accepted")
		}

		if got := reactBot(t, store, scope, 95, botWith("😂")); got != state.ReactionApplied {
			t.Fatalf("bot reaction = %v, want ReactionApplied", got)
		}
		snapshot := readAll(t, store, scope)
		if snapshot.EarlierSummary != "" || snapshot.SummaryMessageCount != 0 {
			t.Fatal("a bot reaction inside the summarized prefix must invalidate the summary")
		}

		// A reaction outside the prefix leaves the summary intact; the commit
		// carries the revision current at commit time.
		if !commit(t, store, scope, "fresh summary", 1, snapshot.Revision) {
			t.Fatal("a commit against unchanged history must be accepted")
		}
		if got := reactBot(t, store, scope, 96, botWith("👍")); got != state.ReactionApplied {
			t.Fatalf("bot reaction = %v, want ReactionApplied", got)
		}
		snapshot = readAll(t, store, scope)
		if snapshot.EarlierSummary != "fresh summary" || snapshot.SummaryMessageCount != 1 {
			t.Fatal("a bot reaction outside the summarized prefix must keep the summary")
		}
	})

	t.Run("a reaction rejects an in-flight summary commit", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		scope := state.ConversationScope{ChatID: 950}
		mustStore(t, store, scope, userMsg(97, "question"))
		built := readAll(t, store, scope)

		// The bot reacts while the summarizer awaits the LLM.
		reactBot(t, store, scope, 97, botWith("🤔"))

		if commit(t, store, scope, "stale summary", 1, built.Revision) {
			t.Fatal("a summary commit after a bot reaction must be rejected")
		}
		if got := readAll(t, store, scope).EarlierSummary; got != "" {
			t.Fatal("a stale summary must not be restored")
		}
		if !commit(t, store, scope, "fresh summary", 1, readAll(t, store, scope).Revision) {
			t.Fatal("a commit with the current revision must be accepted")
		}
	})
}
