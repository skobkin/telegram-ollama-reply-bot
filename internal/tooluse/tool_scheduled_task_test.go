package tooluse

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/memory"
)

// taskRun is a run whose chat has scheduled tasks enabled, with a task cap.
func taskRun(maxPerChat int) *runState {
	runtime := adminconfig.DefaultRuntimeSettings()
	runtime.ScheduledTasksMaxPerChat = maxPerChat

	return &runState{scheduledTasksEnabled: true, runtime: runtime}
}

func taskCall(chatID int64, maxPerChat int) CallContext {
	call := scheduleCall(chatID, 7)
	call.run = taskRun(maxPerChat)

	return call
}

func taskArgs(t *testing.T, overrides map[string]any) json.RawMessage {
	t.Helper()

	args := map[string]any{
		"title":         "Morning digest",
		"prompt":        "Summarize the overnight news in two sentences.",
		"schedule_type": "one_shot",
		"run_at":        time.Now().Add(time.Hour).Format(time.RFC3339),
	}
	for key, value := range overrides {
		if value == nil {
			delete(args, key)

			continue
		}
		args[key] = value
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

func emptyScheduleRuntime() (*Runtime, *scheduleStoreStub) {
	store := &scheduleStoreStub{items: map[string]reminders.Reminder{}}
	service := reminders.NewService(store, nil, []int64{scheduleAdminID}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	return &Runtime{reminders: service}, store
}

func storedTasks(store *scheduleStoreStub) []reminders.Reminder {
	var tasks []reminders.Reminder
	for _, item := range store.items {
		if item.Kind == reminders.KindTask {
			tasks = append(tasks, item)
		}
	}

	return tasks
}

func putTask(store *scheduleStoreStub, id string, taskState reminders.State) {
	store.items[id] = reminders.Reminder{
		ID: id, Scope: state.ConversationScope{ChatID: 1}, CreatorUserID: 7,
		Kind: reminders.KindTask, Title: id, Prompt: "prompt of " + id, Text: id, State: taskState,
	}
}

func toolErrorCode(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}

	return ClassifyError(err, true).Code
}

func TestAddScheduledTaskStoresATask(t *testing.T) {
	t.Parallel()

	runtime, store := emptyScheduleRuntime()
	call := taskCall(1, 5)
	call.Scope.TopicID = 3

	result, err := runtime.addScheduledTask(context.Background(), call, taskArgs(t, nil))
	if err != nil {
		t.Fatalf("addScheduledTask() error = %v", err)
	}
	tasks := storedTasks(store)
	if len(tasks) != 1 {
		t.Fatalf("stored %d tasks, want 1", len(tasks))
	}
	task := tasks[0]
	if task.Title != "Morning digest" || task.Text != "Morning digest" || task.Prompt != "Summarize the overnight news in two sentences." {
		t.Fatalf("task = %+v, want the title in both title and legacy text and the prompt apart", task)
	}
	if task.State != reminders.StateActive || task.CreatorUserID != 7 || task.Scope != (state.ConversationScope{ChatID: 1, TopicID: 3}) {
		t.Fatalf("task = %+v, want an active task of user 7 bound to chat 1 topic 3", task)
	}
	data, _ := result.Data.(map[string]any)
	if data["id"] != task.ID || data["kind"] != "task" || data["title"] != "Morning digest" {
		t.Fatalf("result data = %#v", data)
	}
	if _, leaked := data["prompt"]; leaked {
		t.Fatalf("result echoes the prompt: %#v", data)
	}
}

func TestAddScheduledTaskTrimsAndSchedules(t *testing.T) {
	t.Parallel()

	runtime, store := emptyScheduleRuntime()
	args := taskArgs(t, map[string]any{
		"title": "  Weekly  ", "prompt": "  look  ", "schedule_type": "weekdays", "run_at": nil,
		"weekdays": []string{"monday"}, "timezone": "Europe/Moscow", "time_of_day": "09:30",
	})
	if _, err := runtime.addScheduledTask(context.Background(), taskCall(1, 5), args); err != nil {
		t.Fatalf("error = %v", err)
	}
	task := storedTasks(store)[0]
	if task.Title != "Weekly" || task.Prompt != "look" || task.Schedule.Type != reminders.ScheduleTypeWeekdays {
		t.Fatalf("task = %+v", task)
	}
}

func TestAddScheduledTaskRejectsBadScheduleAndStoresNothing(t *testing.T) {
	t.Parallel()

	runtime, store := emptyScheduleRuntime()
	_, err := runtime.addScheduledTask(context.Background(), taskCall(1, 5), taskArgs(t, map[string]any{"schedule_type": "yearly"}))
	if got := toolErrorCode(t, err); got != "invalid_arguments" {
		t.Fatalf("code = %q, want invalid_arguments", got)
	}
	if len(store.items) != 0 {
		t.Fatalf("stored %d items", len(store.items))
	}
}

func TestAddScheduledTaskLengthLimits(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		overrides map[string]any
		wantErr   bool
	}{
		{"title at the limit", map[string]any{"title": strings.Repeat("x", reminders.MaxTaskTitleRunes)}, false},
		{"title over the limit", map[string]any{"title": strings.Repeat("x", reminders.MaxTaskTitleRunes+1)}, true},
		{"multi-byte title counts characters", map[string]any{"title": strings.Repeat("я", reminders.MaxTaskTitleRunes)}, false},
		{"multi-byte title over the limit", map[string]any{"title": strings.Repeat("я", reminders.MaxTaskTitleRunes+1)}, true},
		{"prompt at the limit", map[string]any{"prompt": strings.Repeat("я", reminders.MaxTaskPromptRunes)}, false},
		{"prompt over the limit", map[string]any{"prompt": strings.Repeat("x", reminders.MaxTaskPromptRunes+1)}, true},
		{"blank title", map[string]any{"title": "   "}, true},
		{"missing title", map[string]any{"title": nil}, true},
		{"blank prompt", map[string]any{"prompt": " \n "}, true},
		{"missing prompt", map[string]any{"prompt": nil}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runtime, store := emptyScheduleRuntime()
			_, err := runtime.addScheduledTask(context.Background(), taskCall(1, 5), taskArgs(t, tc.overrides))
			if tc.wantErr {
				if got := toolErrorCode(t, err); got != "invalid_arguments" {
					t.Fatalf("code = %q, want invalid_arguments", got)
				}
				if len(store.items) != 0 {
					t.Fatalf("a rejected call stored %d items", len(store.items))
				}

				return
			}
			if err != nil {
				t.Fatalf("error = %v", err)
			}
			if len(storedTasks(store)) != 1 {
				t.Fatal("expected one task")
			}
		})
	}
}

