package bot

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/state"

	tg "github.com/mymmrac/telego"
)

// turnObservation is everything a turn leaves behind that the extraction of
// the message-free core must not change.
type turnObservation struct {
	effects  turnEffects
	requests []fakeAPIRequest
	messages []state.Message
	builds   int
	// hint is the context hints (system and turn) of the last request built
	// for the model.
	hint string
}

func observeTurn(t *testing.T, p *proactiveTestBot, scope state.ConversationScope, effects turnEffects) turnObservation {
	t.Helper()

	p.api.mu.Lock()
	requests := make([]fakeAPIRequest, 0, len(p.api.requests))
	for _, request := range p.api.requests {
		// The typing indicator is best-effort and sent from its own goroutine,
		// so whether it lands before the snapshot depends on timing, not on
		// what the extraction changed.
		if request.Method != "sendChatAction" {
			requests = append(requests, request)
		}
	}
	p.api.mu.Unlock()

	messages := mustSnapshot(t, p.history.ConversationStore, scope).Messages
	for i := range messages {
		// Wall-clock stamps differ between two runs by construction.
		messages[i].CreatedAt = time.Time{}
		if messages[i].ReplyTo != nil {
			quoted := *messages[i].ReplyTo
			quoted.CreatedAt = time.Time{}
			messages[i].ReplyTo = &quoted
		}
	}

	p.llm.mu.Lock()
	// Both hints together: the chat is described in the system prompt, the
	// sender in the turn context block.
	hint := p.llm.lastHint + "\n" + p.llm.lastTurnHint
	p.llm.mu.Unlock()

	return turnObservation{effects: effects, requests: requests, messages: messages, builds: p.llm.buildCount(), hint: hint}
}

