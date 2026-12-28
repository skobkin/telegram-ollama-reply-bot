package tooluse

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

const unknownScheduleFieldPrefix = "Bad JSON, unknown field or wrong type. Use only "

type scheduleArgumentsCase struct {
	tool    string
	runtime func() (*Runtime, *scheduleStoreStub)
	handler func(*Runtime) func(context.Context, CallContext, json.RawMessage) (toolResult, error)
	// valid is a call that succeeds, so only the added argument can fail it.
	valid map[string]any
}

func scheduleArgumentsCases() []scheduleArgumentsCase {
	runAt := time.Now().Add(time.Hour).Format(time.RFC3339)

	return []scheduleArgumentsCase{
		{
			tool:    "add_schedule_item",
			runtime: emptyScheduleRuntime,
			handler: func(r *Runtime) func(context.Context, CallContext, json.RawMessage) (toolResult, error) {
				return r.addScheduleItem
			},
			valid: map[string]any{"text": "tea", "schedule_type": "one_shot", "run_at": runAt},
		},
		{
			tool:    "update_schedule_item",
			runtime: scheduleRuntime,
			handler: func(r *Runtime) func(context.Context, CallContext, json.RawMessage) (toolResult, error) {
				return r.updateScheduleItem
			},
			valid: map[string]any{"reminder_id": "rem_1", "text": "new", "schedule_type": "one_shot", "run_at": runAt},
		},
		{
			tool:    "remove_schedule_item",
			runtime: scheduleRuntime,
			handler: func(r *Runtime) func(context.Context, CallContext, json.RawMessage) (toolResult, error) {
				return r.removeScheduleItem
			},
			valid: map[string]any{"reminder_id": "rem_1"},
		},
		{
			tool:    addScheduledTaskToolName,
			runtime: emptyScheduleRuntime,
			handler: func(r *Runtime) func(context.Context, CallContext, json.RawMessage) (toolResult, error) {
				return r.addScheduledTask
			},
			valid: map[string]any{"title": "Digest", "prompt": "Summarize the news.", "schedule_type": "one_shot", "run_at": runAt},
		},
	}
}

func scheduleToolProperties(t *testing.T, tool string) map[string]string {
	t.Helper()

	definition, ok := newRegistry(&Runtime{}).Lookup(tool)
	if !ok {
		t.Fatalf("%s missing", tool)
	}
	var schema struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(definition.Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	properties := make(map[string]string, len(schema.Properties))
	for name, property := range schema.Properties {
		properties[name] = property.Type
	}

	return properties
}

// assertRejectedArguments calls the tool with its valid arguments plus extra
// and expects a refusal that leaves the store as it was.
func assertRejectedArguments(t *testing.T, tc scheduleArgumentsCase, extra map[string]any) {
	t.Helper()

	args := maps.Clone(tc.valid)
	maps.Copy(args, extra)
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}

	assertRefusedRawArguments(t, tc, raw)
}

func assertRefusedRawArguments(t *testing.T, tc scheduleArgumentsCase, raw json.RawMessage) {
	t.Helper()

	runtime, store := tc.runtime()
	before := maps.Clone(store.items)
	_, err := tc.handler(runtime)(context.Background(), taskCall(1, 5), raw)

	var toolErr *ToolError
	if !errors.As(err, &toolErr) {
		t.Fatalf("args %s: error = %v, want a tool error", raw, err)
	}
	if toolErr.Code != "invalid_arguments" || toolErr.Class != ErrorArguments || !toolErr.Retryable {
		t.Fatalf("args %s: error = %+v", raw, toolErr)
	}
	if !maps.Equal(store.items, before) {
		t.Fatalf("args %s: store changed to %+v", raw, store.items)
	}

	list, ok := strings.CutPrefix(toolErr.Message, unknownScheduleFieldPrefix)
	if !ok {
		t.Fatalf("message = %q", toolErr.Message)
	}
	named := strings.Split(strings.TrimSuffix(list, "."), ", ")
	slices.Sort(named)
	properties := scheduleToolProperties(t, tc.tool)
	if want := slices.Sorted(maps.Keys(properties)); !slices.Equal(named, want) {
		t.Fatalf("message names %v, the schema declares %v", named, want)
	}
	if _, shortened := normalizeResultReport(ErrorResult(toolErr)); shortened {
		t.Fatalf("message (%d) or hint (%d) is shortened: %+v", len(toolErr.Message), len(toolErr.RecoveryHint), toolErr)
	}
	wantHint := "reminder_id is a string."
	if _, ok := properties["schedule_type"]; ok {
		wantHint = "interval_value and day_of_month are integers, weekdays is an array of strings, the rest are strings."
	}
	if toolErr.RecoveryHint != wantHint {
		t.Fatalf("hint = %q, want %q", toolErr.RecoveryHint, wantHint)
	}
}

