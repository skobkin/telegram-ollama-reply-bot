package llmcontext

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/memory"
)

func layoutBuilder(hydrate HydrateFunc) *ReplyBuilder {
	store := memory.New(memory.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil))).Conversations()
	if hydrate == nil {
		hydrate = func(_ context.Context, messages []state.Message, _ ImageRecognition) []state.Message { return messages }
	}

	return NewReplyBuilder(store, hydrate)
}

// The system hint must not change with the turn, or the backend loses its
// prompt cache (#260).
func TestSystemHintDoesNotDependOnTheTurn(t *testing.T) {
	t.Parallel()

	builder := layoutBuilder(nil)
	input := ReplyInput{
		Chat:           ChatContext{Type: "supergroup", Title: "Team", Description: "About"},
		Scope:          state.ConversationScope{ChatID: 1, TopicID: 2},
		User:           UserContext{Username: "alice", FirstName: "Alice", LastName: "Liddell"},
		CurrentMessage: state.Message{Name: "Alice", Text: "one"},
		Trigger:        TriggerMention,
	}
	first := mustBuildReplyContext(t, builder, input)

	input.User = UserContext{Username: "bob", FirstName: "Bob"}
	input.CurrentMessage = state.Message{Name: "Bob", Text: "two"}
	input.Trigger = TriggerProactive
	input.ReactionOnly = true
	second := mustBuildReplyContext(t, builder, input)

	if first.SystemHint != second.SystemHint {
		t.Fatalf("system hint depends on the turn:\n%s\n---\n%s", first.SystemHint, second.SystemHint)
	}
	if !strings.Contains(first.SystemHint, "In group chats, reply only to the addressed user and current topic.") {
		t.Errorf("system hint lacks the group reply rule:\n%s", first.SystemHint)
	}
	for _, want := range []string{"Trigger: proactive.", "Reaction-only run", "User profile", `First name: "Bob".`, "Username: @bob."} {
		if !strings.Contains(second.TurnHint, want) {
			t.Errorf("turn hint lacks %q:\n%s", want, second.TurnHint)
		}
	}
}

// The clock is read once per turn, after hydration, which may take long.
func TestReplyContextClockIsReadAfterHydration(t *testing.T) {
	t.Parallel()

	var events []string
	builder := layoutBuilder(func(_ context.Context, messages []state.Message, _ ImageRecognition) []state.Message {
		events = append(events, "hydrate")

		return messages
	})
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	builder.now = func() time.Time {
		events = append(events, "clock")

		return at
	}

	reply := mustBuildReplyContext(t, builder, ReplyInput{Scope: state.ConversationScope{ChatID: 1}, CurrentMessage: state.Message{Text: "hi"}})

	if !reply.Now.Equal(at) {
		t.Fatalf("Now = %v, want %v", reply.Now, at)
	}
	if got := strings.Join(events, ","); got != "hydrate,hydrate,clock" {
		t.Fatalf("events = %s", got)
	}
}
