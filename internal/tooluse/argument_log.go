package tooluse

import (
	"encoding/json"
	"slices"
	"strings"
)

// argumentLogFields describes which arguments a rejected call carried. Keys are
// model-written text, so only the names the tool's schema declares are reported
// (in the declared spelling, matched without case as encoding/json does) and the
// others are counted. Values are never read. Arguments that are not a JSON
// object report no names.
func argumentLogFields(parameters, arguments json.RawMessage) []any {
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	var sent map[string]json.RawMessage
	if json.Unmarshal(parameters, &schema) != nil || json.Unmarshal(arguments, &sent) != nil {
		sent = nil
	}

	names := make([]string, 0, len(sent))
	unknown := 0
	for key := range sent {
		if name, ok := declaredName(schema.Properties, key); ok {
			names = append(names, name)
		} else {
			unknown++
		}
	}
	slices.Sort(names)

	return []any{"argument_names", slices.Compact(names), "unknown_argument_count", unknown}
}

// declaredName finds the property a sent key stands for, preferring an exact
// match.
func declaredName(properties map[string]json.RawMessage, key string) (string, bool) {
	if _, ok := properties[key]; ok {
		return key, true
	}
	for name := range properties {
		if strings.EqualFold(name, key) {
			return name, true
		}
	}

	return "", false
}
