package tooluse

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestDatetimeMathSchemaRequiresOnlyOperation(t *testing.T) {
	r := newRegistryForTest(t)
	def, _ := r.registry.Lookup("datetime_math")

	var root map[string]json.RawMessage
	if err := json.Unmarshal(def.Parameters, &root); err != nil {
		t.Fatal(err)
	}
	if _, ok := root["anyOf"]; ok {
		t.Fatal("per-operation requirements belong to the description, not a root anyOf")
	}
	if got := string(root["required"]); got != `["operation"]` {
		t.Fatalf("required = %s", got)
	}
}

func TestDatetimeMathDescriptionExamples(t *testing.T) {
	r := newRegistryForTest(t)
	def, _ := r.registry.Lookup("datetime_math")

	var schema jsonschema.Schema
	if err := json.Unmarshal(def.Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}

	var operations []string
	for _, example := range regexp.MustCompile(`\{[^{}]*\}`).FindAllString(def.Description, -1) {
		var args map[string]any
		if err := json.Unmarshal([]byte(example), &args); err != nil {
			t.Fatalf("%s: %v", example, err)
		}
		if err := resolved.Validate(args); err != nil {
			t.Fatalf("%s: %v", example, err)
		}
		result, err := datetimeMathHandler(context.Background(), CallContext{}, json.RawMessage(example))
		if err != nil || result.Status != "ok" {
			t.Fatalf("%s: err=%v result=%+v", example, err, result.Error)
		}
		operation, _ := args["operation"].(string)
		operations = append(operations, operation)
	}

	if want := []string{"diff", "shift", "weekday", "convert_timezone"}; !slices.Equal(operations, want) {
		t.Fatalf("examples for %v, want %v", operations, want)
	}
}
