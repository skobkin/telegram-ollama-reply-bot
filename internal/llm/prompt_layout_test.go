package llm

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"
)

// These tests keep the prompt prefix stable, so a backend can reuse its cache
// (#260).

func layoutRequest(t *testing.T, reply ChatReplyContext, extra ...Message) []Message {
	t.Helper()

	renderer, err := NewStaticPromptRenderer(true)
	if err != nil {
		t.Fatalf("NewStaticPromptRenderer: %v", err)
	}
	service := &Service{prompts: renderer, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	request, err := service.BuildChatToolRequest(context.Background(), PromptScope{}, reply, "model", nil, "policy", extra, false)
	if err != nil {
		t.Fatalf("BuildChatToolRequest: %v", err)
	}

	return request.Messages
}

func layoutReply() ChatReplyContext {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

	return ChatReplyContext{
		SystemHint:      "Context hints:\n- Chat type: \"group\".",
		TurnHint:        "- Trigger: mention.\n- User profile:\n  First name: \"Alice\".",
		Now:             at,
		History:         []Message{TextMessage(RoleUser, "older"), TextMessage(RoleAssistant, "answer")},
		UserMessage:     TextMessage(RoleUser, "Alice: first"),
		RetainedHistory: &ConversationMetadata{RetainedMessages: 2, OldestMessageAt: at, NewestMessageAt: at},
	}
}

func TestSystemMessageHoldsNoPerTurnValues(t *testing.T) {
	t.Parallel()

	reply := layoutReply()
	reply.EarlierSummary = "they talked about pho"
	messages := layoutRequest(t, reply)

	renderer, err := NewStaticPromptRenderer(true)
	if err != nil {
		t.Fatalf("NewStaticPromptRenderer: %v", err)
	}
	rendered, err := renderer.RenderChatSystemPrompt(context.Background(), PromptScope{}, "model", reply.SystemHint, "policy")
	if err != nil {
		t.Fatalf("RenderChatSystemPrompt: %v", err)
	}

	// The whole message: any addition, labelled or not, would break the prefix.
	system := messages[0].Text()
	if want := rendered + "\n\n" + turnContextSentence; system != want {
		t.Errorf("system message = %q, want %q", system, want)
	}
	for _, unwanted := range []string{"Conversation metadata", "now=", reply.EarlierSummary, "Trigger: mention", "Alice"} {
		if strings.Contains(system, unwanted) {
			t.Errorf("system message contains %q:\n%s", unwanted, system)
		}
	}
}

func TestFinalMessageCarriesTheTurnContextBlock(t *testing.T) {
	t.Parallel()

	reply := layoutReply()
	reply.EarlierSummary = "they talked about pho"
	messages := layoutRequest(t, reply)

	if len(messages) != 5 {
		t.Fatalf("message count = %d: %+v", len(messages), messages)
	}
	if got := messages[1]; got.Role != RoleUser || got.Text() != "[Earlier conversation summary: they talked about pho]" {
		t.Errorf("summary message = %+v", got)
	}
	final := messages[4]
	block, ok := strings.CutSuffix(final.Text(), "\n\nAlice: first")
	if final.Role != RoleUser || !ok {
		t.Fatalf("final message = %+v", final)
	}
	for _, want := range []string{turnContextHeader, reply.TurnHint, "now=2026-03-04T05:06:07Z", "retained_messages=2", "conversation_messages_in_context=3"} {
		if !strings.Contains(block, want) {
			t.Errorf("block lacks %q:\n%s", want, block)
		}
	}
	if !strings.HasPrefix(block, turnContextHeader+"\n") {
		t.Errorf("block does not start with the header:\n%s", block)
	}
	if !strings.Contains(final.Text(), "\n"+turnContextFooter+"\n\nAlice: first") {
		t.Errorf("block does not end with the footer and a blank line:\n%s", final.Text())
	}
}

func TestPromptPrefixIsStableAcrossTurns(t *testing.T) {
	t.Parallel()

	first := layoutReply()
	second := layoutReply()
	second.TurnHint = "- Trigger: reply.\n- User profile:\n  First name: \"Bob\"."
	second.Now = first.Now.Add(7 * time.Minute)
	second.History = append(second.History, TextMessage(RoleUser, "Alice: first"), TextMessage(RoleAssistant, "reply"))
	second.UserMessage = TextMessage(RoleUser, "Bob: second")
	second.RetainedHistory = &ConversationMetadata{RetainedMessages: 4, OldestMessageAt: first.Now, NewestMessageAt: second.Now}

	one := layoutRequest(t, first)
	two := layoutRequest(t, second)

	// System message and the shared history: everything before turn one's
	// final message.
	if shared := len(one) - 1; !reflect.DeepEqual(one[:shared], two[:shared]) {
		t.Fatalf("prefix differs between turns:\n%+v\n%+v", one[:shared], two[:shared])
	}
}

func TestLoopStepsOfATurnOnlyAppend(t *testing.T) {
	t.Parallel()

	reply := layoutReply()
	first := layoutRequest(t, reply)
	second := layoutRequest(t, reply, TextMessage(RoleAssistant, "call"), TextMessage(RoleTool, "result"))

	if len(second) != len(first)+2 || !reflect.DeepEqual(second[:len(first)], first) {
		t.Fatalf("second step does not start with the first:\n%+v\n%+v", first, second)
	}
	if !strings.Contains(first[len(first)-1].Text(), "now=2026-03-04T05:06:07Z") {
		t.Fatalf("the turn's clock is not in the final message: %q", first[len(first)-1].Text())
	}
}

func TestNewSummaryLeavesTheSystemMessageUnchanged(t *testing.T) {
	t.Parallel()

	reply := layoutReply()
	before := layoutRequest(t, reply)
	reply.EarlierSummary = "new summary"
	after := layoutRequest(t, reply)

	if !reflect.DeepEqual(before[0], after[0]) {
		t.Fatalf("system message changed:\n%s\n%s", before[0].Text(), after[0].Text())
	}
}

func TestCallerUserMessageIsNotModified(t *testing.T) {
	t.Parallel()

	reply := layoutReply()
	// Spare capacity catches an append into the caller's backing array.
	parts := make([]Part, 1, 4)
	parts[0] = Part{Type: PartTypeText, Text: "Alice: first"}
	reply.UserMessage.Parts = parts
	layoutRequest(t, reply)
	messages := layoutRequest(t, reply)

	if len(reply.UserMessage.Parts) != 1 || !reflect.DeepEqual(parts[:cap(parts)], []Part{{Type: PartTypeText, Text: "Alice: first"}, {}, {}, {}}) {
		t.Fatalf("caller's parts modified: %+v", parts[:cap(parts)])
	}
	if got := strings.Count(messages[len(messages)-1].Text(), "Conversation metadata"); got != 1 {
		t.Fatalf("metadata count in the final message = %d", got)
	}
}
