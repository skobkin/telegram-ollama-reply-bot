package tooluse

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/llm"
)

func TestFailedToolCallLogsArgumentNames(t *testing.T) {
	const schema = `{"type":"object","properties":{"zeta":{"type":"string"},"alpha":{"type":"string"},"unused":{"type":"string"}},"additionalProperties":false}`

	for _, tc := range []struct {
		name        string
		arguments   string
		class       ErrorClass
		wantLogged  bool
		wantNames   []any
		wantUnknown float64
	}{
		{
			name:        "declared names only",
			arguments:   `{"zeta":"secret-value","alpha":"secret-value","secret-name":"secret-value","other-secret":1}`,
			class:       ErrorArguments,
			wantLogged:  true,
			wantNames:   []any{"alpha", "zeta"},
			wantUnknown: 2,
		},
		{
			name:        "other spellings log the declared name once",
			arguments:   `{"Alpha":"secret-value","ALPHA":"secret-value","Zeta":"secret-value","secret-name":1}`,
			class:       ErrorArguments,
			wantLogged:  true,
			wantNames:   []any{"alpha", "zeta"},
			wantUnknown: 1,
		},
		{name: "empty object", arguments: `{}`, class: ErrorArguments, wantLogged: true, wantNames: []any{}},
		{name: "not an object", arguments: `["secret-value"]`, class: ErrorArguments, wantLogged: true, wantNames: []any{}},
		{name: "invalid JSON", arguments: `{"secret-name`, class: ErrorArguments, wantLogged: true, wantNames: []any{}},
		{name: "other error class", arguments: `{"alpha":"secret-value"}`, class: ErrorPermanent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubLLM{responses: []llm.Response{
				{Message: llm.Message{
					Role:      llm.RoleAssistant,
					ToolCalls: []llm.ToolCall{{ID: "call-1", Name: "stub_tool", Arguments: json.RawMessage(tc.arguments)}},
				}},
				{Message: llm.TextMessage(llm.RoleAssistant, "done")},
			}}
			runtime := newEventRuntime(t, stub, &recordingDispatcher{})
			logs := &bytes.Buffer{}
			runtime.logger = slog.New(slog.NewJSONHandler(logs, nil))
			runtime.registry.Register(Definition{
				Name:       "stub_tool",
				Parameters: json.RawMessage(schema),
				Handler: func(context.Context, CallContext, json.RawMessage) (toolResult, error) {
					return toolResult{Status: "error", Error: NewToolError("stub_failure", tc.class, "stub failure", false, "")}, nil
				},
			})

			if _, err := runtime.ReplyWithTools(context.Background(), eventRequest()); err != nil {
				t.Fatalf("ReplyWithTools() error = %v", err)
			}

			if strings.Contains(logs.String(), "secret") {
				t.Fatalf("model-written text reached the logs: %s", logs)
			}

			var record map[string]any
			for _, line := range strings.Split(logs.String(), "\n") {
				if !strings.Contains(line, `"msg":"tool call failed"`) {
					continue
				}
				if err := json.Unmarshal([]byte(line), &record); err != nil {
					t.Fatal(err)
				}
			}
			if record == nil {
				t.Fatalf("no failure warning: %s", logs)
			}

			names, hasNames := record["argument_names"]
			unknown, hasUnknown := record["unknown_argument_count"]
			if hasNames != tc.wantLogged || hasUnknown != tc.wantLogged {
				t.Fatalf("argument fields presence: %v", record)
			}
			if tc.wantLogged && (!reflect.DeepEqual(names, tc.wantNames) || unknown != tc.wantUnknown) {
				t.Fatalf("argument_names = %v, unknown_argument_count = %v", names, unknown)
			}
		})
	}
}
