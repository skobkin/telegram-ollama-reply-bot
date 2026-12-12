package bot

import (
	"context"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/tooluse"

	tg "github.com/mymmrac/telego"
)

// deadlineStore declares an operation timeout, as the remote backend does, and
// keeps the time left on the context of the last append.
type deadlineStore struct {
	state.ConversationStore
	timeout time.Duration
	left    time.Duration
}

func (s *deadlineStore) OperationTimeout() time.Duration { return s.timeout }

func (s *deadlineStore) AppendMessage(ctx context.Context, scope state.ConversationScope, msg state.Message) (state.AppendResult, error) {
	if deadline, ok := ctx.Deadline(); ok {
		s.left = time.Until(deadline)
	}

	return s.ConversationStore.AppendMessage(ctx, scope, msg)
}

func TestConfirmedSendContextCoversTheStoresOperationTimeout(t *testing.T) {
	scope := state.ConversationScope{ChatID: 100500}
	for name, record := range map[string]func(*Bot){
		"reply": func(b *Bot) {
			b.saveBotReplyToHistory(context.Background(), tg.Message{Chat: tg.Chat{ID: scope.ChatID}}, "answer", 11)
		},
		"outgoing": func(b *Bot) {
			b.RecordBotMessage(context.Background(), scope, state.Message{MessageID: 12, Text: "poll"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			store := &deadlineStore{ConversationStore: newMemoryConversationStore(), timeout: time.Minute}

			record(&Bot{ctx: context.Background(), logger: reactionTestLogger(), history: store})

			if store.left <= tooluse.ConfirmedSendRecordTimeout || store.left > 2*time.Minute+time.Second {
				t.Fatalf("append had %v left, want the budget of two operations of %v", store.left, store.timeout)
			}
		})
	}
}