func TestScheduleToolsRejectUnknownArguments(t *testing.T) {
	t.Parallel()

	for _, tc := range scheduleArgumentsCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			assertRejectedArguments(t, tc, map[string]any{"time": "18:00"})
		})
	}
}

func TestScheduleToolsRejectWrongValueTypes(t *testing.T) {
	t.Parallel()

	for _, tc := range scheduleArgumentsCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			extra := map[string]any{"interval_value": "2"}
			if tc.tool == "remove_schedule_item" {
				extra = map[string]any{"reminder_id": 1}
			}
			assertRejectedArguments(t, tc, extra)
		})
	}
}

// add_scheduled_task's schema has no text, although the schedule request the
// handler decodes into does.
func TestAddScheduledTaskRejectsText(t *testing.T) {
	t.Parallel()

	for _, tc := range scheduleArgumentsCases() {
		if tc.tool != addScheduledTaskToolName {
			continue
		}
		for _, value := range []any{"tea", "", nil} {
			assertRejectedArguments(t, tc, map[string]any{"text": value})
		}
		assertRejectedArguments(t, tc, map[string]any{"Text": "tea"})
	}
}

func TestScheduleToolsAcceptEveryDeclaredArgument(t *testing.T) {
	t.Parallel()

	samples := map[string]any{"string": "x", "integer": 1, "array": []string{"monday"}}
	for _, tc := range scheduleArgumentsCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			args := map[string]any{}
			for name, kind := range scheduleToolProperties(t, tc.tool) {
				sample, ok := samples[kind]
				if !ok {
					t.Fatalf("no sample value for %s of type %q", name, kind)
				}
				args[name] = sample
			}
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}

			// The values need not make a valid schedule, only pass decoding.
			runtime, _ := tc.runtime()
			_, err = tc.handler(runtime)(context.Background(), taskCall(1, 5), raw)
			if err != nil && strings.HasPrefix(err.Error(), unknownScheduleFieldPrefix) {
				t.Fatalf("declared arguments %s rejected: %v", raw, err)
			}
		})
	}
}

func TestScheduleToolsRejectMalformedArguments(t *testing.T) {
	t.Parallel()

	for _, tc := range scheduleArgumentsCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			valid, err := json.Marshal(tc.valid)
			if err != nil {
				t.Fatal(err)
			}
			assertRefusedRawArguments(t, tc, valid[:len(valid)-1])
			assertRefusedRawArguments(t, tc, json.RawMessage(""))
		})
	}
}

func TestScheduleToolsCheckAccessBeforeDecoding(t *testing.T) {
	t.Parallel()

	proactive := taskCall(1, 5)
	proactive.run.proactive = true
	disabled := taskCall(1, 5)
	disabled.run.scheduledTasksEnabled = false

	for _, tc := range scheduleArgumentsCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			args := maps.Clone(tc.valid)
			args["time"] = "18:00"
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			check := func(runtime *Runtime, call CallContext, want string) {
				t.Helper()

				_, err := tc.handler(runtime)(context.Background(), call, raw)
				if got := toolErrorCode(t, err); got != want {
					t.Fatalf("code = %q, want %q", got, want)
				}
			}

			check(&Runtime{}, taskCall(1, 5), "tool_unavailable")
			runtime, _ := tc.runtime()
			if tc.tool == addScheduledTaskToolName {
				check(runtime, disabled, "tool_unavailable")

				return
			}
			check(runtime, proactive, "explicit_request_required")
		})
	}
}
