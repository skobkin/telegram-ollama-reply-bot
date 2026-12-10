package llmcontext

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/memory"
)

func windowTestBuilder(t *testing.T, count int) (*ReplyBuilder, state.ConversationScope, state.ConversationStore) {
	t.Helper()

	stores := memory.New(memory.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	builder := NewReplyBuilder(stores.Conversations(), func(_ context.Context, messages []state.Message, _ ImageRecognition) []state.Message {
		return messages
	})
	scope := state.ConversationScope{ChatID: 10}
	for i := 1; i <= count; i++ {
		stores.Conversations().AppendMessage(scope, state.Message{
			Name:      "Alice",
			Text:      fmt.Sprintf("message %d", i),
			CreatedAt: time.Now().UTC(),
		})
	}

	return builder, scope, stores.Conversations()
}

func TestWindowForDerivesTheSummaryTail(t *testing.T) {
	if got := WindowFor(15, 5); got != (Window{Recent: 15, SummaryTail: 25}) {
		t.Fatalf("WindowFor(15, 5) = %+v", got)
	}
	if got := WindowFor(0, 5); got != (Window{}) {
		t.Fatalf("a zero limit keeps the full history: %+v", got)
	}
}

// A history window of 0 sends the whole stored history. Switching to it at
// runtime in a chat that already has a summary must not keep clamping the raw
// tail: summarization has stopped, so messages left out would never return.
func TestZeroHistoryWindowKeepsTheTailAfterAnEarlierSummary(t *testing.T) {
	builder, scope, store := windowTestBuilder(t, 100)
	if !store.SetEarlierSummary(scope, "earlier", 20, 0) {
		t.Fatal("summary not stored")
	}

	ctx := builder.BuildReplyContext(context.Background(), ReplyInput{
		Chat:           ChatContext{Type: "group"},
		Scope:          scope,
		CurrentMessage: state.Message{Name: "Alice", Text: "current"},
		Window:         WindowFor(0, 5),
	})
	if len(ctx.History) != 80 {
		t.Fatalf("got %d messages after the summary, want all 80", len(ctx.History))
	}
	if ctx.EarlierSummary != "earlier" {
		t.Fatalf("summary = %q", ctx.EarlierSummary)
	}
}

// Each operation brings its own window: one builder serves operations with
// different settings snapshots.
func TestReplyContextUsesTheOperationWindow(t *testing.T) {
	builder, scope, _ := windowTestBuilder(t, 10)

	for _, recent := range []int{3, 7} {
		ctx := builder.BuildReplyContext(context.Background(), ReplyInput{
			Chat:           ChatContext{Type: "group"},
			Scope:          scope,
			CurrentMessage: state.Message{Name: "Alice", Text: "current"},
			Window:         WindowFor(recent, 5),
		})
		if len(ctx.History) != recent {
			t.Fatalf("window %d: got %d messages", recent, len(ctx.History))
		}
	}
}

func TestDecisionHistoryIsCappedByTheDecisionLimit(t *testing.T) {
	builder, scope, store := windowTestBuilder(t, 12)

	messages, summary := builder.DecisionHistory(context.Background(), scope, WindowFor(15, 5), 4, ImageRecognition{})
	if len(messages) != 4 || summary != "" {
		t.Fatalf("got %d messages, summary %q", len(messages), summary)
	}
	if !strings.Contains(messages[0].Text, "message 9") || !strings.Contains(messages[3].Text, "message 12") {
		t.Fatalf("the newest messages must be kept: %q … %q", messages[0].Text, messages[3].Text)
	}

	// The reply window still bounds first; a limit above it changes nothing.
	messages, _ = builder.DecisionHistory(context.Background(), scope, WindowFor(5, 5), 20, ImageRecognition{})
	if len(messages) != 5 {
		t.Fatalf("the reply window bounds the decision history too: %d", len(messages))
	}

	// With a summary the summary still accompanies the capped tail.
	_ = store.SetEarlierSummary(scope, "summary of the start", 6, 0)
	messages, summary = builder.DecisionHistory(context.Background(), scope, WindowFor(15, 5), 2, ImageRecognition{})
	if len(messages) != 2 || summary != "summary of the start" {
		t.Fatalf("capped tail with summary: %d messages, summary %q", len(messages), summary)
	}
}

// Hydration describes images by the operation's image recognition setting:
// the reply context and the decision history both pass it through.
func TestHydrationGetsTheOperationsImageSetting(t *testing.T) {
	t.Parallel()

	stores := memory.New(memory.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	scope := state.ConversationScope{ChatID: 7}
	stores.Conversations().AppendMessage(scope, state.Message{Name: "Alice", Text: "hi", CreatedAt: time.Now().UTC()})

	var seen []ImageRecognition
	builder := NewReplyBuilder(stores.Conversations(), func(_ context.Context, messages []state.Message, images ImageRecognition) []state.Message {
		seen = append(seen, images)

		return messages
	})
	want := ImageRecognition{Enabled: false, Recognizer: "minimax_vlm"}

	builder.BuildReplyContext(context.Background(), ReplyInput{Scope: scope, Window: WindowFor(15, 5), Images: want,
		CurrentMessage: state.Message{MessageID: 2, ChatID: 7, Text: "now"}})
	builder.DecisionHistory(context.Background(), scope, WindowFor(15, 5), 10, want)

	if len(seen) != 3 {
		t.Fatalf("hydrate calls = %d, want 3 (history, current message, decision history)", len(seen))
	}
	for i, got := range seen {
		if got != want {
			t.Fatalf("call %d got %+v, want %+v", i, got, want)
		}
	}
}
