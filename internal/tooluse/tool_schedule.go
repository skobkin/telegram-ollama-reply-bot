package tooluse

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"telegram-ollama-reply-bot/internal/reminders"
)

// The tools that change the schedule decode strictly: an ignored misnamed field
// would report success while the old schedule stays. The field lists name what each schema
// declares (a test keeps them in step).
const (
	scheduleFieldNames = "schedule_type, run_at, timezone, interval_value, weekdays, day_of_month, time_of_day"
	scheduleFieldTypes = "interval_value and day_of_month are integers, weekdays is an array of strings, the rest are strings."
)

// refusedScheduleArguments answers arguments the strict decoder refused.
func refusedScheduleArguments(fields, hint string) error {
	return NewToolError("invalid_arguments", ErrorArguments, "Bad JSON, unknown field or wrong type. Use only "+fields+".", true, hint)
}

func (r *Runtime) listChatSchedule(ctx context.Context, callCtx CallContext, _ json.RawMessage) (toolResult, error) {
	if r.reminders == nil {
		return toolResult{}, NewToolError("tool_unavailable", ErrorUnavailable, "The reminder service is unavailable.", false, "")
	}

	items, err := r.reminders.ListChatReminders(ctx, callCtx.Scope.ChatID)
	if err != nil {
		return toolResult{}, err
	}

	requesterID := requesterUserID(callCtx)
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		result = append(result, r.scheduleItemData(item, requesterID))
	}

	toolResult := toolResult{
		Status:  "ok",
		Summary: fmt.Sprintf("Found %d scheduled item(s)", len(result)),
		Data: map[string]any{
			"chat_id":   callCtx.Scope.ChatID,
			"topic_id":  callCtx.Scope.TopicID,
			"reminders": result,
		},
	}
	logToolResult(callCtx, toolResult, "reminders_count", len(result))

	return toolResult, nil
}

func (r *Runtime) addScheduleItem(ctx context.Context, callCtx CallContext, args json.RawMessage) (toolResult, error) {
	if r.reminders == nil {
		return toolResult{}, NewToolError("tool_unavailable", ErrorUnavailable, "The reminder service is unavailable.", false, "")
	}

	// The definition is hidden on proactive turns; this keeps a handler
	// reached any other way from acting on whoever wrote the triggering message.
	if callCtx.run != nil && callCtx.run.proactive {
		return toolResult{}, NewToolError("explicit_request_required", ErrorPermanent,
			"Reminders can only be created when a user asks the bot directly.", false,
			"Tell the user to mention the bot to create it.")
	}

	var payload reminders.CreateRequest
	if !decodeToolJSON(args, &payload) {
		return toolResult{}, refusedScheduleArguments("text, "+scheduleFieldNames, scheduleFieldTypes)
	}

	reminder, err := r.reminders.AddReminder(ctx, callCtx.Scope, requesterUserID(callCtx), payload)
	if err != nil {
		return toolResult{}, err
	}

	result := toolResult{
		Status:  "ok",
		Summary: "Reminder created",
		Data: map[string]any{
			"id":          reminder.ID,
			"text":        reminder.Text,
			"summary":     reminders.ScheduleSummary(reminder),
			"next_due_at": reminder.NextDueAt.Format(time.RFC3339),
			"chat_id":     reminder.Scope.ChatID,
			"topic_id":    reminder.Scope.TopicID,
		},
	}
	logToolResult(callCtx, result, "reminder_id", reminder.ID, "next_due_at", reminder.NextDueAt.Format(time.RFC3339))

	return result, nil
}

func (r *Runtime) removeScheduleItem(ctx context.Context, callCtx CallContext, args json.RawMessage) (toolResult, error) {
	if r.reminders == nil {
		return toolResult{}, NewToolError("tool_unavailable", ErrorUnavailable, "The reminder service is unavailable.", false, "")
	}
	// On a proactive turn nobody asked for anything, yet the call would carry
	// the identity of whoever wrote the triggering message.
	if callCtx.run != nil && callCtx.run.proactive {
		return toolResult{}, NewToolError("explicit_request_required", ErrorPermanent,
			"Scheduled items can only be removed when a user asks the bot directly.", false,
			// Not "reply": under mentions_only a reply is not an explicit turn.
			"Tell the user to mention the bot to remove it.")
	}

	var payload struct {
		ReminderID string `json:"reminder_id"`
	}
	if !decodeToolJSON(args, &payload) {
		return toolResult{}, refusedScheduleArguments("reminder_id", "reminder_id is a string.")
	}
	if payload.ReminderID == "" {
		return toolResult{}, invalidArguments("reminder_id is required")
	}

	reminder, err := r.reminders.RemoveReminder(ctx, callCtx.Scope, requesterUserID(callCtx), payload.ReminderID)
	if err != nil {
		return toolResult{}, err
	}

	// For a task the stored text is its title.
	result := toolResult{
		Status:  "ok",
		Summary: scheduleItemLabel(reminder.Kind) + " removed",
		Data: map[string]any{
			"id":       reminder.ID,
			"kind":     string(reminder.Kind.OrDefault()),
			"text":     reminder.Text,
			"chat_id":  reminder.Scope.ChatID,
			"topic_id": reminder.Scope.TopicID,
		},
	}
	logToolResult(callCtx, result, "reminder_id", reminder.ID)

	return result, nil
}

func (r *Runtime) updateScheduleItem(ctx context.Context, callCtx CallContext, args json.RawMessage) (toolResult, error) {
	if r.reminders == nil {
		return toolResult{}, NewToolError("tool_unavailable", ErrorUnavailable, "The reminder service is unavailable.", false, "")
	}
	// On a proactive turn nobody asked for anything, yet the call would carry
	// the identity of whoever wrote the triggering message.
	if callCtx.run != nil && callCtx.run.proactive {
		return toolResult{}, NewToolError("explicit_request_required", ErrorPermanent,
			"Reminders can only be updated when a user asks the bot directly.", false,
			// Not "reply": under mentions_only a reply is not an explicit turn.
			"Tell the user to mention the bot to update it.")
	}

	var payload struct {
		ReminderID string `json:"reminder_id"`
		reminders.UpdateRequest
	}
	if !decodeToolJSON(args, &payload) {
		return toolResult{}, refusedScheduleArguments("reminder_id, text, "+scheduleFieldNames, scheduleFieldTypes)
	}
	if payload.ReminderID == "" {
		return toolResult{}, invalidArguments("reminder_id is required")
	}

	reminder, err := r.reminders.UpdateReminder(ctx, callCtx.Scope, requesterUserID(callCtx), payload.ReminderID, payload.UpdateRequest)
	if err != nil {
		return toolResult{}, err
	}

	result := toolResult{
		Status:  "ok",
		Summary: "Reminder updated",
		Data: map[string]any{
			"id":          reminder.ID,
			"text":        reminder.Text,
			"summary":     reminders.ScheduleSummary(reminder),
			"next_due_at": reminder.NextDueAt.Format(time.RFC3339),
			"state":       string(reminder.State),
			"chat_id":     reminder.Scope.ChatID,
			"topic_id":    reminder.Scope.TopicID,
		},
	}
	logToolResult(callCtx, result, "reminder_id", reminder.ID, "next_due_at", reminder.NextDueAt.Format(time.RFC3339))

	return result, nil
}

// requesterUserID is the user a reminder call acts for, zero when the
// triggering message identifies no particular user.
func requesterUserID(callCtx CallContext) int64 {
	if callCtx.Requester.SharedSender {
		return 0
	}

	return callCtx.Requester.FromID
}
