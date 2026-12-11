package tooluse

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/reminders"
)

func updateArgs(t *testing.T, fields map[string]any) json.RawMessage {
	t.Helper()

	fields["reminder_id"] = "rem_1"
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

func TestUpdateScheduleItemChangesTextAndSchedule(t *testing.T) {
	t.Parallel()

	runtime, store := scheduleRuntime()
	runAt := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)

	result, err := runtime.updateScheduleItem(context.Background(), scheduleCall(1, 7), updateArgs(t, map[string]any{
		"text":           "  new text ",
		"schedule_type":  "interval_days",
		"interval_value": 3,
		"run_at":         runAt.Format(time.RFC3339),
	}))
	if err != nil {
		t.Fatalf("updateScheduleItem() error = %v", err)
	}

	stored := store.items["rem_1"]
	if stored.Text != "new text" || stored.Schedule.Type != reminders.ScheduleTypeIntervalDays || stored.Schedule.IntervalValue != 3 || !stored.NextDueAt.Equal(runAt) {
		t.Fatalf("stored = %+v", stored)
	}
	if result.Status != "ok" || result.Summary != "Reminder updated" {
		t.Fatalf("result = %+v", result)
	}
	data, ok := result.Data.(map[string]any)
	if !ok {
		t.Fatalf("data = %#v", result.Data)
	}
	if data["id"] != "rem_1" || data["text"] != "new text" || data["next_due_at"] != runAt.Format(time.RFC3339) || data["chat_id"] != int64(1) || data["topic_id"] != 0 {
		t.Fatalf("data = %#v", data)
	}
	if summary, _ := data["summary"].(string); !strings.Contains(summary, "every 3 day(s)") {
		t.Fatalf("summary = %v", data["summary"])
	}
}

func TestUpdateScheduleItemTextOnly(t *testing.T) {
	t.Parallel()

	runtime, store := scheduleRuntime()
	before := store.items["rem_1"]

	if _, err := runtime.updateScheduleItem(context.Background(), scheduleCall(1, scheduleAdminID), updateArgs(t, map[string]any{"text": "reworded"})); err != nil {
		t.Fatalf("admin update error = %v", err)
	}
	after := store.items["rem_1"]
	if after.Text != "reworded" || after.Schedule != before.Schedule || !after.NextDueAt.Equal(before.NextDueAt) {
		t.Fatalf("stored = %+v, want only the text changed from %+v", after, before)
	}
}

func TestUpdateScheduleItemRefusedOnProactiveTurn(t *testing.T) {
	t.Parallel()

	for _, requester := range []int64{7, scheduleAdminID} {
		runtime, store := scheduleRuntime()
		before := store.items["rem_1"]
		call := scheduleCall(1, requester)
		call.run = &runState{proactive: true}

		_, err := runtime.updateScheduleItem(context.Background(), call, updateArgs(t, map[string]any{"text": "x"}))
		var toolErr *ToolError
		if !errors.As(err, &toolErr) || toolErr.Code != "explicit_request_required" {
			t.Fatalf("requester %d: error = %v, want explicit_request_required", requester, err)
		}
		if store.items["rem_1"] != before {
			t.Fatalf("requester %d: reminder changed on a proactive turn", requester)
		}
	}
}

func sharedSenderCall() CallContext {
	call := scheduleCall(1, 7)
	call.Requester.SharedSender = true

	return call
}

