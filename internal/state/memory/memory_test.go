package memory

import (
	"io"
	"log/slog"
	"reflect"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

func TestConversationStoreKeepsFullRawHistoryUntilGlobalLimits(t *testing.T) {
	t.Parallel()

	stores := New(Config{
		HistoryStreamsMax:  8,
		HistoryMaxBytes:    1 << 20,
		ImageCacheMaxBytes: 1 << 20,
	}, slog.New(slog.NewJSONHandler(io.Discard, nil)))

	scope := state.ConversationScope{ChatID: 10}
	store := stores.Conversations()
	mustAppend(t, store, scope, state.Message{Text: "one", FromID: 1})
	mustAppend(t, store, scope, state.Message{Text: "two", FromID: 2})
	mustAppend(t, store, scope, state.Message{Text: "three", FromID: 3})

	snapshot := mustSnapshot(t, store, scope)
	if len(snapshot.Messages) != 3 {
		t.Fatalf("expected 3 messages, got %d", len(snapshot.Messages))
	}
}

func TestConversationStoreSeparatesTopics(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	baseScope := state.ConversationScope{ChatID: 100, TopicID: 0}
	topicScope := state.ConversationScope{ChatID: 100, TopicID: 77}
	mustAppend(t, store, baseScope, state.Message{Text: "chat-root"})
	mustAppend(t, store, topicScope, state.Message{Text: "topic-only"})
	if !commitSummary(t, store, topicScope, "topic-summary", 1, mustSnapshot(t, store, topicScope).Revision) {
		t.Fatal("expected topic summary commit to succeed")
	}

	baseSnapshot := mustSnapshot(t, store, baseScope)
	if len(baseSnapshot.Messages) != 1 || baseSnapshot.Messages[0].Text != "chat-root" {
		t.Fatalf("unexpected base scope snapshot: %#v", baseSnapshot.Messages)
	}

	topicSnapshot := mustSnapshot(t, store, topicScope)
	if len(topicSnapshot.Messages) != 1 || topicSnapshot.Messages[0].Text != "topic-only" {
		t.Fatalf("unexpected topic scope snapshot: %#v", topicSnapshot.Messages)
	}
	if topicSnapshot.EarlierSummary != "topic-summary" || topicSnapshot.SummarizedThrough != 1 {
		t.Fatalf("unexpected topic summary state: %#v", topicSnapshot)
	}
}

func TestConversationStoreTrimsOversizedSingleScopeAndKeepsSummary(t *testing.T) {
	t.Parallel()

	stores := New(Config{
		HistoryMaxBytes:    700,
		HistoryStreamsMax:  8,
		ImageCacheMaxBytes: 1 << 20,
	}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()
	scope := state.ConversationScope{ChatID: 10}

	mustAppend(t, store, scope, state.Message{Text: "first message that is long enough", FromID: 1})
	mustAppend(t, store, scope, state.Message{Text: "second message that is also long enough", FromID: 2})
	if !commitSummary(t, store, scope, "cached summary", 1, mustSnapshot(t, store, scope).Revision) {
		t.Fatal("expected cached summary commit to succeed")
	}
	committed := mustSnapshot(t, store, scope)
	mustAppend(t, store, scope, state.Message{Text: "third message that forces trimming by bytes", FromID: 3})

	snapshot := mustSnapshot(t, store, scope)
	if len(snapshot.Messages) == 0 {
		t.Fatal("expected some raw history to remain after trimming")
	}
	if snapshot.Messages[0].Text == "first message that is long enough" {
		t.Fatalf("expected oldest message to be trimmed, got %#v", snapshot.Messages)
	}
	// A head trim keeps the summary and the revision; it reports a gap only
	// when an uncovered message (seq 2) was trimmed too.
	if snapshot.EarlierSummary != "cached summary" || snapshot.SummarizedThrough != 1 {
		t.Fatalf("expected the summary to survive the head trim, got %q through %d", snapshot.EarlierSummary, snapshot.SummarizedThrough)
	}
	if wantGap := snapshot.Messages[0].Seq > 2; snapshot.Gap != wantGap {
		t.Fatalf("gap = %v with first retained seq %d, want %v", snapshot.Gap, snapshot.Messages[0].Seq, wantGap)
	}
	if snapshot.Revision != committed.Revision {
		t.Fatalf("a head trim must not change the revision: %d -> %d", committed.Revision, snapshot.Revision)
	}
}

func TestConversationStoreSearchIndexCountsTowardApproxBytes(t *testing.T) {
	t.Parallel()

	stores := New(Config{
		HistoryStreamsMax:  8,
		HistoryMaxBytes:    1 << 20,
		ImageCacheMaxBytes: 1 << 20,
	}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	scope := state.ConversationScope{ChatID: 10}
	store := stores.Conversations()
	msg := state.Message{Text: "Appointments are listed here", FromID: 1}
	mustAppend(t, store, scope, msg)

	snapshot := mustSnapshot(t, store, scope)
	if snapshot.ApproxBytes <= messageApproxBytes(msg) {
		t.Fatalf("expected search index overhead in approx bytes, got %d", snapshot.ApproxBytes)
	}
}

func TestConversationStoreResetChatDropsAllScopes(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	mustAppend(t, store, state.ConversationScope{ChatID: 1, TopicID: 0}, state.Message{Text: "root"})
	mustAppend(t, store, state.ConversationScope{ChatID: 1, TopicID: 42}, state.Message{Text: "topic"})
	mustAppend(t, store, state.ConversationScope{ChatID: 2, TopicID: 0}, state.Message{Text: "other chat"})

	mustResetChat(t, store, 1)

	if got := len(mustSnapshot(t, store, state.ConversationScope{ChatID: 1, TopicID: 0}).Messages); got != 0 {
		t.Fatalf("expected root scope reset, got %d messages", got)
	}
	if got := len(mustSnapshot(t, store, state.ConversationScope{ChatID: 1, TopicID: 42}).Messages); got != 0 {
		t.Fatalf("expected topic scope reset, got %d messages", got)
	}
	if got := len(mustSnapshot(t, store, state.ConversationScope{ChatID: 2, TopicID: 0}).Messages); got != 1 {
		t.Fatalf("expected other chat intact, got %d messages", got)
	}
}

func TestImageStoreExpiresEntries(t *testing.T) {
	t.Parallel()

	stores := New(Config{
		ImageCacheTTL:      15 * time.Millisecond,
		ImageCacheMaxBytes: 1 << 20,
	}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Images()
	meta := &state.ImageMeta{FileUniqueID: "unique"}

	if err := store.Set(t.Context(), meta, "description"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if _, ok, err := store.Get(t.Context(), meta); err != nil || !ok {
		t.Fatalf("Get = %v, %v; want the description in cache", ok, err)
	}

	time.Sleep(25 * time.Millisecond)

	if _, ok, err := store.Get(t.Context(), meta); err != nil || ok {
		t.Fatalf("Get = %v, %v; want the description expired", ok, err)
	}
}

func TestConversationStoreSetMessageReactionsAcrossTopics(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	// The bot reply lives in a topic stream; reaction updates carry no topic,
	// so the lookup must find it across the chat's streams.
	baseScope := state.ConversationScope{ChatID: 100, TopicID: 0}
	topicScope := state.ConversationScope{ChatID: 100, TopicID: 77}
	mustAppend(t, store, baseScope, state.Message{Text: "user question", FromID: 1, MessageID: 10})
	mustAppend(t, store, topicScope, state.Message{IsMe: true, MessageID: 11, Text: "bot answer"})

	if !reactionResolved(t, store, 100, 11, 42, 10, []state.Reaction{{UserID: 42, Name: "Alice", Emoji: "👍"}}) {
		t.Fatalf("expected the bot message to be found")
	}

	snapshot := mustSnapshot(t, store, topicScope)
	if len(snapshot.Messages[0].Reactions) != 1 || snapshot.Messages[0].Reactions[0].Emoji != "👍" {
		t.Fatalf("unexpected reactions on bot reply: %#v", snapshot.Messages[0].Reactions)
	}
	if snapshot.Messages[0].Reactions[0].UpdatedAt.IsZero() {
		t.Fatalf("expected reaction timestamp to be set")
	}

	// User messages are never reaction targets.
	if reactionResolved(t, store, 100, 10, 42, 11, []state.Reaction{{UserID: 42, Emoji: "👎"}}) {
		t.Fatalf("user message must not be a reaction target")
	}
	if len(mustSnapshot(t, store, baseScope).Messages[0].Reactions) != 0 {
		t.Fatalf("user message must not gain reactions")
	}
}

func TestConversationStoreSetMessageReactionsPerUserReplaceAndRemove(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 200}
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 20, Text: "answer"})

	reactionResolved(t, store, 200, 20, 1, 20, []state.Reaction{{UserID: 1, Emoji: "👍"}})
	reactionResolved(t, store, 200, 20, 1, 21, []state.Reaction{{UserID: 1, Emoji: "👎"}})
	reactionResolved(t, store, 200, 20, 2, 22, []state.Reaction{{UserID: 2, Emoji: "🔥"}})

	reactions := mustSnapshot(t, store, scope).Messages[0].Reactions
	if len(reactions) != 2 || reactions[0].UserID != 1 || reactions[0].Emoji != "👎" || reactions[1].UserID != 2 {
		t.Fatalf("per-user replace failed: %#v", reactions)
	}

	// Empty slice removes only that user's reactions.
	if !reactionResolved(t, store, 200, 20, 1, 23, nil) {
		t.Fatalf("expected removal to report the message as found")
	}
	reactions = mustSnapshot(t, store, scope).Messages[0].Reactions
	if len(reactions) != 1 || reactions[0].UserID != 2 {
		t.Fatalf("removal must keep other users: %#v", reactions)
	}
}

func TestConversationStoreSetMessageReactionsUnmapped(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 300}
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 30, Text: "answer with no message id"})

	if reactionResolved(t, store, 300, 999, 1, 30, []state.Reaction{{UserID: 1, Emoji: "👍"}}) {
		t.Fatalf("unknown message ID must not be found")
	}
	if reactionResolved(t, store, 400, 30, 1, 31, []state.Reaction{{UserID: 1, Emoji: "👍"}}) {
		t.Fatalf("other chat must not be searched")
	}
	if reactionResolved(t, store, 300, 0, 1, 32, nil) || reactionResolved(t, store, 300, -5, 1, 33, nil) {
		t.Fatalf("non-positive message IDs must be rejected")
	}
	if len(mustSnapshot(t, store, scope).Messages[0].Reactions) != 0 {
		t.Fatalf("unmapped targets must not modify history")
	}
}