func TestScheduledTaskSchemaLimitsMatchTheService(t *testing.T) {
	t.Parallel()

	var schema struct {
		Properties map[string]struct {
			MaxLength int `json:"maxLength"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal([]byte(scheduledTaskParameters), &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Properties["title"].MaxLength != reminders.MaxTaskTitleRunes || schema.Properties["prompt"].MaxLength != reminders.MaxTaskPromptRunes {
		t.Fatalf("schema limits %+v disagree with the service", schema.Properties)
	}

	var addItem struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	definition, ok := newRegistry(&Runtime{}).Lookup("add_schedule_item")
	if !ok {
		t.Fatal("add_schedule_item missing")
	}
	if err := json.Unmarshal(definition.Parameters, &addItem); err != nil {
		t.Fatal(err)
	}
	var task struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	_ = json.Unmarshal([]byte(scheduledTaskParameters), &task)
	for name := range addItem.Properties {
		if name == "text" {
			continue
		}
		if _, ok := task.Properties[name]; !ok {
			t.Errorf("schedule field %q of add_schedule_item is missing from add_scheduled_task", name)
		}
	}
	if !slices.Equal(schema.Required, []string{"title", "prompt", "schedule_type"}) {
		t.Fatalf("required = %v", schema.Required)
	}
}

func TestAddScheduledTaskCap(t *testing.T) {
	t.Parallel()

	runtime, store := emptyScheduleRuntime()
	call := taskCall(1, 2)
	for i := 0; i < 2; i++ {
		if _, err := runtime.addScheduledTask(context.Background(), call, taskArgs(t, nil)); err != nil {
			t.Fatalf("add %d error = %v", i, err)
		}
	}

	_, err := runtime.addScheduledTask(context.Background(), call, taskArgs(t, nil))
	if got := toolErrorCode(t, err); got != "invalid_arguments" {
		t.Fatalf("code = %q, want invalid_arguments", got)
	}
	var validation *reminders.ValidationError
	if !errors.As(err, &validation) || !strings.Contains(validation.Hint, "remove_schedule_item") {
		t.Fatalf("error = %v, want a hint that names remove_schedule_item", err)
	}
	if len(storedTasks(store)) != 2 {
		t.Fatalf("stored %d tasks, want 2", len(storedTasks(store)))
	}

	// Another chat has its own count.
	if _, err := runtime.addScheduledTask(context.Background(), taskCall(2, 2), taskArgs(t, nil)); err != nil {
		t.Fatalf("other chat error = %v", err)
	}
}

func TestAddScheduledTaskCapIgnoresFailedDoneAndReminders(t *testing.T) {
	t.Parallel()

	runtime, store := emptyScheduleRuntime()
	putTask(store, "task_failed", reminders.StateFailed)
	putTask(store, "task_done", reminders.StateDone)
	store.items["rem_1"] = reminders.Reminder{ID: "rem_1", Scope: state.ConversationScope{ChatID: 1}, CreatorUserID: 7, State: reminders.StateActive}

	if _, err := runtime.addScheduledTask(context.Background(), taskCall(1, 1), taskArgs(t, nil)); err != nil {
		t.Fatalf("a failed, a done task and a reminder must not use the slot: %v", err)
	}
	// The slot is taken now.
	if _, err := runtime.addScheduledTask(context.Background(), taskCall(1, 1), taskArgs(t, nil)); err == nil {
		t.Fatal("second task fitted under a cap of 1")
	}
}

func TestAddScheduledTaskCapCountsPausedTasks(t *testing.T) {
	t.Parallel()

	runtime, store := emptyScheduleRuntime()
	putTask(store, "task_paused", reminders.StatePaused)

	if _, err := runtime.addScheduledTask(context.Background(), taskCall(1, 1), taskArgs(t, nil)); err == nil {
		t.Fatal("a paused task must keep its slot")
	}
}

func TestAddScheduledTaskCapFallsBackToTheDefault(t *testing.T) {
	t.Parallel()

	runtime, store := emptyScheduleRuntime()
	call := scheduleCall(1, 7)
	call.run = &runState{scheduledTasksEnabled: true}
	want := adminconfig.DefaultRuntimeSettings().ScheduledTasksMaxPerChat
	for i := 0; i < want; i++ {
		if _, err := runtime.addScheduledTask(context.Background(), call, taskArgs(t, nil)); err != nil {
			t.Fatalf("add %d error = %v", i, err)
		}
	}
	if _, err := runtime.addScheduledTask(context.Background(), call, taskArgs(t, nil)); err == nil {
		t.Fatalf("task %d fitted", want+1)
	}
	if len(storedTasks(store)) != want {
		t.Fatalf("stored %d tasks, want %d", len(storedTasks(store)), want)
	}
}

func TestAddScheduledTaskNeedsAPersonalIdentity(t *testing.T) {
	t.Parallel()

	runtime, store := emptyScheduleRuntime()
	call := taskCall(1, 5)
	call.Requester.SharedSender = true

	_, err := runtime.addScheduledTask(context.Background(), call, taskArgs(t, nil))
	if got := ClassifyError(err, true); got.Code != "reminder_forbidden" || strings.Contains(got.Message, "reminder") || !strings.Contains(got.Message, "scheduled task") {
		t.Fatalf("error = %+v, want reminder_forbidden worded for tasks", got)
	}
	if len(store.items) != 0 {
		t.Fatalf("stored %d items", len(store.items))
	}
}

func TestAddScheduledTaskHandlerRefusesADisabledChat(t *testing.T) {
	t.Parallel()

	runtime, store := emptyScheduleRuntime()
	for name, run := range map[string]*runState{"no run": nil, "disabled": {runtime: adminconfig.DefaultRuntimeSettings()}} {
		call := scheduleCall(1, 7)
		call.run = run
		_, err := runtime.addScheduledTask(context.Background(), call, taskArgs(t, nil))
		if got := toolErrorCode(t, err); got != "tool_unavailable" {
			t.Fatalf("%s: code = %q, want tool_unavailable", name, got)
		}
	}
	if len(store.items) != 0 {
		t.Fatalf("stored %d items", len(store.items))
	}
}

func TestAddScheduledTaskDefinition(t *testing.T) {
	t.Parallel()

	definition, ok := newRegistry(&Runtime{}).Lookup(addScheduledTaskToolName)
	if !ok {
		t.Fatal("add_scheduled_task is not registered")
	}
	if definition.InvocationPolicy != InvocationPolicyExplicitRequestOnly || !definition.SideEffecting || definition.Resolve == nil {
		t.Fatalf("definition = %+v, want explicit-request-only, side-effecting and gated", definition)
	}
	if !strings.Contains(definition.Description, "self-contained") {
		t.Fatalf("description must tell the model to write a self-contained instruction: %q", definition.Description)
	}
	if !slices.Contains(newRegistry(&Runtime{}).defaults, addScheduledTaskToolName) {
		t.Fatal("the tool is not in the default (statistics catalog) set")
	}
}

// scheduledTaskRuntime is a full runtime over the schedule stub for end-to-end
// tool runs.
func scheduledTaskRuntime(stub *stubLLM) (*Runtime, *scheduleStoreStub) {
	store := &scheduleStoreStub{items: map[string]reminders.Reminder{}}
	service := reminders.NewService(store, nil, []int64{scheduleAdminID}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	runtime := New(
		stub,
		memory.New(memory.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil))).Conversations(),
		&stubExtractor{},
		nil,
		&stubActionSender{},
		service,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		Config{},
	)

	return runtime, store
}

func scheduledTaskRequest(enabled bool) ChatRequest {
	req := eventRequest()
	req.TurnConfig = llm.TurnConfig{ScheduledTasksEnabled: enabled}

	return req
}

// A chat with scheduled tasks disabled neither sees the tool nor can call it.
func TestAddScheduledTaskAdvertisedOnlyWhenEnabled(t *testing.T) {
	t.Parallel()

	for _, enabled := range []bool{true, false} {
		stub := &stubLLM{responses: []llm.Response{{Message: llm.TextMessage(llm.RoleAssistant, "done")}}}
		runtime, _ := scheduledTaskRuntime(stub)

		result, err := runtime.ReplyWithTools(context.Background(), scheduledTaskRequest(enabled))
		if err != nil {
			t.Fatal(err)
		}
		inSchemas := slices.Contains(toolDefinitionNames(stub.lastBuildTools), addScheduledTaskToolName)
		inAdvertised := slices.Contains(result.AdvertisedTools, addScheduledTaskToolName)
		inPolicy := strings.Contains(stub.lastBuildPolicy, addScheduledTaskToolName)
		for label, got := range map[string]bool{"tool schemas": inSchemas, "advertised set": inAdvertised, "tool policy": inPolicy} {
			if got != enabled {
				t.Errorf("enabled=%v: add_scheduled_task present in %s = %v", enabled, label, got)
			}
		}
		// The sibling reminder tool is unaffected.
		if !slices.Contains(result.AdvertisedTools, "add_schedule_item") {
			t.Errorf("enabled=%v: add_schedule_item must stay advertised", enabled)
		}
	}
}

func TestAddScheduledTaskCallRejectedWhenDisabled(t *testing.T) {
	t.Parallel()

	stub := &stubLLM{responses: []llm.Response{
		{Message: llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{
			{ID: "call-1", Name: addScheduledTaskToolName, Arguments: taskArgs(t, nil)},
		}}},
		{Message: llm.TextMessage(llm.RoleAssistant, "done")},
	}}
	runtime, store := scheduledTaskRuntime(stub)

	result, err := runtime.ReplyWithTools(context.Background(), scheduledTaskRequest(false))
	if err != nil {
		t.Fatal(err)
	}
	if len(store.items) != 0 {
		t.Fatalf("a disabled chat got %d stored items", len(store.items))
	}
	if len(result.ToolCalls) != 1 {
		t.Fatalf("records = %+v", result.ToolCalls)
	}
	record := result.ToolCalls[0]
	if record.Name != addScheduledTaskToolName || record.Executed || record.Rejection != RejectionNotAdvertised {
		t.Fatalf("record = %+v", record)
	}
	if len(stub.lastBuildExtras) != 2 || !strings.Contains(stub.lastBuildExtras[1].Text(), "tool_unavailable") {
		t.Fatalf("model must receive tool_unavailable, got %+v", stub.lastBuildExtras)
	}
}

func TestAddScheduledTaskCallExecutesWhenEnabled(t *testing.T) {
	t.Parallel()

	stub := &stubLLM{responses: []llm.Response{
		{Message: llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{
			{ID: "call-1", Name: addScheduledTaskToolName, Arguments: taskArgs(t, nil)},
		}}},
		{Message: llm.TextMessage(llm.RoleAssistant, "done")},
	}}
	runtime, store := scheduledTaskRuntime(stub)

	result, err := runtime.ReplyWithTools(context.Background(), scheduledTaskRequest(true))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.ToolCalls) != 1 || !result.ToolCalls[0].Executed || !result.ToolCalls[0].SideEffecting {
		t.Fatalf("records = %+v", result.ToolCalls)
	}
	tasks := storedTasks(store)
	if len(tasks) != 1 || tasks[0].Scope != (state.ConversationScope{ChatID: 7, TopicID: 3}) || tasks[0].CreatorUserID != 11 {
		t.Fatalf("stored tasks = %+v, want one for user 11 in chat 7 topic 3", tasks)
	}
}

// A proactive reply turn has no allowlist, so the tool itself must stay hidden
// there: nobody asked for a task, yet the call would carry the identity of
// whoever wrote the triggering message.
func TestScheduleCreationToolsAreOffProactiveTurns(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		tool string
		args json.RawMessage
	}{
		{addScheduledTaskToolName, taskArgs(t, nil)},
		{"add_schedule_item", json.RawMessage(`{"text":"x","schedule_type":"one_shot","run_at":"` + time.Now().Add(time.Hour).Format(time.RFC3339) + `"}`)},
	} {
		for _, proactive := range []bool{false, true} {
			stub := &stubLLM{responses: []llm.Response{
				{Message: llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "call-1", Name: tc.tool, Arguments: tc.args}}}},
				{Message: llm.TextMessage(llm.RoleAssistant, "done")},
			}}
			runtime, store := scheduledTaskRuntime(stub)
			req := scheduledTaskRequest(true)
			req.Proactive = proactive

			result, err := runtime.ReplyWithTools(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			advertised := slices.Contains(result.AdvertisedTools, tc.tool)
			if advertised == proactive {
				t.Fatalf("%s proactive=%v: advertised = %v", tc.tool, proactive, advertised)
			}
			if len(result.ToolCalls) != 1 {
				t.Fatalf("%s proactive=%v: records = %+v", tc.tool, proactive, result.ToolCalls)
			}
			record := result.ToolCalls[0]
			if record.Executed == proactive || (proactive && record.Rejection != RejectionNotAdvertised) {
				t.Fatalf("%s proactive=%v: record = %+v", tc.tool, proactive, record)
			}
			if stored := len(store.items); (stored == 1) == proactive {
				t.Fatalf("%s proactive=%v: stored %d items", tc.tool, proactive, stored)
			}
		}
	}
}

// All four schedule-changing tools are off proactive turns, not only the two
// that create items.
func TestEveryScheduleChangingToolIsOffProactiveTurns(t *testing.T) {
	t.Parallel()

	for _, proactive := range []bool{false, true} {
		stub := &stubLLM{responses: []llm.Response{{Message: llm.TextMessage(llm.RoleAssistant, "done")}}}
		runtime, _ := scheduledTaskRuntime(stub)
		req := scheduledTaskRequest(true)
		req.Proactive = proactive

		result, err := runtime.ReplyWithTools(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		names := runtime.ScheduleChangingToolNames()
		if len(names) != 4 {
			t.Fatalf("schedule-changing tools = %v, want four", names)
		}
		for _, name := range names {
			if advertised := slices.Contains(result.AdvertisedTools, name); advertised == proactive {
				t.Errorf("%s proactive=%v: advertised = %v", name, proactive, advertised)
			}
		}
	}
}

func TestScheduleCreationHandlersRefuseProactiveRuns(t *testing.T) {
	t.Parallel()

	runtime, store := emptyScheduleRuntime()
	call := taskCall(1, 5)
	call.run.proactive = true
	if _, err := runtime.addScheduledTask(context.Background(), call, taskArgs(t, nil)); toolErrorCode(t, err) != "tool_unavailable" {
		t.Fatalf("addScheduledTask error = %v", err)
	}
	args := json.RawMessage(`{"text":"x","schedule_type":"one_shot","run_at":"` + time.Now().Add(time.Hour).Format(time.RFC3339) + `"}`)
	if _, err := runtime.addScheduleItem(context.Background(), call, args); toolErrorCode(t, err) != "explicit_request_required" {
		t.Fatalf("addScheduleItem error = %v", err)
	}
	if len(store.items) != 0 {
		t.Fatalf("stored %d items", len(store.items))
	}
}

// Every tool that changes the schedule carries the flag the scheduled-run
// allowlist is built from.
func TestScheduleChangingToolsAreFlagged(t *testing.T) {
	t.Parallel()

	runtime := &Runtime{}
	runtime.registry = newRegistry(runtime)
	want := []string{"add_schedule_item", "remove_schedule_item", "update_schedule_item", addScheduledTaskToolName}
	got := runtime.ScheduleChangingToolNames()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("ScheduleChangingToolNames() = %v, want %v", got, want)
	}

	// A new tool that looks like a schedule writer must be flagged or named
	// here on purpose.
	readOnly := map[string]bool{"list_chat_schedule": true}
	for _, definition := range runtime.registry.DefaultDefinitions() {
		name := strings.ToLower(definition.Name)
		looksLikeScheduling := strings.Contains(name, "schedule") || strings.Contains(name, "remind")
		if looksLikeScheduling && !definition.ScheduleChanging && !readOnly[definition.Name] {
			t.Errorf("%s looks like a scheduling tool but is not marked ScheduleChanging", definition.Name)
		}
		if definition.ScheduleChanging && !definition.SideEffecting {
			t.Errorf("%s changes the schedule but is not side-effecting", definition.Name)
		}
	}
}

func TestAddScheduledTaskErrorHints(t *testing.T) {
	t.Parallel()

	runtime, store := emptyScheduleRuntime()
	putTask(store, "task_1", reminders.StateActive)

	_, err := runtime.addScheduledTask(context.Background(), taskCall(1, 1), taskArgs(t, nil))
	capErr := ClassifyError(err, true)
	if capErr.Retryable || !strings.Contains(capErr.RecoveryHint, "remove_schedule_item") || strings.Contains(capErr.RecoveryHint, "schedule fields") {
		t.Fatalf("cap error = %+v, want non-retryable with a limit hint", capErr)
	}

	_, err = runtime.addScheduledTask(context.Background(), taskCall(2, 5), taskArgs(t, map[string]any{"title": strings.Repeat("x", 81)}))
	titleErr := ClassifyError(err, true)
	if !titleErr.Retryable || !strings.Contains(titleErr.RecoveryHint, "title") {
		t.Fatalf("title error = %+v", titleErr)
	}
	_, err = runtime.addScheduledTask(context.Background(), taskCall(2, 5), taskArgs(t, map[string]any{"prompt": strings.Repeat("x", 4001)}))
	promptErr := ClassifyError(err, true)
	if !promptErr.Retryable || !strings.Contains(promptErr.RecoveryHint, "prompt") {
		t.Fatalf("prompt error = %+v", promptErr)
	}

	// A schedule mistake keeps the schedule hint.
	_, err = runtime.addScheduledTask(context.Background(), taskCall(2, 5), taskArgs(t, map[string]any{"schedule_type": "yearly"}))
	if got := ClassifyError(err, true); !got.Retryable || !strings.Contains(got.RecoveryHint, "schedule fields") {
		t.Fatalf("schedule error = %+v", got)
	}
}

func TestAddScheduledTaskTitleIsOneCleanLine(t *testing.T) {
	t.Parallel()

	runtime, store := emptyScheduleRuntime()
	_, err := runtime.addScheduledTask(context.Background(), taskCall(1, 5), taskArgs(t, map[string]any{
		"title": "  Daily\n\n digest\t\tof\u0000 news\u0007\r\n ",
	}))
	if err != nil {
		t.Fatalf("error = %v", err)
	}
	task := storedTasks(store)[0]
	if task.Title != "Daily digest of news" || task.Text != task.Title {
		t.Fatalf("title = %q, text = %q", task.Title, task.Text)
	}

	// Only control characters: nothing is left.
	_, err = runtime.addScheduledTask(context.Background(), taskCall(1, 5), taskArgs(t, map[string]any{"title": "\n\u0007\t"}))
	if toolErrorCode(t, err) != "invalid_arguments" {
		t.Fatalf("a title without visible text must be rejected: %v", err)
	}
}

func TestListChatScheduleReportsTasksAndCounters(t *testing.T) {
	t.Parallel()

	runtime, store := emptyScheduleRuntime()
	ran := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	store.items["task_1"] = reminders.Reminder{
		ID: "task_1", Scope: state.ConversationScope{ChatID: 1, TopicID: 4}, CreatorUserID: 7,
		Kind: reminders.KindTask, Title: "Digest", Text: "Digest", Prompt: "Summarize the news.",
		State: reminders.StatePaused, NextDueAt: ran.Add(24 * time.Hour),
		LastRunAt: ran, ConsecutiveFailures: 2,
		Counters:    reminders.Counters{Delivered: 3, Silent: 1, Failed: 2, SkippedAccess: 4, SkippedDisabled: 5},
		LastOutcome: reminders.OutcomeFailed, LastOutcomeAt: ran,
	}
	store.items["rem_1"] = reminders.Reminder{
		ID: "rem_1", Scope: state.ConversationScope{ChatID: 1}, CreatorUserID: 7, Text: "stand up",
		State: reminders.StateActive, NextDueAt: ran.Add(48 * time.Hour),
		Counters: reminders.Counters{Delivered: 6},
	}
	putTask(store, "task_failed", reminders.StateFailed)
	store.items["task_failed"] = withDue(store.items["task_failed"], ran.Add(72*time.Hour))

	listed, err := runtime.listChatSchedule(context.Background(), scheduleCall(1, 7), nil)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := listed.Data.(map[string]any)
	items, _ := data["reminders"].([]map[string]any)
	byID := map[string]map[string]any{}
	for _, item := range items {
		byID[item["id"].(string)] = item
	}
	if len(byID) != 3 {
		t.Fatalf("items = %#v", items)
	}

	task := byID["task_1"]
	if task["kind"] != "task" || task["title"] != "Digest" || task["prompt"] != "Summarize the news." || task["state"] != "paused" {
		t.Fatalf("task = %#v", task)
	}
	if _, hasText := task["text"]; hasText {
		t.Fatalf("a task is described by its title, not text: %#v", task)
	}
	if task["last_run_at"] != ran.Format(time.RFC3339) || task["last_outcome"] != "failed" || task["last_outcome_at"] != ran.Format(time.RFC3339) || task["consecutive_failures"] != 2 {
		t.Fatalf("task run fields = %#v", task)
	}
	wantCounters := map[string]int{"delivered": 3, "silent": 1, "failed": 2, "skipped_access": 4, "skipped_disabled": 5}
	if !reflect.DeepEqual(task["counters"], wantCounters) {
		t.Fatalf("counters = %#v, want %v", task["counters"], wantCounters)
	}
	if task["topic_id"] != 4 || task["can_manage"] != true {
		t.Fatalf("task = %#v", task)
	}

	reminder := byID["rem_1"]
	if reminder["kind"] != "reminder" || reminder["text"] != "stand up" || reminder["state"] != "active" {
		t.Fatalf("reminder = %#v", reminder)
	}
	if _, has := reminder["prompt"]; has {
		t.Fatalf("a reminder has no prompt: %#v", reminder)
	}
	if _, has := reminder["last_run_at"]; has {
		t.Fatalf("a never-run item has no last_run_at: %#v", reminder)
	}
	if got, _ := reminder["counters"].(map[string]int); got["delivered"] != 6 {
		t.Fatalf("reminder counters = %#v", reminder["counters"])
	}

	if byID["task_failed"]["state"] != "failed" {
		t.Fatalf("failed task = %#v", byID["task_failed"])
	}
}

func withDue(item reminders.Reminder, due time.Time) reminders.Reminder {
	item.NextDueAt = due

	return item
}

func TestListChatScheduleShortensLongPromptsToFitTheBudget(t *testing.T) {
	t.Parallel()

	runtime, store := emptyScheduleRuntime()
	for i, id := range []string{"task_a", "task_b", "task_c", "task_d", "task_e"} {
		store.items[id] = reminders.Reminder{
			ID: id, Scope: state.ConversationScope{ChatID: 1}, CreatorUserID: 7, Kind: reminders.KindTask,
			Title: id, Text: id, Prompt: strings.Repeat("p", reminders.MaxTaskPromptRunes), State: reminders.StateActive,
			NextDueAt: time.Date(2026, 12, 12, i, 0, 0, 0, time.UTC),
		}
	}
	listed, err := runtime.listChatSchedule(context.Background(), scheduleCall(1, 7), nil)
	if err != nil {
		t.Fatal(err)
	}

	text := marshalResult(listed, scheduleListResultCharBudget)
	var decoded struct {
		Data struct {
			Reminders []struct {
				ID     string `json:"id"`
				Prompt string `json:"prompt"`
			} `json:"reminders"`
		} `json:"data"`
		Error *ToolError `json:"error"`
	}
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("result is not JSON: %v", err)
	}
	if decoded.Error != nil || len(decoded.Data.Reminders) != 5 {
		t.Fatalf("all five tasks must survive the budget by shortening prompts, got %d (error %v)", len(decoded.Data.Reminders), decoded.Error)
	}
}

func TestRemoveScheduleItemRemovesTasksInEveryLiveState(t *testing.T) {
	t.Parallel()

	for _, taskState := range []reminders.State{reminders.StateActive, reminders.StatePaused, reminders.StateFailed} {
		runtime, store := emptyScheduleRuntime()
		putTask(store, "task_1", taskState)

		result, err := runtime.removeScheduleItem(context.Background(), scheduleCall(1, 7), json.RawMessage(`{"reminder_id":"task_1"}`))
		if err != nil {
			t.Fatalf("state %s: error = %v", taskState, err)
		}
		if store.items["task_1"].State != reminders.StateDone {
			t.Fatalf("state %s: stored state = %q, want done", taskState, store.items["task_1"].State)
		}
		data, _ := result.Data.(map[string]any)
		if data["kind"] != "task" || result.Summary != "Scheduled task removed" {
			t.Fatalf("state %s: result = %+v", taskState, result)
		}
		if _, leaked := data["prompt"]; leaked {
			t.Fatalf("result echoes the prompt: %#v", data)
		}
	}
}

func TestRemoveFailedOneShotTaskByCreatorAndAdminOnly(t *testing.T) {
	t.Parallel()

	args := json.RawMessage(`{"reminder_id":"task_1"}`)
	for requester, wantErr := range map[int64]error{7: nil, scheduleAdminID: nil, 8: reminders.ErrReminderForbidden} {
		runtime, store := emptyScheduleRuntime()
		putTask(store, "task_1", reminders.StateFailed)
		_, err := runtime.removeScheduleItem(context.Background(), scheduleCall(1, requester), args)
		if !errors.Is(err, wantErr) {
			t.Fatalf("requester %d: error = %v, want %v", requester, err, wantErr)
		}
		removed := store.items["task_1"].State == reminders.StateDone
		if removed != (wantErr == nil) {
			t.Fatalf("requester %d: removed = %v", requester, removed)
		}
	}

	// A task of another chat is not found.
	runtime, store := emptyScheduleRuntime()
	putTask(store, "task_1", reminders.StateFailed)
	if _, err := runtime.removeScheduleItem(context.Background(), scheduleCall(2, scheduleAdminID), args); !errors.Is(err, reminders.ErrReminderNotFound) {
		t.Fatalf("other chat: error = %v, want ErrReminderNotFound", err)
	}
	// A removed one is gone for good.
	if _, err := runtime.removeScheduleItem(context.Background(), scheduleCall(1, 7), args); err != nil {
		t.Fatalf("removal error = %v", err)
	}
	if _, err := runtime.removeScheduleItem(context.Background(), scheduleCall(1, 7), args); !errors.Is(err, reminders.ErrReminderNotFound) {
		t.Fatalf("second removal: error = %v, want ErrReminderNotFound", err)
	}
}

func TestRemoveScheduleItemStillRefusedOnProactiveTurnForTasks(t *testing.T) {
	t.Parallel()

	for _, requester := range []int64{7, scheduleAdminID} {
		runtime, store := emptyScheduleRuntime()
		putTask(store, "task_1", reminders.StateFailed)
		call := scheduleCall(1, requester)
		call.run = &runState{proactive: true}

		_, err := runtime.removeScheduleItem(context.Background(), call, json.RawMessage(`{"reminder_id":"task_1"}`))
		var toolErr *ToolError
		if !errors.As(err, &toolErr) || toolErr.Code != "explicit_request_required" {
			t.Fatalf("requester %d: error = %v, want explicit_request_required", requester, err)
		}
		if store.items["task_1"].State != reminders.StateFailed {
			t.Fatalf("requester %d: the task was removed on a proactive turn", requester)
		}
	}
}
