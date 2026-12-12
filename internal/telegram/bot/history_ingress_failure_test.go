package bot

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"telegram-ollama-reply-bot/internal/state"

	tg "github.com/mymmrac/telego"
)

// A reset that did not happen is reported as such: no success text, no reset
// statistic, and the retained history is untouched.
func TestResetFailureIsReported(t *testing.T) {
	t.Parallel()

	store := &flakyConversationStore{ConversationStore: newMemoryConversationStore(), failReset: true}
	p := newReactionTestBot(t, &dmCatalogSpy{}, store)
	scope := state.ConversationScope{ChatID: 7}
	mustAppend(t, store, scope, state.Message{MessageID: 1, FromID: 7, Text: "still here"})

	p.deliver(t, pipelinePrivateUpdate(7, "/reset"))

	text := p.api.lastSentText()
	if text == "" || strings.Contains(text, "start fresh") {
		t.Fatalf("reply %q claims or implies a successful reset", text)
	}
	if !strings.Contains(strings.ToLower(text), "could not reset") {
		t.Fatalf("reply %q does not say the reset failed", text)
	}
	if strings.Contains(text, "Error occurred while trying to send reply") {
		t.Fatalf("reply %q is the generic send-failure notice", text)
	}
	if got := p.api.callCount("sendMessage"); got != 1 {
		t.Fatalf("sendMessage calls = %d, want exactly the failure notice", got)
	}
	if got := p.bot.stats.GeneralSnapshot().ChatHistoryResets; got != 0 {
		t.Fatalf("failed reset counted in statistics: %d", got)
	}
	if got := mustSnapshot(t, store.ConversationStore, scope).MessageCount; got != 1 {
		t.Fatalf("failed reset changed history: %d messages", got)
	}
}

// An incoming reaction that cannot be applied stays held for replay and is
// reported unresolved; a later insertion of the target would apply it.
func TestIncomingReactionKeepsHoldWhenHistoryUnavailable(t *testing.T) {
	t.Parallel()

	store := &flakyConversationStore{ConversationStore: newMemoryConversationStore(), failReactions: true}
	p := newReactionTestBot(t, &dmCatalogSpy{}, store)
	scope := state.ConversationScope{ChatID: attachmentChatID}
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 777, Text: "answer"})

	p.deliver(t, reactionUpdateWithID(101, attachmentChatID, 777, &tg.User{ID: 42, FirstName: "Alice"}, emojiReaction("🔥")))

	if got := store.reactionSets.Load(); got != 1 {
		t.Fatalf("store reaction writes = %d, want 1", got)
	}
	held := p.bot.pendingReactions.take(pendingReactionKey{chatID: attachmentChatID, messageID: 777})
	if len(held) != 1 || held[0].userID != 42 || held[0].updateSeq != 101 || len(held[0].reactions) != 1 || held[0].reactions[0].Emoji != "🔥" {
		t.Fatalf("held updates = %+v, want the unapplied reaction", held)
	}
	if reactions := mustSnapshot(t, store.ConversationStore, scope).Messages[0].Reactions; len(reactions) != 0 {
		t.Fatalf("reaction applied despite the store error: %+v", reactions)
	}
}

func TestApplyReactionChangeReportsUnresolvedOnStoreError(t *testing.T) {
	t.Parallel()

	store := &flakyConversationStore{ConversationStore: newMemoryConversationStore(), failReactions: true}
	p := newReactionTestBot(t, &dmCatalogSpy{}, store)
	change := reactionChange{chatID: attachmentChatID, messageID: 777, userID: 42, updateSeq: 5, reactions: []state.Reaction{{UserID: 42, Emoji: "🔥"}}}

	if p.bot.applyReactionChange(t.Context(), change, p.bot.logger) {
		t.Fatal("a store error must not be reported as resolved")
	}
	if held := p.bot.pendingReactions.take(pendingReactionKey{chatID: attachmentChatID, messageID: 777}); len(held) != 1 {
		t.Fatalf("held updates = %d, want the hold kept", len(held))
	}
}

// toggleReactionStore fails reaction writes while failing is set.
type toggleReactionStore struct {
	state.ConversationStore
	failing atomic.Bool
	calls   atomic.Int32
}

func (s *toggleReactionStore) SetMessageReactions(ctx context.Context, chatID int64, messageID int, userID int64, updateSeq int64, reactions []state.Reaction) (state.ReactionResult, error) {
	s.calls.Add(1)
	if s.failing.Load() {
		return state.ReactionResult{}, state.ErrUnavailable
	}

	return s.ConversationStore.SetMessageReactions(ctx, chatID, messageID, userID, updateSeq, reactions)
}