func TestConversationStoreSetMessageReactionsGrowsApproxBytes(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 400}
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 40, Text: "answer"})

	before := mustSnapshot(t, store, scope).ApproxBytes
	reactionResolved(t, store, 400, 40, 1, 40, []state.Reaction{{UserID: 1, Name: "Alice", Username: "alice", Emoji: "👍"}})
	after := mustSnapshot(t, store, scope).ApproxBytes

	if after <= before {
		t.Fatalf("reactions must count toward approximate bytes: %d -> %d", before, after)
	}
}

func TestConversationStoreSetMessageReactionsConcurrent(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 500}
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 50, Text: "answer"})

	var wg sync.WaitGroup
	for userID := int64(1); userID <= 8; userID++ {
		wg.Add(1)
		go func(userID int64) {
			defer wg.Done()
			// One user at a time: each goroutine replaces its own reactions,
			// which is the shape concurrent Telegram updates arrive in.
			for i := 0; i < 50; i++ {
				emoji := "👍"
				if i%2 == 1 {
					emoji = "👎"
				}
				applyReactionFromGoroutine(t, store, 500, 50, userID, int64(1000+i), []state.Reaction{{UserID: userID, Emoji: emoji}})
			}
		}(userID)
	}
	wg.Wait()

	reactions := mustSnapshot(t, store, scope).Messages[0].Reactions
	if len(reactions) != 8 {
		t.Fatalf("each user must keep exactly one reaction, got %d: %#v", len(reactions), reactions)
	}
	for _, reaction := range reactions {
		if reaction.Emoji != "👍" && reaction.Emoji != "👎" {
			t.Fatalf("unexpected final reaction: %#v", reaction)
		}
	}
}