func TestUpdateScheduleItemErrors(t *testing.T) {
	t.Parallel()

	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	tests := []struct {
		name     string
		call     CallContext
		args     json.RawMessage
		wantErr  error
		wantCode string
	}{
		{name: "other user", call: scheduleCall(1, 8), args: updateArgs(t, map[string]any{"text": "x"}), wantErr: reminders.ErrReminderForbidden, wantCode: "reminder_forbidden"},
		{name: "wrong chat", call: scheduleCall(2, scheduleAdminID), args: updateArgs(t, map[string]any{"text": "x"}), wantErr: reminders.ErrReminderNotFound, wantCode: "reminder_not_found"},
		{name: "not found", call: scheduleCall(1, 7), args: json.RawMessage(`{"reminder_id":"rem_nope","text":"x"}`), wantErr: reminders.ErrReminderNotFound, wantCode: "reminder_not_found"},
		{name: "shared sender", call: sharedSenderCall(), args: updateArgs(t, map[string]any{"text": "x"}), wantErr: reminders.ErrReminderForbidden, wantCode: "reminder_forbidden"},
		{name: "schedule fields without a type", call: scheduleCall(1, 7), args: updateArgs(t, map[string]any{"run_at": future}), wantCode: "invalid_arguments"},
		{name: "empty update", call: scheduleCall(1, 7), args: updateArgs(t, map[string]any{}), wantCode: "invalid_arguments"},
		{name: "invalid schedule", call: scheduleCall(1, 7), args: updateArgs(t, map[string]any{"schedule_type": "one_shot", "run_at": "2001-01-01T00:00:00Z"}), wantCode: "invalid_arguments"},
		{name: "missing reminder_id", call: scheduleCall(1, 7), args: json.RawMessage(`{"text":"x"}`), wantCode: "invalid_arguments"},
		{name: "malformed JSON", call: scheduleCall(1, 7), args: json.RawMessage(`{"reminder_id":`), wantCode: "invalid_arguments"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runtime, store := scheduleRuntime()
			before := store.items["rem_1"]

			_, err := runtime.updateScheduleItem(context.Background(), tc.call, tc.args)
			if err == nil {
				t.Fatal("expected an error")
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			if got := ClassifyError(err, true).Code; got != tc.wantCode {
				t.Fatalf("error code = %q, want %q (%v)", got, tc.wantCode, err)
			}
			if store.items["rem_1"] != before {
				t.Fatalf("reminder changed after a failed update: %+v", store.items["rem_1"])
			}
		})
	}
}

func TestUpdateScheduleItemUnavailableWithoutService(t *testing.T) {
	t.Parallel()

	_, err := (&Runtime{}).updateScheduleItem(context.Background(), scheduleCall(1, 7), updateArgs(t, map[string]any{"text": "x"}))
	var toolErr *ToolError
	if !errors.As(err, &toolErr) || toolErr.Code != "tool_unavailable" {
		t.Fatalf("error = %v, want tool_unavailable", err)
	}
}

func TestUpdateScheduleItemRegistryEntry(t *testing.T) {
	t.Parallel()

	registry := newRegistry(&Runtime{})
	update, ok := registry.Lookup("update_schedule_item")
	if !ok {
		t.Fatal("update_schedule_item is not registered")
	}
	if update.InvocationPolicy != InvocationPolicyExplicitRequestOnly || !update.SideEffecting || update.ResultCharBudget != reminderResultCharBudget || update.Handler == nil {
		t.Fatalf("definition = %+v", update)
	}
	for _, want := range []string{"list_chat_schedule", "schedule_type", "explicitly"} {
		if !strings.Contains(update.Description, want) {
			t.Errorf("description %q does not mention %q", update.Description, want)
		}
	}

	type schema struct {
		Properties           map[string]json.RawMessage `json:"properties"`
		Required             []string                   `json:"required"`
		AdditionalProperties *bool                      `json:"additionalProperties"`
	}
	parse := func(raw json.RawMessage) schema {
		var s schema
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatalf("schema: %v", err)
		}

		return s
	}
	got := parse(update.Parameters)
	if !slices.Equal(got.Required, []string{"reminder_id"}) || got.AdditionalProperties == nil || *got.AdditionalProperties {
		t.Fatalf("required = %v additionalProperties = %v", got.Required, got.AdditionalProperties)
	}

	add, _ := registry.Lookup("add_schedule_item")
	addProps := parse(add.Parameters).Properties
	if len(got.Properties) != len(addProps)+1 {
		t.Fatalf("update has %d properties, add has %d", len(got.Properties), len(addProps))
	}
	if _, ok := got.Properties["reminder_id"]; !ok {
		t.Fatal("reminder_id is not a property")
	}
	for name := range addProps {
		if _, ok := got.Properties[name]; !ok {
			t.Errorf("add_schedule_item field %q is missing from update_schedule_item", name)
		}
	}
}

func TestReminderNotFoundHintMentionsUpdating(t *testing.T) {
	t.Parallel()

	hint := ClassifyError(reminders.ErrReminderNotFound, true).RecoveryHint
	if !strings.Contains(hint, "list_chat_schedule") || !strings.Contains(hint, "updating") {
		t.Fatalf("hint = %q", hint)
	}
}
