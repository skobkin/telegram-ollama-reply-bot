package tooluse

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/reminders"
)

const addScheduledTaskToolName = "add_scheduled_task"

// scheduleListResultCharBudget is list_chat_schedule's result budget. A listed
// task carries its prompt (up to 4000 characters); the prompt is shortened
// first when the list does not fit.
const scheduleListResultCharBudget = 6000

// scheduledTaskParameters is the argument schema of add_scheduled_task: the
// schedule fields are those of add_schedule_item. The limits repeat
// reminders.MaxTaskTitleRunes and MaxTaskPromptRunes (a test keeps them in
// step).
const scheduledTaskParameters = `{"type":"object","properties":{"title":{"type":"string","maxLength":80,"description":"Short name of the task, shown in lists and in the chat when a run fails"},"prompt":{"type":"string","maxLength":4000,"description":"Self-contained instruction to carry out on every run"},"schedule_type":{"type":"string","enum":["one_shot","interval_days","interval_weeks","weekdays","monthly"],"description":"Task schedule type"},"run_at":{"type":"string","description":"RFC3339 timestamp with timezone offset for the first run. Required for one_shot and interval-based tasks."},"timezone":{"type":"string","description":"IANA timezone such as Europe/Moscow. Required for weekday and monthly tasks."},"interval_value":{"type":"integer","minimum":1,"description":"Positive interval count for interval_days and interval_weeks tasks."},"weekdays":{"type":"array","items":{"type":"string","enum":["monday","tuesday","wednesday","thursday","friday","saturday","sunday"]},"minItems":1,"description":"Weekdays used by the weekdays schedule type."},"day_of_month":{"type":"integer","minimum":1,"maximum":31,"description":"Day of month used by the monthly schedule type."},"time_of_day":{"type":"string","description":"24-hour local time in HH:MM format for weekday and monthly schedules."}},"required":["title","prompt","schedule_type"],"additionalProperties":false}`

func (r *Runtime) scheduledTaskDefinition() Definition {
	return Definition{
		Name: addScheduledTaskToolName,
		Description: "Schedule a task for the current chat when the user explicitly asks for something to be done by the bot on a schedule, " +
			"such as a daily digest or a weekly check, as opposed to a plain reminder (use add_schedule_item for those). " +
			"On every run the bot executes the prompt as a fresh turn with its usual tools and posts the result to this chat, or says nothing when there is nothing to report. " +
			"The run has no access to this conversation, so write the prompt as a complete, self-contained instruction: what to do, what to look at, the language and the format of the answer, and when to stay silent. " +
			"Do not rely on \"as discussed\" or on the current time. " +
			"Use get_current_time first when you need to anchor relative time, and ask the user if a calendar-based task lacks timezone context.",
		Parameters:       json.RawMessage(scheduledTaskParameters),
		InvocationPolicy: InvocationPolicyExplicitRequestOnly,
		Visibility:       VisibilityStandard,
		ResultCharBudget: reminderResultCharBudget,
		SideEffecting:    true,
		ScheduleChanging: true,
		Handler:          r.addScheduledTask,
		// Resolve runs before advertisement and again before dispatch, so a
		// chat with scheduled tasks disabled neither sees the tool nor can
		// call it.
		Resolve: scheduledTaskPresentation,
	}
}

// scheduledTaskPresentation gates add_scheduled_task on the chat's scheduled
// tasks switch, taken from the run's operation snapshot, and keeps it off
// proactive turns: nobody asked for a task there, yet the call would carry the
// identity of whoever wrote the triggering message.
func scheduledTaskPresentation(call CallContext, p Presentation) (Presentation, bool) {
	if call.run == nil || !call.run.scheduledTasksEnabled || call.run.proactive {
		return p, false
	}

	return p, true
}