func TestConversationStoreSetMessageReactionsRejectStaleUpdates(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 600}
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 60, Text: "answer"})

	reaction := func(seq int64, emoji string) bool {
		reactions := []state.Reaction{{UserID: 1, Emoji: emoji}}

		return reactionResolved(t, store, 600, 60, 1, seq, reactions)
	}

	if !reaction(5, "👍") {
		t.Fatalf("first update must apply")
	}
	// Same or older sequence is reported as found but not applied.
	if !reaction(5, "👎") || !reaction(3, "👎") {
		t.Fatalf("stale update targets an existing message, so it reports found")
	}
	reactions := mustSnapshot(t, store, scope).Messages[0].Reactions
	if len(reactions) != 1 || reactions[0].Emoji != "👍" {
		t.Fatalf("stale updates must not change reactions: %#v", reactions)
	}

	// A newer change applies, including a removal; removals keep the
	// sequence so a later stale addition cannot resurrect the reaction.
	if !reaction(6, "👎") {
		t.Fatalf("newer update must apply")
	}
	if !reactionResolved(t, store, 600, 60, 1, 7, nil) {
		t.Fatalf("newer removal must apply")
	}
	if !reactionResolved(t, store, 600, 60, 1, 2, []state.Reaction{{UserID: 1, Emoji: "👍"}}) {
		t.Fatalf("stale addition targets an existing message, so it reports found")
	}
	if len(mustSnapshot(t, store, scope).Messages[0].Reactions) != 0 {
		t.Fatalf("removed reaction must stay removed")
	}
}

