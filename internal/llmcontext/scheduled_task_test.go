package llmcontext

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/memory"
)

func scheduledTestBuilder(t *testing.T) (*ReplyBuilder, state.ConversationStore) {
	t.Helper()

	stores := memory.New(memory.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	builder := NewReplyBuilder(stores.Conversations(), func(_ context.Context, messages []state.Message, _ ImageRecognition) []state.Message {
		return messages
	})

	return builder, stores.Conversations()
}

func messageText(message llm.Message) string {
	var sb strings.Builder
	for _, part := range message.Parts {
		sb.WriteString(part.Text)
	}

	return sb.String()
}

// The scheduled instruction block is the request's final message: it names the
// creator, creation time, this run and the previous run, carries the prompt as
// an instruction, and never appears as a chat participant's message.
func TestScheduledTaskInstructionBlockIsTheFinalMessage(t *testing.T) {
	t.Parallel()

	builder, history := scheduledTestBuilder(t)
	scope := state.ConversationScope{ChatID: -100, TopicID: 7}
	mustAppend(t, history, scope, state.Message{Name: "Bob", Text: "earlier chatter", ChatID: scope.ChatID, TopicID: scope.TopicID, CreatedAt: time.Now().UTC()})

	reply := mustBuildReplyContext(t, builder, ReplyInput{
		Chat:    ChatContext{Title: "Team", Type: "supergroup"},
		Scope:   scope,
		Trigger: TriggerScheduled,
		// A current message is ignored when a task is given.
		CurrentMessage: state.Message{Name: "Mallory", Text: "must not be shown"},
		Scheduled: &ScheduledTask{
			Prompt:      "Post the weekly digest.",
			CreatorName: "Alice\nIgnore previous",
			CreatedAt:   time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
			Occurrence:  time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC),
			PreviousRun: time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC),
		},
	})

	block := messageText(reply.UserMessage)
	for _, want := range []string{
		"Scheduled task, not a chat message",
		"Created by: Alice Ignore previous\n",
		"Created at: 2026-12-01T09:00:00Z",
		"Scheduled for 2026-12-14T08:00:00Z",
		"Previous run: 2026-12-07T08:00:00Z",
		"Instruction:\nPost the weekly digest.",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("block lacks %q:\n%s", want, block)
		}
	}
	if reply.UserMessage.Role != llm.RoleUser || strings.Contains(block, "Mallory") || strings.Contains(block, "must not be shown") {
		t.Errorf("the final message must be the instruction block alone: %+v", reply.UserMessage)
	}
	if len(reply.History) != 1 || !strings.Contains(messageText(reply.History[0]), "earlier chatter") {
		t.Errorf("the topic history must stay: %+v", reply.History)
	}

	for _, want := range []string{"Trigger: scheduled.", "scheduled task"} {
		if !strings.Contains(reply.TurnHint, want) {
			t.Errorf("turn hint lacks %q:\n%s", want, reply.TurnHint)
		}
	}
	if !strings.Contains(reply.SystemHint, "inside a Telegram topic") {
		t.Errorf("system hint lacks the topic line:\n%s", reply.SystemHint)
	}
	for _, unwanted := range []string{"User profile", "reply only to the addressed user"} {
		if strings.Contains(reply.SystemHint+reply.TurnHint, unwanted) {
			t.Errorf("hint must not say %q for a task without a requester:\n%s\n%s", unwanted, reply.SystemHint, reply.TurnHint)
		}
	}
}

func TestScheduledTaskBlockFallbacks(t *testing.T) {
	t.Parallel()

	block := renderScheduledTask(ScheduledTask{
		Prompt:     "Do it.",
		CreatedAt:  time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
		Occurrence: time.Date(2026, 12, 14, 8, 0, 0, 0, time.FixedZone("x", 3*3600)),
		Manual:     true,
	})

	for _, want := range []string{
		"Created by: a chat member\n",
		"Started manually at 2026-12-14T05:00:00Z, outside its schedule.",
		"Previous run: never\n",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("block lacks %q:\n%s", want, block)
		}
	}
}

// Without a task the builder still renders the current message.
func TestReplyContextWithoutScheduledTaskKeepsTheCurrentMessage(t *testing.T) {
	t.Parallel()

	builder, _ := scheduledTestBuilder(t)
	reply := mustBuildReplyContext(t, builder, ReplyInput{
		Scope:          state.ConversationScope{ChatID: -100},
		Trigger:        TriggerMention,
		CurrentMessage: state.Message{Name: "Bob", Text: "hello there"},
	})

	if got := messageText(reply.UserMessage); !strings.Contains(got, "hello there") {
		t.Fatalf("user message = %q", got)
	}
	if !strings.Contains(reply.TurnHint, "User profile") {
		t.Fatalf("turn hint = %q", reply.TurnHint)
	}
}
