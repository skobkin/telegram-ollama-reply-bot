package bot

import (
	"strings"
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