// botReaction is the canonical bot actor used by SetBotReaction tests.
var botReaction = state.Reaction{UserID: 999, Name: "MyBot", Username: "mybot"}

func TestConversationStoreSetBotReactionRecordsOnUserMessage(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 900}
	mustAppend(t, store, scope, state.Message{Text: "terrible pun", FromID: 1, MessageID: 90})

	if !botReactionResolved(t, store, scope, 90, withEmoji(botReaction, "😂")) {
		t.Fatalf("expected the user message to be found")
	}

	snapshot := mustSnapshot(t, store, scope)
	msg := snapshot.Messages[0]
	if len(msg.Reactions) != 1 {
		t.Fatalf("expected exactly one reaction, got %#v", msg.Reactions)
	}
	got := msg.Reactions[0]
	if got.UserID != 999 || got.Name != "MyBot" || got.Username != "mybot" || got.Emoji != "😂" {
		t.Fatalf("unexpected bot reaction: %#v", got)
	}
	if got.UpdatedAt.IsZero() {
		t.Fatalf("expected reaction timestamp to be set")
	}
	if msg.Text != "terrible pun" || msg.FromID != 1 || msg.IsMe {
		t.Fatalf("bot reaction must not touch message identity: %#v", msg)
	}

	// Bot messages are never targets of the outgoing path.
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 91, Text: "bot answer"})
	if botReactionResolved(t, store, scope, 91, withEmoji(botReaction, "👍")) {
		t.Fatalf("bot message must not be a bot-reaction target")
	}
	if len(mustSnapshot(t, store, scope).Messages[1].Reactions) != 0 {
		t.Fatalf("bot message must not gain reactions")
	}
}

func TestConversationStoreSetBotReactionReplacesOnlyBotEntry(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 910}
	// A user message that already carries another user's reaction and the
	// bot's previous reaction.
	mustAppend(t, store, scope, state.Message{
		Text: "question", FromID: 1, MessageID: 92,
		Reactions: []state.Reaction{
			{UserID: 7, Name: "Alice", Emoji: "🔥"},
			{UserID: 999, Name: "MyBot", Username: "mybot", Emoji: "😐"},
		},
	})

	if !botReactionResolved(t, store, scope, 92, withEmoji(botReaction, "👍")) {
		t.Fatalf("expected the target to be found")
	}

	reactions := mustSnapshot(t, store, scope).Messages[0].Reactions
	if len(reactions) != 2 {
		t.Fatalf("expected bot entry replaced in place, got %#v", reactions)
	}
	if reactions[0].UserID != 7 || reactions[0].Emoji != "🔥" {
		t.Fatalf("other users' reactions must be preserved: %#v", reactions)
	}
	if reactions[1].UserID != 999 || reactions[1].Emoji != "👍" {
		t.Fatalf("bot entry must be replaced, not duplicated: %#v", reactions)
	}
}

