package bot

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/state"

	tg "github.com/mymmrac/telego"
)

// flakyConversationStore fails selected operations with a storage error and
// delegates the rest to the wrapped store.
type flakyConversationStore struct {
	state.ConversationStore
	failAppend    bool
	failLookups   bool
	failReset     bool
	failReactions bool
	reactionSets  atomic.Int32
}

func (s *flakyConversationStore) AppendMessage(ctx context.Context, scope state.ConversationScope, msg state.Message) (state.AppendResult, error) {
	if s.failAppend {
		return state.AppendResult{}, state.ErrUnavailable
	}

	return s.ConversationStore.AppendMessage(ctx, scope, msg)
}

func (s *flakyConversationStore) GetMessages(ctx context.Context, scope state.ConversationScope, ids []int) ([]state.Message, error) {
	if s.failLookups {
		return nil, state.ErrUnavailable
	}

	return s.ConversationStore.GetMessages(ctx, scope, ids)
}

func (s *flakyConversationStore) SetMessageReactions(ctx context.Context, chatID int64, messageID int, userID int64, updateSeq int64, reactions []state.Reaction) (state.ReactionResult, error) {
	s.reactionSets.Add(1)
	if s.failReactions {
		return state.ReactionResult{}, state.ErrUnavailable
	}

	return s.ConversationStore.SetMessageReactions(ctx, chatID, messageID, userID, updateSeq, reactions)
}

func (s *flakyConversationStore) ResetChat(ctx context.Context, chatID int64) error {
	if s.failReset {
		return state.ErrUnavailable
	}

	return s.ConversationStore.ResetChat(ctx, chatID)
}

func canceledContext(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	return ctx
}

// A confirmed send is already on Telegram: its history entry, and the
// reactions held during the send, must survive a turn context that is gone.
func TestRecordBotMessageIgnoresExpiredTurnContext(t *testing.T) {
	p := newAttachmentTestBot(t)
	scope := state.ConversationScope{ChatID: attachmentChatID}

	p.deliver(t, reactionUpdateWithID(101, attachmentChatID, 777, &tg.User{ID: 42, FirstName: "Alice"}, emojiReaction("🔥")))
	p.bot.RecordBotMessage(canceledContext(t), scope, state.Message{MessageID: 777, Text: "answer"})

	messages := mustSnapshot(t, p.store, scope).Messages
	if len(messages) != 1 || messages[0].Text != "answer" || !messages[0].IsMe {
		t.Fatalf("confirmed message missing from history after a canceled turn: %+v", messages)
	}
	if len(messages[0].Reactions) != 1 || messages[0].Reactions[0].Emoji != "🔥" {
		t.Fatalf("held reaction not replayed with a canceled turn context: %+v", messages[0].Reactions)
	}
}

// The quote lookup of the reply is part of the confirmed send: a bot message
// quoted by the user keeps its stored copy even when the turn context ended.
func TestSaveBotReplyKeepsQuoteWithExpiredContext(t *testing.T) {
	p := newAttachmentTestBot(t)
	scope := state.ConversationScope{ChatID: attachmentChatID}
	p.bot.RecordBotMessage(t.Context(), scope, state.Message{MessageID: 777, Text: "stored clean answer"})

	quoted := quotedBotMessage(func(q *tg.Message) { q.Text = "wire text of the same answer" })
	replyTo := userMessage(func(m *tg.Message) {
		m.MessageID = 301
		m.Text = "and then?"
		m.ReplyToMessage = quoted
	})
	p.bot.saveBotReplyToHistory(canceledContext(t), replyTo, "second answer", 778)

	messages := mustSnapshot(t, p.store, scope).Messages
	if len(messages) != 2 || messages[1].MessageID != 778 {
		t.Fatalf("reply not recorded with a canceled turn context: %+v", messages)
	}
	if got := messages[1].ReplyTo; got == nil || got.Text != "stored clean answer" || !got.IsMe {
		t.Fatalf("quote must resolve to the stored copy, got %+v", got)
	}
}