// TestTurnCoreWithWrapperEquivalentTargetMatchesWrapper pins the extraction
// of the message-free core: running runTurn with the target the wrapper
// builds from a message, spelled out field by field, leaves exactly the same
// effects, Bot API calls, history and LLM requests as runConversationTurn
// for that message, on the success, failure and silence paths.
func TestTurnCoreWithWrapperEquivalentTargetMatchesWrapper(t *testing.T) {
	quoted := &tg.Message{
		MessageID: 5, MessageThreadID: 77,
		Chat: tg.Chat{ID: -100999, Type: tg.ChatTypeSupergroup, Title: "Test Group"},
		From: &tg.User{ID: 22, Username: "alice", FirstName: "Alice"},
		Text: "earlier question",
	}
	msg := tg.Message{
		MessageID: 12, MessageThreadID: 77,
		Chat:           tg.Chat{ID: -100999, Type: tg.ChatTypeSupergroup, Title: "Test Group"},
		From:           &tg.User{ID: 21, Username: "bob", FirstName: "Bob", LastName: "Builder", IsPremium: true},
		Text:           "hello",
		MediaGroupID:   "group-1",
		ReplyToMessage: quoted,
	}
	// The target the wrapper must build from msg, written out by hand so a
	// field the wrapper forgets to copy fails here.
	target := turnTarget{
		ChatID:           -100999,
		ChatType:         tg.ChatTypeSupergroup,
		ChatTitle:        "Test Group",
		TopicID:          77,
		ReplyToMessageID: 12,
		ReplyToMessage:   quoted,
		User:             llmcontext.UserContext{Username: "bob", FirstName: "Bob", LastName: "Builder", IsPremium: true},
		MediaGroupID:     "group-1",
	}
	if got := turnTargetFromMessage(msg); !reflect.DeepEqual(got, target) {
		t.Fatalf("turnTargetFromMessage = %+v, want %+v", got, target)
	}

	for _, tc := range []struct {
		name string
		// wantReply marks the case that must deliver and record a reply, so
		// the comparison is not between two empty observations.
		wantReply bool
		prepare   func(*proactiveTestBot)
		opts      turnOptions
		resolved  adminconfig.ResolvedChatConfig
	}{
		{
			name:      "explicit reply",
			wantReply: true,
			opts:      turnOptions{trigger: llmcontext.TriggerMention, errorPolicy: explicitErrors, delivery: deliverAndRecord, typingFallback: true},
		},
		{
			name:    "explicit generation error",
			prepare: func(p *proactiveTestBot) { p.llm.err = errors.New("backend failure") },
			opts:    turnOptions{trigger: llmcontext.TriggerMention, errorPolicy: explicitErrors, delivery: deliverAndRecord, typingFallback: true},
		},
		{
			name:    "silent generation error",
			prepare: func(p *proactiveTestBot) { p.llm.err = errors.New("backend failure") },
			opts:    turnOptions{trigger: llmcontext.TriggerProactive, errorPolicy: silentErrors, delivery: deliverAndRecord},
		},
		{
			name: "intentional silence",
			prepare: func(p *proactiveTestBot) {
				p.llm.responses = []llm.Response{toolCallResponse(llm.ToolCall{ID: "silence", Name: "say_nothing", Arguments: []byte(`{}`)})}
			},
			opts: turnOptions{trigger: llmcontext.TriggerProactive, errorPolicy: silentErrors, delivery: deliverAndRecord},
		},
		{
			name: "discarded text",
			opts: turnOptions{trigger: llmcontext.TriggerProactive, errorPolicy: silentErrors, delivery: discardText},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(turn func(*Bot, context.Context, state.Message, adminconfig.ResolvedChatConfig) turnEffects) turnObservation {
				p := newProactiveTestBot(t, nil)
				if tc.prepare != nil {
					tc.prepare(p)
				}
				scope := scopeFromMessage(msg)
				user := state.Message{MessageID: msg.MessageID, ChatID: msg.Chat.ID, TopicID: msg.MessageThreadID, FromID: 21, Text: msg.Text}
				mustAppend(t, p.history, scope, user)
				resolved := tc.resolved
				resolved.Runtime = adminconfig.DefaultRuntimeSettings()

				return observeTurn(t, p, scope, turn(p.bot, context.Background(), user, resolved))
			}

			viaWrapper := run(func(b *Bot, ctx context.Context, user state.Message, resolved adminconfig.ResolvedChatConfig) turnEffects {
				return b.runConversationTurn(ctx, msg, user, resolved, tc.opts)
			})
			viaCore := run(func(b *Bot, ctx context.Context, user state.Message, resolved adminconfig.ResolvedChatConfig) turnEffects {
				return b.runTurn(ctx, target, user, resolved, tc.opts)
			})

			if !reflect.DeepEqual(viaCore, viaWrapper) {
				t.Fatalf("core with the wrapper's target diverged from the wrapper:\ncore    %+v\nwrapper %+v", viaCore, viaWrapper)
			}
			if tc.wantReply {
				last := viaWrapper.messages[len(viaWrapper.messages)-1]
				if !viaWrapper.effects.TextConfirmed || len(viaWrapper.requests) == 0 || !last.IsMe || last.ReplyTo == nil || last.TopicID != 77 {
					t.Fatalf("the reply case did not deliver and record a quoted reply: %+v", viaWrapper)
				}
			}
			if tc.wantReply {
				assertExplicitReplyTarget(t, viaWrapper, 12, 77)
				assertExplicitReplyTarget(t, viaCore, 12, 77)
			}
			if viaWrapper.builds == 0 {
				t.Fatal("fixture never reached the model")
			}
		})
	}
}

// assertExplicitReplyTarget pins the absolute values the comparison above
// cannot: a target zeroed in both runs would still make them equal. The
// delivered reply answers the trigger message in its topic, and the model's
// context carries the chat and the sender.
func assertExplicitReplyTarget(t *testing.T, got turnObservation, triggerID float64, topic float64) {
	t.Helper()

	var delivered map[string]any
	for _, request := range got.requests {
		if request.Method != "sendRichMessage" {
			continue
		}
		if err := json.Unmarshal([]byte(request.Body), &delivered); err != nil {
			t.Fatalf("decode the delivered reply: %v", err)
		}
	}
	if delivered == nil {
		t.Fatalf("no reply was delivered: %+v", got.requests)
	}

	reply, _ := delivered["reply_parameters"].(map[string]any)
	if reply["message_id"] != triggerID {
		t.Errorf("reply_parameters.message_id = %v, want the trigger %v: %+v", reply["message_id"], triggerID, delivered)
	}
	if delivered["message_thread_id"] != topic || delivered["chat_id"] != float64(-100999) {
		t.Errorf("the reply must go to chat -100999, topic %v: %+v", topic, delivered)
	}

	for _, want := range []string{`Chat title: "Test Group"`, `Chat type: "supergroup"`, `First name: "Bob"`, `Last name: "Builder"`, "Username: @bob"} {
		if !strings.Contains(got.hint, want) {
			t.Errorf("the model's context lacks %q:\n%s", want, got.hint)
		}
	}
}