func TestConversationStoreSetBotReactionNoOpIdenticalSkipsAccounting(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 920}
	mustAppend(t, store, scope, state.Message{Text: "thanks", FromID: 1, MessageID: 93})

	if !botReactionResolved(t, store, scope, 93, withEmoji(botReaction, "🙏")) {
		t.Fatalf("expected first record to apply")
	}
	before := mustSnapshot(t, store, scope)

	// Identical recording is a no-op: no revision bump, no byte churn, no
	// duplicate entry.
	if !botReactionResolved(t, store, scope, 93, withEmoji(botReaction, "🙏")) {
		t.Fatalf("expected identical re-record to report the target as found")
	}
	after := mustSnapshot(t, store, scope)
	if after.Revision != before.Revision || after.ApproxBytes != before.ApproxBytes {
		t.Fatalf("identical re-record must not change accounting: rev %d -> %d, bytes %d -> %d",
			before.Revision, after.Revision, before.ApproxBytes, after.ApproxBytes)
	}
	if got := len(after.Messages[0].Reactions); got != 1 {
		t.Fatalf("identical re-record must not duplicate entries, got %d", got)
	}

	// A renamed bot (same emoji) is a real change and applies.
	renamed := state.Reaction{UserID: 999, Name: "MyBot v2", Username: "mybot"}
	if !botReactionResolved(t, store, scope, 93, withEmoji(renamed, "🙏")) {
		t.Fatalf("expected renamed re-record to apply")
	}
	renamedSnapshot := mustSnapshot(t, store, scope)
	if renamedSnapshot.Revision != before.Revision+1 {
		t.Fatalf("renamed re-record must bump the revision, %d -> %d", before.Revision, renamedSnapshot.Revision)
	}
	if got := renamedSnapshot.Messages[0].Reactions; len(got) != 1 || got[0].Name != "MyBot v2" {
		t.Fatalf("renamed re-record must update the entry: %#v", got)
	}
}

func TestConversationStoreSetBotReactionUnmapped(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 930}
	mustAppend(t, store, scope, state.Message{Text: "hello", FromID: 1, MessageID: 94})

	if botReactionResolved(t, store, state.ConversationScope{ChatID: 930}, 999, withEmoji(botReaction, "👍")) {
		t.Fatalf("unknown message ID must not be found")
	}
	if botReactionResolved(t, store, state.ConversationScope{ChatID: 999}, 94, withEmoji(botReaction, "👍")) {
		t.Fatalf("other chat scope must not be searched")
	}
	if botReactionResolved(t, store, state.ConversationScope{ChatID: 930, TopicID: 5}, 94, withEmoji(botReaction, "👍")) {
		t.Fatalf("topic scope must not see the base-topic stream")
	}
	if botReactionResolved(t, store, scope, 0, withEmoji(botReaction, "👍")) || botReactionResolved(t, store, scope, -5, withEmoji(botReaction, "👍")) {
		t.Fatalf("non-positive message IDs must be rejected")
	}
}

func TestConversationStoreSetBotReactionInvalidatesStaleSummary(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 940}
	mustAppend(t, store, scope, state.Message{Text: "summarized question", FromID: 1, MessageID: 95})
	mustAppend(t, store, scope, state.Message{Text: "later question", FromID: 2, MessageID: 96})
	if !commitSummary(t, store, scope, "summary mentioning no reactions", 1, mustSnapshot(t, store, scope).Revision) {
		t.Fatal("expected summary commit to succeed")
	}

	// The reacted message sits inside the summarized prefix: the cached
	// summary embeds the old reaction rendering, so it must be dropped.
	if !botReactionResolved(t, store, scope, 95, withEmoji(botReaction, "😂")) {
		t.Fatalf("expected bot reaction to apply")
	}
	snapshot := mustSnapshot(t, store, scope)
	if snapshot.EarlierSummary != "" || snapshot.SummarizedThrough != 0 {
		t.Fatalf("summary must be invalidated by a bot reaction inside the summarized prefix: %#v", snapshot)
	}

	// A bot reaction outside the summarized prefix leaves the summary
	// intact; the commit must carry the revision current at commit time.
	fresh := mustSnapshot(t, store, scope)
	if !commitSummary(t, store, scope, "fresh summary", 1, fresh.Revision) {
		t.Fatalf("summary commit against unchanged history must be accepted")
	}
	if !botReactionResolved(t, store, scope, 96, withEmoji(botReaction, "👍")) {
		t.Fatalf("expected bot reaction to apply")
	}
	snapshot = mustSnapshot(t, store, scope)
	if snapshot.EarlierSummary != "fresh summary" || snapshot.SummarizedThrough != 1 {
		t.Fatalf("summary must survive a bot reaction outside the summarized prefix: %#v", snapshot)
	}
}