// Without the stored message there is nothing to attach held reactions to.
func TestRecordBotMessageSkipsReactionReplayWhenAppendFails(t *testing.T) {
	store := &flakyConversationStore{ConversationStore: newMemoryConversationStore(), failAppend: true}
	p := newReactionTestBot(t, &dmCatalogSpy{}, store)
	p.bot.me = testBotID
	scope := state.ConversationScope{ChatID: attachmentChatID}

	p.deliver(t, reactionUpdateWithID(101, attachmentChatID, 777, &tg.User{ID: 42, FirstName: "Alice"}, emojiReaction("🔥")))
	before := store.reactionSets.Load()
	p.bot.RecordBotMessage(t.Context(), scope, state.Message{MessageID: 777, Text: "answer"})

	if got := store.reactionSets.Load(); got != before {
		t.Fatalf("held reactions replayed after a failed append: %d new calls", got-before)
	}
	if got := mustSnapshot(t, store.ConversationStore, scope).MessageCount; got != 0 {
		t.Fatalf("failed append left %d messages", got)
	}
}

// storedBotReply serves only the bot's own messages, as a shallow copy without
// the stored reply ancestry.
func TestStoredBotReplyIsOwnAndShallow(t *testing.T) {
	store := newMemoryConversationStore()
	p := newReactionTestBot(t, &dmCatalogSpy{}, store)
	scope := state.ConversationScope{ChatID: attachmentChatID}
	p.bot.RecordBotMessage(t.Context(), scope, state.Message{
		MessageID: 777, Text: "answer", ReplyTo: &state.Message{MessageID: 776, Text: "question"},
	})
	if _, err := store.AppendMessage(t.Context(), scope, state.Message{MessageID: 778, Text: "user text", FromID: 5}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	got := p.bot.storedBotReply(t.Context(), scope, 777)
	if got == nil || got.Text != "answer" || !got.IsMe || got.ReplyTo != nil {
		t.Fatalf("storedBotReply(777) = %+v, want the bot answer without its reply target", got)
	}
	if got := mustSnapshot(t, store, scope).Messages[0].ReplyTo; got == nil {
		t.Fatal("stripping the copy changed the stored message")
	}
	if got := p.bot.storedBotReply(t.Context(), scope, 778); got != nil {
		t.Fatalf("storedBotReply of a user message = %+v, want nil", got)
	}
	if got := p.bot.storedBotReply(t.Context(), scope, 999); got != nil {
		t.Fatalf("storedBotReply of a missing message = %+v, want nil", got)
	}
}

// An unreadable history behaves like a quote that is no longer stored: the
// wire text path applies, nothing panics.
func TestQuotedBotMessageFallsBackToWireTextWhenHistoryUnreadable(t *testing.T) {
	store := &flakyConversationStore{ConversationStore: newMemoryConversationStore()}
	p := newReactionTestBot(t, &dmCatalogSpy{}, store)
	p.bot.me = testBotID
	scope := state.ConversationScope{ChatID: attachmentChatID}
	p.bot.RecordBotMessage(t.Context(), scope, state.Message{MessageID: 777, Text: "stored clean answer"})
	store.failLookups = true

	quoted := quotedBotMessage(func(q *tg.Message) { q.Text = "wire answer" })
	if got := p.bot.storedBotReply(t.Context(), scope, 777); got != nil {
		t.Fatalf("storedBotReply with unreadable history = %+v, want nil", got)
	}
	got := p.bot.quotedMessageData(t.Context(), *quoted)
	if got == nil || got.Text != "wire answer" || !got.IsMe {
		t.Fatalf("quote must fall back to the wire text, got %+v", got)
	}
}

// With the memory backend a save only fails on cancellation; the middleware
// logs it and the update still reaches the later middlewares and handlers.
func TestChatHistoryMiddlewareContinuesWhenSaveFails(t *testing.T) {
	history := &dmHistorySpy{appendErr: state.ErrUnavailable}
	reached, stats, _ := runDMGateChainWith(t, config.BotConfig{AdminIDs: []int64{7}}, dmPrivateUpdate(2, "hello"), history)

	if !reached || history.appended.Load() != 1 {
		t.Fatalf("append must have been attempted once, got %d", history.appended.Load())
	}
	if got := stats.GeneralSnapshot().PrivateRequests; got != 1 {
		t.Fatalf("the chain must continue after a failed save, private requests = %d", got)
	}
}

func TestResetChatHistoryReturnsStoreError(t *testing.T) {
	store := &flakyConversationStore{ConversationStore: newMemoryConversationStore(), failReset: true}
	p := newReactionTestBot(t, &dmCatalogSpy{}, store)

	if err := p.bot.ResetChatHistory(t.Context(), attachmentChatID); !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("ResetChatHistory error = %v, want ErrUnavailable", err)
	}
}
