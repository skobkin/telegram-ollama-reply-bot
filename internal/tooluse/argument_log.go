package tooluse

import (
	"encoding/json"
	"slices"
)

// argumentLogFields describes which arguments a rejected call carried. Keys are
// model-written text, so only the names the tool's schema declares are reported
// and the others are counted. Values are never read. Arguments that are not a
// JSON object report no names.
func argumentLogFields(parameters, arguments json.RawMessage) []any {
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	var sent map[string]json.RawMessage
	if json.Unmarshal(parameters, &schema) != nil || json.Unmarshal(arguments, &sent) != nil {
		sent = nil
	}

	names := make([]string, 0, len(sent))
	for name := range sent {
		if _, declared := schema.Properties[name]; declared {
			names = append(names, name)
		}
	}
	slices.Sort(names)

	return []any{"argument_names", names, "unknown_argument_count", len(sent) - len(names)}
}