func TestConversationStoreSummaryCommitRejectedAfterBotReaction(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 950}
	mustAppend(t, store, scope, state.Message{Text: "question", FromID: 1, MessageID: 97})

	built := mustSnapshot(t, store, scope)
	if !commitSummary(t, store, scope, "summary without reactions", 1, built.Revision) {
		t.Fatalf("commit against unchanged history must be accepted")
	}

	// The bot reacts while the summarizer is awaiting the LLM.
	botReactionResolved(t, store, scope, 97, withEmoji(botReaction, "🤔"))

	// The in-flight commit carries the old revision and must be rejected.
	if commitSummary(t, store, scope, "stale summary", 1, built.Revision) {
		t.Fatalf("summary commit after a bot reaction must be rejected")
	}
	snapshot := mustSnapshot(t, store, scope)
	if snapshot.EarlierSummary != "" || snapshot.SummarizedThrough != 0 {
		t.Fatalf("stale summary must not be restored: %#v", snapshot)
	}

	// A commit based on the post-change snapshot is accepted.
	fresh := mustSnapshot(t, store, scope)
	if !commitSummary(t, store, scope, "fresh summary", 1, fresh.Revision) {
		t.Fatalf("commit with current revision must be accepted")
	}
	if mustSnapshot(t, store, scope).EarlierSummary != "fresh summary" {
		t.Fatalf("accepted summary must be stored")
	}
}

func TestConversationStoreSetBotReactionConcurrent(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 960}
	mustAppend(t, store, scope, state.Message{Text: "user target", FromID: 1, MessageID: 98})
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 99, Text: "bot target"})

	emojis := []string{"👍", "👎", "🔥", "🎉", "🤔", "👀", "😂", "🙏"}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(2)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				applyBotReactionFromGoroutine(t, store, scope, 98, withEmoji(botReaction, emojis[g]))
			}
		}(g)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				applyReactionFromGoroutine(t, store, 960, 99, int64(g+1), int64(1000+i), []state.Reaction{{UserID: int64(g + 1), Emoji: emojis[g]}})
			}
		}(g)
	}
	wg.Wait()

	userMsg := mustSnapshot(t, store, scope).Messages[0]
	if len(userMsg.Reactions) != 1 || userMsg.Reactions[0].UserID != 999 {
		t.Fatalf("concurrent bot reactions must leave exactly one bot entry: %#v", userMsg.Reactions)
	}
	botMsg := mustSnapshot(t, store, scope).Messages[1]
	if len(botMsg.Reactions) != 8 {
		t.Fatalf("concurrent incoming reactions must be preserved: %#v", botMsg.Reactions)
	}
}

func withEmoji(base state.Reaction, emoji string) state.Reaction {
	reaction := base
	reaction.Emoji = emoji

	return reaction
}

func TestConversationStoreSetMessageReactionsInvalidatesStaleSummary(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 700}
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 70, Text: "summarized answer"})
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 71, Text: "later bot answer"})
	if !commitSummary(t, store, scope, "summary mentioning no reactions", 1, mustSnapshot(t, store, scope).Revision) {
		t.Fatal("expected summary commit to succeed")
	}

	// The reacted message sits inside the summarized prefix: the cached
	// summary embeds the old reaction rendering, so it must be dropped.
	if !reactionResolved(t, store, 700, 70, 1, 10, []state.Reaction{{UserID: 1, Emoji: "👍"}}) {
		t.Fatalf("expected reaction to apply")
	}
	snapshot := mustSnapshot(t, store, scope)
	if snapshot.EarlierSummary != "" || snapshot.SummarizedThrough != 0 {
		t.Fatalf("summary must be invalidated by a reaction inside the summarized prefix: %#v", snapshot)
	}

	// A reaction outside the summarized prefix leaves the summary intact;
	// the commit must carry the revision current at commit time.
	fresh := mustSnapshot(t, store, scope)
	if !commitSummary(t, store, scope, "fresh summary", 1, fresh.Revision) {
		t.Fatalf("summary commit against unchanged history must be accepted")
	}
	if !reactionResolved(t, store, 700, 71, 2, 11, []state.Reaction{{UserID: 2, Emoji: "👎"}}) {
		t.Fatalf("expected reaction to apply")
	}
	snapshot = mustSnapshot(t, store, scope)
	if snapshot.EarlierSummary != "fresh summary" || snapshot.SummarizedThrough != 1 {
		t.Fatalf("summary must survive a reaction outside the summarized prefix: %#v", snapshot)
	}
}