func heldReaction() []state.Reaction {
	return []state.Reaction{{UserID: 42, Emoji: "🔥"}}
}

// heldTargetReactions returns the reactions stored on bot message 42, the
// target the tests below hold reactions for.
func heldTargetReactions(t *testing.T, store state.ConversationStore, scope state.ConversationScope) []state.Reaction {
	t.Helper()

	for _, message := range mustSnapshot(t, store, scope).Messages {
		if message.MessageID == 42 {
			return message.Reactions
		}
	}
	t.Fatal("message 42 not in history")

	return nil
}

// The outbox calls OnHistoryCommitted once a queued bot message is stored:
// the reactions held for it are applied then. Messages without a real ID and
// user messages are ignored.
func TestOnHistoryCommittedReplaysHeldReactions(t *testing.T) {
	t.Parallel()

	store := newMemoryConversationStore()
	p := newReactionTestBot(t, &dmCatalogSpy{}, store)
	scope := state.ConversationScope{ChatID: attachmentChatID}
	key := pendingReactionKey{chatID: attachmentChatID, messageID: 42}
	p.bot.pendingReactions.hold(key, 42, 101, heldReaction())
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 42, Text: "answer"})

	p.bot.OnHistoryCommitted(t.Context(), scope, state.Message{IsMe: true, MessageID: 0})
	p.bot.OnHistoryCommitted(t.Context(), scope, state.Message{MessageID: 42})
	if got := heldTargetReactions(t, store, scope); len(got) != 0 {
		t.Fatalf("reactions applied for an ignored commit: %+v", got)
	}

	p.bot.OnHistoryCommitted(t.Context(), scope, state.Message{IsMe: true, MessageID: 42})
	if got := heldTargetReactions(t, store, scope); len(got) != 1 || got[0].Emoji != "🔥" {
		t.Fatalf("reactions after the commit = %+v, want the held one", got)
	}
}

// A bot message the outbox queued is not in history yet: its held reactions
// wait for OnHistoryCommitted instead of being replayed now.
func TestQueuedBotMessageDefersReactionReplay(t *testing.T) {
	t.Parallel()

	inner := &toggleReactionStore{ConversationStore: newMemoryConversationStore()}
	store := &outcomeStore{ConversationStore: inner, result: state.AppendResult{Status: state.AppendQueued}}
	p := newReactionTestBot(t, &dmCatalogSpy{}, store)
	scope := state.ConversationScope{ChatID: attachmentChatID}
	key := pendingReactionKey{chatID: attachmentChatID, messageID: 42}
	p.bot.pendingReactions.hold(key, 42, 101, heldReaction())

	p.bot.RecordBotMessage(t.Context(), scope, state.Message{MessageID: 42, Text: "answer"})

	if got := inner.calls.Load(); got != 0 {
		t.Fatalf("held reactions replayed for a queued message: %d calls", got)
	}
	if held := p.bot.pendingReactions.take(key); len(held) != 1 {
		t.Fatalf("held updates = %d, want the hold kept", len(held))
	}
}

// A replay whose store call fails holds the update again; the next replay
// applies it.
func TestReplayFailureKeepsHold(t *testing.T) {
	t.Parallel()

	store := &toggleReactionStore{ConversationStore: newMemoryConversationStore()}
	p := newReactionTestBot(t, &dmCatalogSpy{}, store)
	scope := state.ConversationScope{ChatID: attachmentChatID}
	key := pendingReactionKey{chatID: attachmentChatID, messageID: 42}
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 42, Text: "answer"})
	p.bot.pendingReactions.hold(key, 42, 101, heldReaction())

	store.failing.Store(true)
	p.bot.replayPendingReactions(t.Context(), attachmentChatID, 42)
	if got := heldTargetReactions(t, store.ConversationStore, scope); len(got) != 0 {
		t.Fatalf("reactions applied despite the failure: %+v", got)
	}

	store.failing.Store(false)
	p.bot.replayPendingReactions(t.Context(), attachmentChatID, 42)
	if got := heldTargetReactions(t, store.ConversationStore, scope); len(got) != 1 || got[0].Emoji != "🔥" {
		t.Fatalf("reactions after the second replay = %+v, want the held one", got)
	}
	if held := p.bot.pendingReactions.take(key); len(held) != 0 {
		t.Fatalf("held updates = %d after a successful replay, want none", len(held))
	}
}
