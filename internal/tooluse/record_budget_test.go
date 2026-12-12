package tooluse

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"

	tg "github.com/mymmrac/telego"
)

// deadlineStore declares an operation timeout, as the remote backend does, and
// keeps the time left on the context of the last history write.
type deadlineStore struct {
	state.ConversationStore
	left time.Duration
}

func (s *deadlineStore) OperationTimeout() time.Duration { return time.Minute }

func (s *deadlineStore) observe(ctx context.Context) {
	if deadline, ok := ctx.Deadline(); ok {
		s.left = time.Until(deadline)
	}
}

func (s *deadlineStore) AppendMessage(ctx context.Context, scope state.ConversationScope, msg state.Message) (state.AppendResult, error) {
	s.observe(ctx)

	return s.ConversationStore.AppendMessage(ctx, scope, msg)
}

func (s *deadlineStore) SetBotReaction(ctx context.Context, scope state.ConversationScope, messageID int, reaction state.Reaction) (state.ReactionResult, error) {
	s.observe(ctx)

	return s.ConversationStore.SetBotReaction(ctx, scope, messageID, reaction)
}

func TestConfirmedSendRecordCoversTheStoresOperationTimeout(t *testing.T) {
	t.Parallel()

	requireBudget := func(t *testing.T, left time.Duration) {
		t.Helper()
		if left <= ConfirmedSendRecordTimeout || left > 2*time.Minute+time.Second {
			t.Fatalf("the write had %v left, want the budget of two operations of %v", left, time.Minute)
		}
	}

	t.Run("sent message", func(t *testing.T) {
		t.Parallel()
		sender := &stubActionSender{message: &tg.Message{MessageID: 55, Date: sentDate}}
		runtime, history := newRecordingRuntime(t, sender)
		store := &deadlineStore{ConversationStore: history}
		runtime.history = store

		if _, err := runtime.sendPoll(context.Background(), recordingCall(), json.RawMessage(`{"question":"Dinner?","options":["Pizza","Sushi"]}`)); err != nil {
			t.Fatal(err)
		}
		requireBudget(t, store.left)
	})

	t.Run("reaction", func(t *testing.T) {
		t.Parallel()
		scope, msg := reactionUserMessage(state.ConversationScope{ChatID: 500})
		runtime := newSetReactionRuntime(t, nil, &stubActionSender{})
		store := &deadlineStore{ConversationStore: runtime.history}
		runtime.history = store

		callSetReaction(t, runtime, reactionCallCtx(scope, msg), `{"emoji":"👍"}`)
		requireBudget(t, store.left)
	})
}