func TestConversationStoreSummaryCommitRejectedAfterReactionChange(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 800}
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 80, Text: "answer with reactions"})
	mustAppend(t, store, scope, state.Message{Text: "later", FromID: 1, MessageID: 81})

	built := mustSnapshot(t, store, scope)
	if !commitSummary(t, store, scope, "summary without reactions", 1, built.Revision) {
		t.Fatalf("commit against unchanged history must be accepted")
	}

	// Reaction arrives while the summarizer is awaiting the LLM.
	reactionResolved(t, store, 800, 80, 1, 10, []state.Reaction{{UserID: 1, Emoji: "👍"}})

	// The in-flight commit carries the old revision and must be rejected.
	if commitSummary(t, store, scope, "stale summary", 2, built.Revision) {
		t.Fatalf("summary commit after a reaction change must be rejected")
	}
	snapshot := mustSnapshot(t, store, scope)
	if snapshot.EarlierSummary != "" || snapshot.SummarizedThrough != 0 {
		t.Fatalf("stale summary must not be restored: %#v", snapshot)
	}

	// A commit based on the post-change snapshot is accepted.
	fresh := mustSnapshot(t, store, scope)
	if !commitSummary(t, store, scope, "fresh summary", 2, fresh.Revision) {
		t.Fatalf("commit with current revision must be accepted")
	}
	if mustSnapshot(t, store, scope).EarlierSummary != "fresh summary" {
		t.Fatalf("accepted summary must be stored")
	}
}

func TestConversationStoreSummaryCommitRejectedAfterReset(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 810}
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 82, Text: "answer"})
	built := mustSnapshot(t, store, scope)

	mustReset(t, store, scope)

	if commitSummary(t, store, scope, "summary without history", 1, built.Revision) {
		t.Fatalf("summary commit after reset must be rejected")
	}
	if got := mustSnapshot(t, store, scope); len(got.Messages) != 0 || got.EarlierSummary != "" {
		t.Fatalf("reset must not leave a resurrected summary-only stream: %#v", got)
	}
}

func TestConversationStoreReactionSeqRecordsPrunedOnTrimAndCountedInBytes(t *testing.T) {
	t.Parallel()

	stores := New(Config{
		HistoryMaxBytes:    4096,
		HistoryStreamsMax:  16,
		ImageCacheMaxBytes: 1 << 20,
	}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 820}

	// Enough reacted messages to force head trims under the tiny byte cap.
	const messages = 40
	for i := 1; i <= messages; i++ {
		mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 900 + i, Text: "answer"})
		reactionResolved(t, store, 820, 900+i, int64(i), int64(i), []state.Reaction{{UserID: int64(i), Emoji: "👍"}})
	}

	bucket := stores.conversations.streams[scopeKey(scope)]
	if bucket == nil {
		t.Fatalf("expected the stream to survive")
	}
	if len(bucket.reactionSeq) >= messages {
		t.Fatalf("trimmed messages must have their reaction sequence records pruned, got %d records", len(bucket.reactionSeq))
	}
	expectedBytes := int64(len(bucket.reactionSeq)) * reactionSeqRecordApproxBytes
	if bucket.reactionSeqBytes != expectedBytes {
		t.Fatalf("reaction sequence byte accounting must match the record count: %d != %d", bucket.reactionSeqBytes, expectedBytes)
	}
	if bucket.bytes < bucket.reactionSeqBytes {
		t.Fatalf("reaction sequence metadata must count toward bucket bytes")
	}
	if bucket.bytes <= bucket.reactionSeqBytes {
		t.Fatalf("bucket bytes must include message and sequence content: %d", bucket.bytes)
	}

	// The global budget tracks the sequence metadata too.
	snapshot := mustSnapshot(t, store, scope)
	if snapshot.ApproxBytes != bucket.bytes {
		t.Fatalf("snapshot approximate bytes must include sequence metadata: %d != %d", snapshot.ApproxBytes, bucket.bytes)
	}

	// The dedupe records are accounted next to it: after the trims they match
	// the retained messages and the store total still equals the stream.
	assertMessageIndexConsistent(t, stores.conversations)
	mustReset(t, store, scope)
	if got := stores.conversations.totalBytes; got != 0 {
		t.Fatalf("resetting the only stream must return the total to 0, got %d", got)
	}
}