func (r *Runtime) addScheduledTask(ctx context.Context, callCtx CallContext, args json.RawMessage) (toolResult, error) {
	if r.reminders == nil {
		return toolResult{}, NewToolError("tool_unavailable", ErrorUnavailable, "The reminder service is unavailable.", false, "")
	}
	// The dispatch re-resolves the definition; this keeps a handler reached
	// any other way from creating a task in a chat that disabled them.
	if _, available := scheduledTaskPresentation(callCtx, Presentation{}); !available {
		return toolResult{}, NewToolError("tool_unavailable", ErrorUnavailable, "Scheduled tasks are disabled in this chat.", false, "")
	}

	var payload struct {
		Title  string `json:"title"`
		Prompt string `json:"prompt"`
		reminders.CreateRequest
		// Shadows CreateRequest.Text, which this tool does not declare and
		// would otherwise accept and drop.
		Text json.RawMessage `json:"text"`
	}
	if !decodeToolJSON(args, &payload) || payload.Text != nil {
		return toolResult{}, refusedScheduleArguments("title, prompt, "+scheduleFieldNames, scheduleFieldTypes)
	}

	limit := callCtx.run.runtime.ScheduledTasksMaxPerChat
	if limit < 1 {
		// A hand-built snapshot; stored values are at least 1 by the setting's range.
		limit = adminconfig.DefaultRuntimeSettings().ScheduledTasksMaxPerChat
	}

	// Neither the title nor the prompt is logged: the prompt is model-written
	// instructions and the title may repeat them.
	task, err := r.reminders.AddTask(ctx, callCtx.Scope, requesterUserID(callCtx), reminders.TaskCreateRequest{
		Title:    payload.Title,
		Prompt:   payload.Prompt,
		Schedule: payload.CreateRequest,
	}, limit)
	if errors.Is(err, reminders.ErrReminderNoIdentity) {
		return toolResult{}, NewToolError("reminder_forbidden", ErrorPermanent, "Anonymous and channel senders cannot own scheduled tasks.", false, "")
	}
	if err != nil {
		return toolResult{}, err
	}

	result := toolResult{
		Status:  "ok",
		Summary: "Scheduled task created",
		Data: map[string]any{
			"id":          task.ID,
			"kind":        string(reminders.KindTask),
			"title":       task.Title,
			"summary":     reminders.ScheduleSummary(task),
			"next_due_at": task.NextDueAt.Format(time.RFC3339),
			"chat_id":     task.Scope.ChatID,
			"topic_id":    task.Scope.TopicID,
		},
	}
	logToolResult(callCtx, result, "reminder_id", task.ID, "next_due_at", task.NextDueAt.Format(time.RFC3339))

	return result, nil
}

// scheduleItemPresentation hides a reminder-changing tool on proactive turns.
func scheduleItemPresentation(call CallContext, p Presentation) (Presentation, bool) {
	if call.run != nil && call.run.proactive {
		return p, false
	}

	return p, true
}

// ScheduleChangingToolNames lists the registered tools that create, change or
// remove scheduled items, in registration order. A scheduled task run leaves
// them out of its tool allowlist, so a task cannot schedule more work.
func (r *Runtime) ScheduleChangingToolNames() []string {
	var names []string
	for _, definition := range r.registry.DefaultDefinitions() {
		if definition.ScheduleChanging {
			names = append(names, definition.Name)
		}
	}

	return names
}

// scheduleItemData describes one live scheduled item for list_chat_schedule:
// the fields of both kinds plus, for a task, its title and prompt. The state
// is the item's status: active, paused or failed.
func (r *Runtime) scheduleItemData(item reminders.Reminder, requesterID int64) map[string]any {
	kind := item.Kind.OrDefault()
	data := map[string]any{
		"id":                   item.ID,
		"kind":                 string(kind),
		"summary":              reminders.ScheduleSummary(item),
		"next_due_at":          item.NextDueAt.Format(time.RFC3339),
		"state":                string(item.State),
		"topic_id":             item.Scope.TopicID,
		"creator_user_id":      item.CreatorUserID,
		"can_manage":           r.reminders.CanManage(item, requesterID),
		"consecutive_failures": item.ConsecutiveFailures,
		"counters": map[string]int{
			"delivered":        item.Counters.Delivered,
			"silent":           item.Counters.Silent,
			"failed":           item.Counters.Failed,
			"skipped_access":   item.Counters.SkippedAccess,
			"skipped_disabled": item.Counters.SkippedDisabled,
		},
	}
	if kind == reminders.KindTask {
		data["title"] = item.Title
		data["prompt"] = item.Prompt
	} else {
		data["text"] = item.Text
	}
	if !item.LastRunAt.IsZero() {
		data["last_run_at"] = item.LastRunAt.Format(time.RFC3339)
	}
	if item.LastOutcome != "" {
		data["last_outcome"] = string(item.LastOutcome)
		data["last_outcome_at"] = item.LastOutcomeAt.Format(time.RFC3339)
	}

	return data
}

// scheduleItemLabel is the model-facing summary noun for a kind.
func scheduleItemLabel(kind reminders.Kind) string {
	if kind.OrDefault() == reminders.KindTask {
		return "Scheduled task"
	}

	return "Reminder"
}
