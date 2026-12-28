package tooluse

import (
	"bytes"
	"encoding/json"
	"slices"
)

// modelToolSchema returns the copy of a tool's argument schema that is sent to
// the model; the registry keeps its own, so handlers stay as strict as before.
// It works around two llama.cpp problems and can go once fixed builds are the
// norm:
//   - the Gemma 4 tool grammar accepts keys only in alphabetical order, so an
//     optional key that sorts before an already written one is lost
//     (https://github.com/ggml-org/llama.cpp/issues/35022, fix pending in
//     PR 35198). An open object adds a generic key rule after the required
//     keys, which lets the rest come in any order.
//   - builds before b13043 drop "properties" that sit beside a root
//     anyOf/oneOf.
//
// Only the root is adjusted. Nested objects can still hit the ordering problem:
// built-in schemas have to handle that themselves (as decision_assess does),
// MCP ones are left as sent. The open object helps ordering only in the Gemma 4
// grammar; other llama.cpp grammars keep declared names in order. Fields that
// only the alternatives of a root anyOf/oneOf declare move to the root as
// optional ones; the requirements stated there, and fields behind a $ref or a
// deeper anyOf/oneOf, are removed with it.
//
// The root "properties" text is kept, so its order is too. Schemas
// without properties, and ones that cannot be read, are returned unchanged.
func modelToolSchema(parameters json.RawMessage) json.RawMessage {
	var schema, properties map[string]json.RawMessage
	if json.Unmarshal(parameters, &schema) != nil ||
		json.Unmarshal(schema["properties"], &properties) != nil || len(properties) == 0 {
		return parameters
	}

	if additional, ok := schema["additionalProperties"]; !ok || string(additional) == "false" {
		schema["additionalProperties"] = json.RawMessage("true")
	}
	schema["properties"] = withAlternativeProperties(schema, properties)
	delete(schema, "anyOf")
	delete(schema, "oneOf")

	adjusted, err := json.Marshal(schema)
	if err != nil {
		return parameters
	}

	return adjusted
}

// withAlternativeProperties returns the root "properties" followed by the
// fields that only the root anyOf/oneOf alternatives declare, sorted by name. A
// field the alternatives describe differently accepts any of the descriptions.
func withAlternativeProperties(schema, declared map[string]json.RawMessage) json.RawMessage {
	extra := make(map[string][]json.RawMessage)
	for _, keyword := range []string{"anyOf", "oneOf"} {
		var alternatives []json.RawMessage
		if json.Unmarshal(schema[keyword], &alternatives) != nil {
			continue
		}
		for _, raw := range alternatives {
			var alternative struct {
				Properties map[string]json.RawMessage `json:"properties"`
			}
			if json.Unmarshal(raw, &alternative) != nil {
				continue
			}
			for name, property := range alternative.Properties {
				known := slices.ContainsFunc(extra[name], func(other json.RawMessage) bool { return bytes.Equal(other, property) })
				// A boolean schema only allows or forbids the field.
				if _, ok := declared[name]; !ok && !known && bytes.HasPrefix(property, []byte("{")) {
					extra[name] = append(extra[name], property)
				}
			}
		}
	}
	if len(extra) == 0 {
		return schema["properties"]
	}

	// Both texts are valid non-empty JSON objects, so they are joined as text:
	// decoding the root one would lose its order.
	added := make(map[string]any, len(extra))
	for name, descriptions := range extra {
		if len(descriptions) == 1 {
			added[name] = descriptions[0]
		} else {
			added[name] = map[string]any{"anyOf": descriptions}
		}
	}
	addedText, err := json.Marshal(added)
	if err != nil {
		return schema["properties"]
	}

	return slices.Concat(bytes.TrimSuffix(schema["properties"], []byte("}")), []byte(","), addedText[1:])
}