// TestConversationStoreReactionSeqMapRebuiltOnSubstantialPrune proves a
// substantial prune rebuilds the sequence map (or releases it entirely):
// Go maps keep their backing storage on delete, so the retained allocation
// would otherwise escape the byte accounting that tracks record counts.
func TestConversationStoreReactionSeqMapRebuiltOnSubstantialPrune(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 830}
	key := scopeKey(scope)
	// Message A carries 300 reacting users, B ten, C fifteen: trimming A
	// prunes well over half the entries and must rebuild the map.
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 1, Text: "a"})
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 2, Text: "b"})
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 3, Text: "c"})
	for userID := int64(1); userID <= 300; userID++ {
		reactionResolved(t, store, 830, 1, userID, userID, []state.Reaction{{UserID: userID, Emoji: "👍"}})
	}
	for userID := int64(1); userID <= 10; userID++ {
		reactionResolved(t, store, 830, 2, userID, userID, []state.Reaction{{UserID: userID, Emoji: "👍"}})
	}
	for userID := int64(1); userID <= 15; userID++ {
		reactionResolved(t, store, 830, 3, userID, userID, []state.Reaction{{UserID: userID, Emoji: "👍"}})
	}

	bucket := stores.conversations.streams[key]
	if bucket == nil {
		t.Fatalf("expected the stream to survive")
	}
	before := bucket.reactionSeq
	if len(before) != 325 {
		t.Fatalf("expected 325 sequence records, got %d", len(before))
	}

	// Trim A: 325 -> 25 records, a substantial prune, so the map must be a
	// fresh allocation instead of the shrunken original.
	stores.conversations.trimBucketHead(key, bucket)
	if len(bucket.reactionSeq) != 25 {
		t.Fatalf("expected the trimmed message's records pruned, got %d", len(bucket.reactionSeq))
	}
	if reflect.ValueOf(bucket.reactionSeq).Pointer() == reflect.ValueOf(before).Pointer() {
		t.Fatalf("substantial prune must rebuild the map to release retained storage")
	}
	if bucket.reactionSeqBytes != 25*reactionSeqRecordApproxBytes {
		t.Fatalf("byte accounting must follow the surviving records, got %d", bucket.reactionSeqBytes)
	}

	// A small prune keeps the map: trimming B removes 10 of 25 records,
	// which does not justify a reallocation.
	smallBefore := bucket.reactionSeq
	stores.conversations.trimBucketHead(key, bucket)
	if len(bucket.reactionSeq) != 15 {
		t.Fatalf("expected records of the second message pruned, got %d", len(bucket.reactionSeq))
	}
	if reflect.ValueOf(bucket.reactionSeq).Pointer() != reflect.ValueOf(smallBefore).Pointer() {
		t.Fatalf("a small prune must keep the map allocation")
	}

	// Trimming the last records releases the map entirely.
	stores.conversations.trimBucketHead(key, bucket)
	if bucket.reactionSeq != nil {
		t.Fatalf("an emptied sequence map must be released, got %d records", len(bucket.reactionSeq))
	}
	if bucket.reactionSeqBytes != 0 {
		t.Fatalf("released map must not be accounted, got %d bytes", bucket.reactionSeqBytes)
	}
}

// TestConversationStoreReactionSeqMapRebuiltAfterCumulativeTrims proves the
// rebuild decision tracks the high-water size, not the previous call's size:
// incrementally trimming 100 one-record messages down to 10 never crosses a
// per-call threshold, yet the original allocation must still be released
// instead of staying retained outside the byte accounting.
func TestConversationStoreReactionSeqMapRebuiltAfterCumulativeTrims(t *testing.T) {
	t.Parallel()

	stores := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	store := stores.Conversations()

	scope := state.ConversationScope{ChatID: 840}
	key := scopeKey(scope)

	const messages = 100
	for i := 1; i <= messages; i++ {
		mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: i, Text: "answer"})
		reactionResolved(t, store, 840, i, int64(i), int64(i), []state.Reaction{{UserID: int64(i), Emoji: "👍"}})
	}

	bucket := stores.conversations.streams[key]
	if bucket == nil {
		t.Fatalf("expected the stream to survive")
	}
	if bucket.reactionSeqPeak != messages {
		t.Fatalf("expected high-water mark of %d records, got %d", messages, bucket.reactionSeqPeak)
	}
	before := bucket.reactionSeq

	// Ninety individually tiny prunes: cumulatively only 10 of the 100
	// records survive, so the map must be rebuilt against the high-water
	// mark.
	for i := 0; i < 90; i++ {
		stores.conversations.trimBucketHead(key, bucket)
	}

	if len(bucket.reactionSeq) != 10 {
		t.Fatalf("expected 10 surviving records, got %d", len(bucket.reactionSeq))
	}
	if reflect.ValueOf(bucket.reactionSeq).Pointer() == reflect.ValueOf(before).Pointer() {
		t.Fatalf("cumulative prune must rebuild the map: retained allocation escapes the byte accounting")
	}
	if bucket.reactionSeqBytes != 10*reactionSeqRecordApproxBytes {
		t.Fatalf("byte accounting must follow the surviving records, got %d", bucket.reactionSeqBytes)
	}
}
