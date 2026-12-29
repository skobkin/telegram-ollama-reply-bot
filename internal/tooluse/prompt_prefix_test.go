package tooluse

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/state"
)

type prefixRequestBody struct {
	Messages []json.RawMessage `json:"messages"`
	Tools    json.RawMessage   `json:"tools"`
}

// The bytes a backend sees must share a prefix between the loop steps of one
// turn and between two turns of one chat, so it can reuse its cache (#260).
// The bodies are compared parsed: the SDK writes messages before tools, so a
// raw byte prefix would never reach the tools.
func TestBackendRequestsKeepAStablePromptPrefix(t *testing.T) {
	const toolCall = `{"model":"chat-model","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"calculate","arguments":"{\"expression\":\"2+2\"}"}}]}}]}`
	const text = `{"model":"chat-model","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"four"}}]}`

	var (
		mu     sync.Mutex
		bodies []prefixRequestBody
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body prefixRequestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		mu.Lock()
		bodies = append(bodies, body)
		response := text
		if len(bodies) == 1 {
			response = toolCall
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(server.Close)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.LLMConfig{}
	cfg.Backends.OpenAICompat = config.OpenAICompatBackendConfig{BaseURL: server.URL + "/v1", APIToken: "token"}
	renderer, err := llm.NewStaticPromptRenderer(true)
	if err != nil {
		t.Fatalf("NewStaticPromptRenderer: %v", err)
	}
	service, err := llm.NewService(cfg, renderer, nil, nil, logger)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	store := memoryConversations(t)
	runtime := New(service, store, &stubExtractor{}, nil, &stubActionSender{}, nil, logger, Config{BotIdentity: testBotIdentity})
	builder := llmcontext.NewReplyBuilder(store, func(_ context.Context, messages []state.Message, _ llmcontext.ImageRecognition) []state.Message {
		return messages
	})
	scope := state.ConversationScope{ChatID: -100}

	turn := func(messageID int, name string, question string, trigger llmcontext.TriggerKind) {
		t.Helper()

		current := state.Message{ChatID: scope.ChatID, MessageID: messageID, FromID: int64(messageID), Name: name, Username: strings.ToLower(name), Text: question}
		// As in the bot, the trigger is in the history before the turn runs.
		mustAppend(t, store, scope, current)
		reply, err := builder.BuildReplyContext(t.Context(), llmcontext.ReplyInput{
			Chat:           llmcontext.ChatContext{Type: "supergroup", Title: "Team"},
			User:           llmcontext.UserContext{FirstName: name, Username: strings.ToLower(name)},
			Scope:          scope,
			CurrentMessage: current,
			Trigger:        trigger,
		})
		if err != nil {
			t.Fatalf("BuildReplyContext: %v", err)
		}
		result, err := runtime.ReplyWithTools(t.Context(), ChatRequest{
			Scope:          scope,
			PromptScope:    llm.PromptScope{ChatID: scope.ChatID},
			ReplyContext:   reply,
			RequestMessage: current,
			TurnConfig:     llm.TurnConfig{GenerationModel: "chat-model"},
		})
		if err != nil {
			t.Fatalf("ReplyWithTools: %v", err)
		}
		mustAppend(t, store, scope, state.Message{ChatID: scope.ChatID, MessageID: messageID + 1, Name: testBotIdentity.Name, IsMe: true, Text: result.Reply})
	}
	turn(1, "Alice", "what is 2+2?", llmcontext.TriggerMention)
	turn(3, "Bob", "are you sure?", llmcontext.TriggerReply)

	if len(bodies) != 3 {
		t.Fatalf("requests = %d, want 3", len(bodies))
	}
	for i, body := range bodies[1:] {
		if !reflect.DeepEqual(body.Tools, bodies[0].Tools) {
			t.Errorf("tools of request %d differ", i+1)
		}
		if !reflect.DeepEqual(body.Messages[0], bodies[0].Messages[0]) {
			t.Errorf("system message of request %d differs:\n%s\n%s", i+1, bodies[0].Messages[0], body.Messages[0])
		}
	}

	first, step, next := bodies[0].Messages, bodies[1].Messages, bodies[2].Messages
	if len(step) <= len(first) || !reflect.DeepEqual(step[:len(first)], first) {
		t.Errorf("the second loop step does not start with the first one's messages:\n%s\n%s", first, step)
	}
	// Turn one: system, history copy of the trigger, final message.
	if len(first) != 3 || len(next) < len(first) {
		t.Fatalf("message counts = %d and %d", len(first), len(next))
	}
	if !reflect.DeepEqual(next[:2], first[:2]) || !strings.Contains(string(first[1]), "what is 2+2?") {
		t.Errorf("the next turn does not share the prefix up to the first trigger:\n%s\n%s", first, next)
	}
}
