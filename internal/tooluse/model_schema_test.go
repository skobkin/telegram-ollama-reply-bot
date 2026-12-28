package tooluse

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/llm"
)

func TestModelToolSchema(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{
			name: "false becomes true",
			in:   `{"type":"object","properties":{"a":{"type":"string"}},"required":["a"],"additionalProperties":false}`,
			want: `{"additionalProperties":true,"properties":{"a":{"type":"string"}},"required":["a"],"type":"object"}`,
		},
		{
			name: "absent becomes true",
			in:   `{"type":"object","properties":{"a":{"type":"string"}}}`,
			want: `{"additionalProperties":true,"properties":{"a":{"type":"string"}},"type":"object"}`,
		},
		{
			name: "schema valued is kept",
			in:   `{"type":"object","properties":{"a":{"type":"string"}},"additionalProperties":{"type":"integer"}}`,
			want: `{"additionalProperties":{"type":"integer"},"properties":{"a":{"type":"string"}},"type":"object"}`,
		},
		{
			name: "root anyOf and oneOf are dropped, nested ones kept",
			in:   `{"type":"object","properties":{"a":{"anyOf":[{"type":"string"},{"type":"null"}]}},"anyOf":[{"required":["a"]}],"oneOf":[{"required":["a"]}]}`,
			want: `{"additionalProperties":true,"properties":{"a":{"anyOf":[{"type":"string"},{"type":"null"}]}},"type":"object"}`,
		},
		{
			name: "fields only the alternatives declare move to the root",
			in:   `{"type":"object","properties":{"z":{"type":"string"},"action":{"type":"string"}},"required":["action"],"oneOf":[{"properties":{"action":{"const":"create"},"title":{"type":"string"},"ref":{"type":"string"}},"required":["title"]},{"properties":{"action":{"const":"close"},"id":{"type":"integer"},"ref":{"type":"integer"}},"required":["id"]},{"properties":{"action":{"const":"open"},"id":{"type":"integer"},"note":false}},{"$ref":"#/$defs/x"},true]}`,
			want: `{"additionalProperties":true,"properties":{"z":{"type":"string"},"action":{"type":"string"},"id":{"type":"integer"},"ref":{"anyOf":[{"type":"string"},{"type":"integer"}]},"title":{"type":"string"}},"required":["action"],"type":"object"}`,
		},
		{
			name: "property order is kept",
			in:   `{"type":"object","properties":{"z":{"type":"string"},"a":{"type":"string","enum":["y","b"]}},"additionalProperties":true}`,
			want: `{"additionalProperties":true,"properties":{"z":{"type":"string"},"a":{"type":"string","enum":["y","b"]}},"type":"object"}`,
		},
		{
			name: "empty properties",
			in:   `{"type":"object","properties":{},"additionalProperties":false}`,
			want: `{"type":"object","properties":{},"additionalProperties":false}`,
		},
		{
			name: "no properties",
			in:   `{"type":"object","anyOf":[{"required":["a"]}]}`,
			want: `{"type":"object","anyOf":[{"required":["a"]}]}`,
		},
		{
			name: "properties not an object",
			in:   `{"type":"object","properties":[1]}`,
			want: `{"type":"object","properties":[1]}`,
		},
		{name: "not an object", in: `true`, want: `true`},
		{name: "invalid JSON", in: `{"type":`, want: `{"type":`},
		{name: "empty", in: ``, want: ``},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := json.RawMessage(tc.in)
			if got := string(modelToolSchema(in)); got != tc.want {
				t.Fatalf("modelToolSchema() = %s, want %s", got, tc.want)
			}
			if string(in) != tc.in {
				t.Fatalf("input was mutated: %s", in)
			}
		})
	}
}

func TestBuiltRequestCarriesModelSchema(t *testing.T) {
	const builtIn = "datetime_math"
	const external = "mcp_stub_lookup"
	const externalSchema = `{"type":"object","properties":{"query":{"type":"string"}},"anyOf":[{"required":["query"]}]}`

	stub := &stubLLM{responses: []llm.Response{{Message: llm.TextMessage(llm.RoleAssistant, "done")}}}
	runtime := newEventRuntime(t, stub, &recordingDispatcher{})
	runtime.registry.Register(Definition{
		Name:        external,
		Description: "external stub",
		Parameters:  json.RawMessage(externalSchema),
		Handler: func(context.Context, CallContext, json.RawMessage) (toolResult, error) {
			return toolResult{Status: "ok"}, nil
		},
	})
	registered, _ := runtime.registry.Lookup(builtIn)
	before := string(registered.Parameters)

	if _, err := runtime.ReplyWithTools(context.Background(), eventRequest()); err != nil {
		t.Fatalf("ReplyWithTools() error = %v", err)
	}

	seen := 0
	for _, tool := range stub.lastBuildTools {
		if tool.Name != builtIn && tool.Name != external {
			continue
		}
		seen++
		raw := string(tool.Parameters)
		if !strings.Contains(raw, `"additionalProperties":true`) || strings.Contains(raw, `"anyOf"`) {
			t.Fatalf("%s advertised unadjusted schema: %s", tool.Name, raw)
		}
	}
	if seen != 2 {
		t.Fatalf("expected both tools to be advertised, got %d", seen)
	}

	if after, _ := runtime.registry.Lookup(builtIn); string(after.Parameters) != before || !strings.Contains(before, `"additionalProperties":false`) {
		t.Fatalf("registry definition changed: %s", after.Parameters)
	}
	if after, _ := runtime.registry.Lookup(external); string(after.Parameters) != externalSchema {
		t.Fatalf("registry definition changed: %s", after.Parameters)
	}
}
