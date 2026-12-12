package bot

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"telegram-ollama-reply-bot/internal/logging"
	"telegram-ollama-reply-bot/internal/state"

	tg "github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"
)

func TestRequestLoggerMiddlewareAddsRequestIDAndMetadata(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logManager, err := logging.NewManager(logging.Options{
		Level:  "debug",
		Writer: &buf,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	update := tg.Update{
		UpdateID: 42,
		Message: &tg.Message{
			MessageID: 11,
			Chat: tg.Chat{
				ID:   100500,
				Type: tg.ChatTypePrivate,
			},
			From: &tg.User{
				ID: 777,
			},
		},
	}

	updates := make(chan tg.Update, 1)
	updates <- update
	close(updates)

	bh, err := th.NewBotHandler(nil, updates)
	if err != nil {
		t.Fatalf("NewBotHandler: %v", err)
	}

	testBot := &Bot{
		ctx:    context.Background(),
		logger: logManager.Logger("telegram/bot"),
	}

	done := make(chan struct{})
	bh.Use(testBot.requestLogger)
	bh.Handle(func(ctx *th.Context, _ tg.Update) error {
		requestID := logging.RequestIDFromContext(ctx.Context())
		if requestID == "" {
			t.Fatal("expected request ID in context")
		}

		logger := logging.FromContext(ctx.Context(), nil)
		logger.Debug("handler reached")
		close(done)

		return nil
	})

	if err := bh.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	<-done

	output := buf.String()
	if !strings.Contains(output, `"request_id":"`) {
		t.Fatalf("expected request_id in logs: %q", output)
	}
	if !strings.Contains(output, `"pkg":"telegram/bot"`) {
		t.Fatalf("expected pkg in logs: %q", output)
	}
	if !strings.Contains(output, `"update_id":42`) {
		t.Fatalf("expected update_id in logs: %q", output)
	}
	if !strings.Contains(output, `"chat_id":100500`) {
		t.Fatalf("expected chat_id in logs: %q", output)
	}
	if !strings.Contains(output, `"from_id":777`) {
		t.Fatalf("expected from_id in logs: %q", output)
	}
}

// outcomeStore answers every append with a fixed result or error, counting the
// attempts; everything else goes to the wrapped store.
type outcomeStore struct {
	state.ConversationStore
	result   state.AppendResult
	err      error
	appended atomic.Int32
}

func (s *outcomeStore) AppendMessage(context.Context, state.ConversationScope, state.Message) (state.AppendResult, error) {
	s.appended.Add(1)

	return s.result, s.err
}

// A redelivered update (the store already holds the message) was handled the
// first time, so it gets no reply: the chain ends before the request
// statistics and the handlers.
func TestChatHistoryRepeatedMessageGetsNoReply(t *testing.T) {
	t.Parallel()

	store := newMemoryConversationStore()
	p := newReactionTestBot(t, &dmCatalogSpy{}, store)
	update := pipelinePrivateUpdate(7, "hello")

	p.deliver(t, update)
	if got := p.bot.stats.GeneralSnapshot().PrivateRequests; got != 1 {
		t.Fatalf("first delivery requests = %d, want 1", got)
	}

	p.deliver(t, update)
	if got := p.bot.stats.GeneralSnapshot().PrivateRequests; got != 1 {
		t.Fatalf("the repeated delivery reached the handlers: requests = %d, want 1", got)
	}
	if got := mustSnapshot(t, store, state.ConversationScope{ChatID: 100500}).MessageCount; got != 1 {
		t.Fatalf("history holds %d messages, want 1", got)
	}
}

// A message the outbox queued, or whose append failed, is not answered: the
// reply would be built from a history that does not hold it. Neither outcome is
// a Sentry event (the availability monitor reports outages).
func TestChatHistoryQueuedMessageGetsNoReply(t *testing.T) {
	counter := bindSentryEventCounter(t)

	store := &outcomeStore{ConversationStore: newMemoryConversationStore(), result: state.AppendResult{Status: state.AppendQueued}}
	p := newReactionTestBot(t, &dmCatalogSpy{}, store)

	p.deliver(t, pipelinePrivateUpdate(7, "hello"))

	assertRecordedNotAnswered(t, p, store, counter)
}

func TestChatHistoryFailedAppendGetsNoReply(t *testing.T) {
	counter := bindSentryEventCounter(t)

	store := &outcomeStore{ConversationStore: newMemoryConversationStore(), err: fmt.Errorf("append: %w", state.ErrUnavailable)}
	p := newReactionTestBot(t, &dmCatalogSpy{}, store)

	p.deliver(t, pipelinePrivateUpdate(7, "hello"))

	assertRecordedNotAnswered(t, p, store, counter)
}

func assertRecordedNotAnswered(t *testing.T, p *reactionTestBot, store *outcomeStore, counter *sentryEventCounter) {
	t.Helper()

	if got := store.appended.Load(); got != 1 {
		t.Fatalf("append attempts = %d, want 1", got)
	}
	if got := p.bot.stats.GeneralSnapshot().PrivateRequests; got != 0 {
		t.Fatalf("the message reached the handlers: requests = %d", got)
	}
	if got := p.api.callCount("sendMessage") + p.api.callCount("sendRichMessage"); got != 0 {
		t.Fatalf("the message was answered: %d sends", got)
	}
	if got := counter.events.Load(); got != 0 {
		t.Fatalf("sentry events = %d, want 0", got)
	}
}

// answerableMessage lets non-message updates through untouched.
func TestAnswerableMessagePassesNonMessageUpdates(t *testing.T) {
	t.Parallel()

	testBot := &Bot{ctx: context.Background(), logger: reactionTestLogger()}
	bh, err := th.NewBotHandler(nil, make(chan tg.Update))
	if err != nil {
		t.Fatalf("NewBotHandler: %v", err)
	}
	reached := false
	bh.Use(testBot.answerableMessage)
	bh.Handle(func(*th.Context, tg.Update) error {
		reached = true

		return nil
	})

	if err := bh.BaseGroup().HandleUpdate(context.Background(), nil, tg.Update{UpdateID: 1, CallbackQuery: &tg.CallbackQuery{ID: "1"}}); err != nil {
		t.Fatalf("HandleUpdate: %v", err)
	}
	if !reached {
		t.Fatal("a callback query was stopped")
	}
}
