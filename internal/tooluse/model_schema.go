package tooluse

import "encoding/json"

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
// Only the root is decoded, so the order inside "properties" is kept. Schemas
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
	delete(schema, "anyOf")
	delete(schema, "oneOf")

	adjusted, err := json.Marshal(schema)
	if err != nil {
		return parameters
	}

	return adjusted
}
