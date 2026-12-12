package sqlite

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/state"
)

func addTask(t *testing.T, store *Store, id string, taskState reminders.State, due time.Time) {
	t.Helper()

	task := reminders.Reminder{
		ID: id, Scope: state.ConversationScope{ChatID: -100, TopicID: 9}, Kind: reminders.KindTask, CreatorUserID: 7,
		Text: "Morning digest", Title: "Morning digest", Prompt: "Search the news and summarize it.",
		Schedule:  reminders.Schedule{Type: reminders.ScheduleTypeIntervalDays, IntervalValue: 1},
		NextDueAt: due, State: taskState, CreatedAt: due, UpdatedAt: due,
	}
	if err := store.CreateReminder(context.Background(), task); err != nil {
		t.Fatalf("create task %s: %v", id, err)
	}
}

func TestStoreRoundTripsTaskFieldsAndDefaultsToReminder(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	addTask(t, store, "task_a", reminders.StateActive, due)
	addReminderIn(t, store, "rem_a", -100, due)

	task, ok, err := store.GetReminder(ctx, "task_a")
	if err != nil || !ok {
		t.Fatalf("get task: %v %v", ok, err)
	}
	if task.Kind != reminders.KindTask || task.Title != "Morning digest" || task.Prompt != "Search the news and summarize it." ||
		task.Text != "Morning digest" || task.Scope.TopicID != 9 {
		t.Fatalf("task = %+v", task)
	}
	if !task.LastRunAt.IsZero() || !task.LastOutcomeAt.IsZero() || task.LastOutcome != "" || task.Counters != (reminders.Counters{}) || task.ConsecutiveFailures != 0 {
		t.Fatalf("a new task must have no statistics: %+v", task)
	}

	// A reminder built without a kind is stored as a reminder.
	reminder, _, _ := store.GetReminder(ctx, "rem_a")
	if reminder.Kind != reminders.KindReminder || reminder.Title != "" || reminder.Prompt != "" {
		t.Fatalf("reminder = %+v", reminder)
	}

	if err := store.CreateReminder(ctx, reminders.Reminder{ID: "bad", Kind: "bogus", State: reminders.StateActive}); err == nil {
		t.Fatal("an unknown kind must be rejected")
	}
}

// A downgrade-style read (an older binary selects is_active = 1) must never
// return a task, whatever the state transitions did to it.
func TestStoreNeverMirrorsATaskIntoIsActive(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	addReminderIn(t, store, "rem_a", -100, due)
	addTask(t, store, "task_a", reminders.StateActive, due)
	addTask(t, store, "task_b", reminders.StatePaused, due)

	assertLegacy := func(step string, want ...string) {
		t.Helper()
		if ids := legacyActiveIDs(t, store); !slices.Equal(ids, want) {
			t.Fatalf("%s: is_active = 1 returned %v, want %v", step, ids, want)
		}
	}
	assertLegacy("create", "rem_a")

	if err := store.SetReminderState(ctx, "task_b", reminders.StateActive, due); err != nil {
		t.Fatalf("activate task: %v", err)
	}
	assertLegacy("set state active", "rem_a")

	next := due.Add(24 * time.Hour)
	if err := store.UpdateReminderDelivery(ctx, "task_a", due, next, reminders.StateActive); err != nil {
		t.Fatalf("deliver task: %v", err)
	}
	assertLegacy("delivery", "rem_a")

	// The reminder keeps its mirror through the same code paths.
	if err := store.UpdateReminderDelivery(ctx, "rem_a", due, next, reminders.StateActive); err != nil {
		t.Fatalf("deliver reminder: %v", err)
	}
	assertLegacy("reminder delivery", "rem_a")
}

func TestStoreHoldsFailedItemsLiveButNotRevivable(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	addTask(t, store, "task_failed", reminders.StateFailed, due)
	addTask(t, store, "task_done", reminders.StateActive, due.Add(time.Hour))
	if err := store.CancelReminder(ctx, "task_done"); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	live, err := store.ListReminders(ctx, reminders.ListFilter{})
	if err != nil || len(live) != 1 || live[0].ID != "task_failed" || live[0].State != reminders.StateFailed {
		t.Fatalf("default list = %+v, %v; want only the failed task", live, err)
	}

	// A failed item can be retried (moved back to active) but a removed one
	// never comes back.
	if err := store.SetReminderState(ctx, "task_failed", reminders.StateActive, due); err != nil {
		t.Fatalf("retry failed task: %v", err)
	}
	if err := store.SetReminderState(ctx, "task_done", reminders.StateActive, due); !errors.Is(err, reminders.ErrReminderNotFound) {
		t.Fatalf("reviving a done task: error %v, want ErrReminderNotFound", err)
	}
	if err := store.SetReminderState(ctx, "task_failed", reminders.StateFailed, due); err != nil {
		t.Fatalf("fail the task again: %v", err)
	}
	if got, _, _ := store.GetReminder(ctx, "task_failed"); got.State != reminders.StateFailed {
		t.Fatalf("state = %q, want failed", got.State)
	}
}

func TestStoreRecordReminderOutcomeCountsAtomically(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	addTask(t, store, "task_a", reminders.StateActive, due)

	at := func(minutes int) time.Time { return due.Add(time.Duration(minutes) * time.Minute) }
	steps := []struct {
		outcome      reminders.Outcome
		at           time.Time
		wantFailures int
		wantRunAt    time.Time
	}{
		{reminders.OutcomeFailed, at(1), 1, at(1)},
		{reminders.OutcomeFailed, at(2), 2, at(2)},
		{reminders.OutcomeSkippedAccess, at(3), 2, at(2)},   // a skip keeps the streak and the run time
		{reminders.OutcomeSkippedDisabled, at(4), 2, at(2)}, // likewise
		{reminders.OutcomeDelivered, at(5), 0, at(5)},       // success resets the streak
		{reminders.OutcomeFailed, at(6), 1, at(6)},
		{reminders.OutcomeSilent, at(7), 0, at(7)}, // a silent run is a success too
	}
	for _, step := range steps {
		returned, err := store.RecordReminderOutcome(ctx, "task_a", step.outcome, step.at)
		if err != nil {
			t.Fatalf("record %s: %v", step.outcome, err)
		}
		got, _, _ := store.GetReminder(ctx, "task_a")
		if !reflect.DeepEqual(returned, got) {
			t.Fatalf("after %s: returned row %+v differs from the stored one %+v", step.outcome, returned, got)
		}
		if got.ConsecutiveFailures != step.wantFailures || !got.LastRunAt.Equal(step.wantRunAt) ||
			got.LastOutcome != step.outcome || !got.LastOutcomeAt.Equal(step.at) {
			t.Fatalf("after %s: %+v", step.outcome, got)
		}
	}

	got, _, _ := store.GetReminder(ctx, "task_a")
	want := reminders.Counters{Delivered: 1, Silent: 1, Failed: 3, SkippedAccess: 1, SkippedDisabled: 1}
	if got.Counters != want {
		t.Fatalf("counters = %+v, want %+v", got.Counters, want)
	}
	if got.State != reminders.StateActive || !got.NextDueAt.Equal(due) {
		t.Fatalf("recording an outcome must not touch state or schedule: %+v", got)
	}

	if _, err := store.RecordReminderOutcome(ctx, "missing", reminders.OutcomeDelivered, due); !errors.Is(err, reminders.ErrReminderNotFound) {
		t.Fatalf("unknown id: error %v, want ErrReminderNotFound", err)
	}
	if _, err := store.RecordReminderOutcome(ctx, "task_a", "bogus", due); err == nil {
		t.Fatal("an unknown outcome must be rejected")
	}
	before, _, _ := store.GetReminder(ctx, "task_a")
	if _, err := store.RecordReminderOutcome(ctx, "task_a", reminders.OutcomeDelivered, time.Time{}); err == nil {
		t.Fatal("a zero time must be rejected")
	}
	if after, _, _ := store.GetReminder(ctx, "task_a"); !reflect.DeepEqual(before, after) {
		t.Fatalf("a refused outcome changed the row: %+v -> %+v", before, after)
	}
}

func TestStoreCountsOutcomesOfRemindersToo(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	addReminderIn(t, store, "rem_a", -100, due)

	if _, err := store.RecordReminderOutcome(ctx, "rem_a", reminders.OutcomeDelivered, due); err != nil {
		t.Fatalf("record: %v", err)
	}
	got, _, _ := store.GetReminder(ctx, "rem_a")
	if got.Kind != reminders.KindReminder || got.Counters.Delivered != 1 || got.LastOutcome != reminders.OutcomeDelivered {
		t.Fatalf("reminder = %+v", got)
	}
}

// The scheduled task settings go through the same store paths as the other
// settings: the global switch, the chat override that can be cleared, and the
// three runtime values.
func TestStoreScheduledTaskSettings(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	global, err := store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatalf("get global: %v", err)
	}
	runtime := global.RuntimeOrDefault()
	if global.ScheduledTasksEnabled || runtime.ScheduledTasksMaxPerChat != 5 || runtime.ScheduledTasksPauseAfterFailures != 3 || runtime.ScheduledTaskTimeout != 0 {
		t.Fatalf("defaults: enabled %v, runtime %+v", global.ScheduledTasksEnabled, runtime)
	}

	for field, value := range map[string]string{
		"scheduled_tasks_enabled":              "true",
		"scheduled_tasks_max_per_chat":         "12",
		"scheduled_tasks_pause_after_failures": "0",
		"scheduled_task_timeout":               "5m",
	} {
		if err := store.SetGlobalField(ctx, field, value, 1); err != nil {
			t.Fatalf("set %s: %v", field, err)
		}
	}
	global, _ = store.GetGlobalSettings(ctx)
	runtime = global.RuntimeOrDefault()
	if !global.ScheduledTasksEnabled || runtime.ScheduledTasksMaxPerChat != 12 || runtime.ScheduledTasksPauseAfterFailures != 0 || runtime.ScheduledTaskTimeout != 5*time.Minute {
		t.Fatalf("stored: enabled %v, runtime %+v", global.ScheduledTasksEnabled, runtime)
	}
	for _, invalid := range [][2]string{
		{"scheduled_tasks_max_per_chat", "0"}, {"scheduled_tasks_max_per_chat", "51"},
		{"scheduled_tasks_pause_after_failures", "101"}, {"scheduled_task_timeout", "31m"},
	} {
		if err := store.SetGlobalField(ctx, invalid[0], invalid[1], 1); err == nil {
			t.Fatalf("%s accepted %q", invalid[0], invalid[1])
		}
	}

	const chatID = int64(-100500)
	if err := store.SetChatField(ctx, chatID, "scheduled_tasks_enabled", "false", 1); err != nil {
		t.Fatalf("set chat override: %v", err)
	}
	chat, found, err := store.GetChatSettings(ctx, chatID)
	if err != nil || !found || chat.ScheduledTasksEnabled == nil || *chat.ScheduledTasksEnabled {
		t.Fatalf("chat override = %+v, %v, %v", chat.ScheduledTasksEnabled, found, err)
	}
	if err := store.ClearChatField(ctx, chatID, "scheduled_tasks_enabled", 1); err != nil {
		t.Fatalf("clear chat override: %v", err)
	}
	chat, _, _ = store.GetChatSettings(ctx, chatID)
	if chat.ScheduledTasksEnabled != nil {
		t.Fatalf("a cleared override must inherit, got %v", *chat.ScheduledTasksEnabled)
	}

	// The reset that keeps the instructions clears the override as well.
	if err := store.SetChatField(ctx, chatID, "scheduled_tasks_enabled", "true", 1); err != nil {
		t.Fatalf("set chat override: %v", err)
	}
	if err := store.ClearChatField(ctx, chatID, adminconfig.ClearAllExceptInstructions, 1); err != nil {
		t.Fatalf("reset chat: %v", err)
	}
	chat, _, _ = store.GetChatSettings(ctx, chatID)
	if chat.ScheduledTasksEnabled != nil {
		t.Fatal("resetting the chat settings must clear the scheduled tasks override")
	}
}

func TestStoreReopensOnlyFinishedOneShotTasks(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)

	addOneShot := func(id string, taskState reminders.State) {
		t.Helper()
		addTask(t, store, id, reminders.StateActive, due)
		task, _, _ := store.GetReminder(ctx, id)
		task.Schedule = reminders.Schedule{Type: reminders.ScheduleTypeOneShot}
		if err := store.UpdateReminder(ctx, task); err != nil {
			t.Fatalf("make %s a one-shot: %v", id, err)
		}
		if taskState == reminders.StateDone {
			if err := store.CancelReminder(ctx, id); err != nil {
				t.Fatalf("finish %s: %v", id, err)
			}
		} else if err := store.SetReminderState(ctx, id, taskState, due); err != nil {
			t.Fatalf("set %s %s: %v", id, taskState, err)
		}
	}
	addOneShot("once_failed", reminders.StateDone)
	addOneShot("once_active", reminders.StateDone)
	addOneShot("once_live", reminders.StateActive)
	addTask(t, store, "recurring_done", reminders.StateActive, due)
	if err := store.CancelReminder(ctx, "recurring_done"); err != nil {
		t.Fatalf("finish recurring: %v", err)
	}
	addReminderIn(t, store, "rem_done", -100, due)
	if err := store.CancelReminder(ctx, "rem_done"); err != nil {
		t.Fatalf("finish reminder: %v", err)
	}

	reopened, err := store.ReopenOneShotTask(ctx, "once_failed", reminders.StateFailed)
	if err != nil || reopened.State != reminders.StateFailed || !reopened.NextDueAt.Equal(due) || reopened.Prompt == "" {
		t.Fatalf("reopen as failed = %+v, %v", reopened, err)
	}
	reopened, err = store.ReopenOneShotTask(ctx, "once_active", reminders.StateActive)
	if err != nil || reopened.State != reminders.StateActive {
		t.Fatalf("reopen as active = %+v, %v", reopened, err)
	}

	// Both are live again, and neither is mirrored into is_active (a task never is).
	live, err := store.ListReminders(ctx, reminders.ListFilter{States: []reminders.State{reminders.StateActive, reminders.StateFailed}})
	if err != nil || len(live) != 3 {
		t.Fatalf("live = %d items, %v; want the three one-shot tasks", len(live), err)
	}
	if ids := legacyActiveIDs(t, store); len(ids) != 0 {
		t.Fatalf("is_active = 1 returned %v after reopening tasks, want none", ids)
	}

	refused := []struct {
		name  string
		id    string
		state reminders.State
		want  error
	}{
		{"live one-shot", "once_live", reminders.StateFailed, reminders.ErrNotReopenable},
		{"already reopened", "once_failed", reminders.StateActive, reminders.ErrNotReopenable},
		{"recurring task", "recurring_done", reminders.StateActive, reminders.ErrNotReopenable},
		{"reminder", "rem_done", reminders.StateActive, reminders.ErrNotReopenable},
		{"unknown id", "missing", reminders.StateActive, reminders.ErrReminderNotFound},
	}
	for _, tc := range refused {
		if _, err := store.ReopenOneShotTask(ctx, tc.id, tc.state); !errors.Is(err, tc.want) {
			t.Fatalf("%s: error %v, want %v", tc.name, err, tc.want)
		}
	}
	for _, bad := range []reminders.State{reminders.StatePaused, reminders.StateDone, ""} {
		if _, err := store.ReopenOneShotTask(ctx, "once_active", bad); err == nil {
			t.Fatalf("reopening into %q must be refused", bad)
		}
	}
	if got, _, _ := store.GetReminder(ctx, "recurring_done"); got.State != reminders.StateDone {
		t.Fatalf("a refused reopen changed the recurring task: %+v", got)
	}
}

func TestStoreMarksOnlyFailurePausesAndClearsTheMarkOnAnyOtherChange(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	addTask(t, store, "task_a", reminders.StateActive, due)

	read := func() reminders.Reminder {
		t.Helper()
		got, ok, err := store.GetReminder(ctx, "task_a")
		if err != nil || !ok {
			t.Fatalf("get task: %v %v", ok, err)
		}

		return got
	}
	if read().PausedByFailures {
		t.Fatal("a new task is marked as paused by failures")
	}

	next := due.Add(24 * time.Hour)
	if err := store.PauseTaskForFailures(ctx, "task_a", next); err != nil {
		t.Fatalf("PauseTaskForFailures() = %v", err)
	}
	if got := read(); got.State != reminders.StatePaused || !got.PausedByFailures || !got.NextDueAt.Equal(next) {
		t.Fatalf("after the failure pause: %+v", got)
	}
	if ids := legacyActiveIDs(t, store); len(ids) != 0 {
		t.Fatalf("is_active = 1 returned %v for a paused task", ids)
	}

	// An admin's pause (SetReminderState) is not a failure pause.
	if err := store.SetReminderState(ctx, "task_a", reminders.StatePaused, next); err != nil {
		t.Fatalf("SetReminderState(paused) = %v", err)
	}
	if got := read(); got.PausedByFailures {
		t.Fatalf("an admin pause kept the mark: %+v", got)
	}

	// Resuming clears it too, and a done task can never be paused or marked.
	if err := store.PauseTaskForFailures(ctx, "task_a", next); err != nil {
		t.Fatal(err)
	}
	if err := store.SetReminderState(ctx, "task_a", reminders.StateActive, next); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.PausedByFailures || got.State != reminders.StateActive {
		t.Fatalf("after the resume: %+v", got)
	}
	if err := store.CancelReminder(ctx, "task_a"); err != nil {
		t.Fatal(err)
	}
	if err := store.PauseTaskForFailures(ctx, "task_a", next); !errors.Is(err, reminders.ErrReminderNotFound) {
		t.Fatalf("PauseTaskForFailures() on a done task = %v, want ErrReminderNotFound", err)
	}

	// The mark round-trips through CreateReminder.
	marked := reminders.Reminder{
		ID: "task_b", Scope: state.ConversationScope{ChatID: -100}, Kind: reminders.KindTask, CreatorUserID: 7,
		Text: "t", Title: "t", Prompt: "p", Schedule: reminders.Schedule{Type: reminders.ScheduleTypeIntervalDays, IntervalValue: 1},
		NextDueAt: due, State: reminders.StatePaused, PausedByFailures: true, CreatedAt: due, UpdatedAt: due,
	}
	if err := store.CreateReminder(ctx, marked); err != nil {
		t.Fatalf("create: %v", err)
	}
	if got, _, _ := store.GetReminder(ctx, "task_b"); !got.PausedByFailures {
		t.Fatalf("the mark did not round-trip: %+v", got)
	}
}

func TestStoreReopeningAOneShotClearsTheFailurePauseMark(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	addTask(t, store, "task_once", reminders.StateActive, due)
	task, _, _ := store.GetReminder(ctx, "task_once")
	task.Schedule = reminders.Schedule{Type: reminders.ScheduleTypeOneShot}
	if err := store.UpdateReminder(ctx, task); err != nil {
		t.Fatal(err)
	}
	if err := store.PauseTaskForFailures(ctx, "task_once", due); err != nil {
		t.Fatal(err)
	}
	if err := store.CancelReminder(ctx, "task_once"); err != nil {
		t.Fatal(err)
	}

	reopened, err := store.ReopenOneShotTask(ctx, "task_once", reminders.StateFailed)
	if err != nil || reopened.PausedByFailures {
		t.Fatalf("reopened = %+v, %v; want no mark", reopened, err)
	}
}

// An edit that brings a failed one-shot task back to active writes the state,
// and the is_active mirror stays 0 for a task (an older binary never sees it).
func TestStoreUpdateReminderCanReactivateAFailedTask(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	addTask(t, store, "task_failed", reminders.StateFailed, due)

	task, _, err := store.GetReminder(ctx, "task_failed")
	if err != nil {
		t.Fatal(err)
	}
	task.State = reminders.StateActive
	task.NextDueAt = due.Add(48 * time.Hour)
	task.UpdatedAt = due.Add(time.Hour)
	if err := store.UpdateReminder(ctx, task); err != nil {
		t.Fatalf("UpdateReminder() = %v", err)
	}

	got, _, err := store.GetReminder(ctx, "task_failed")
	if err != nil || got.State != reminders.StateActive || !got.NextDueAt.Equal(task.NextDueAt) {
		t.Fatalf("stored = %+v, %v; want active at the new time", got, err)
	}
	if ids := legacyActiveIDs(t, store); len(ids) != 0 {
		t.Fatalf("is_active = 1 returned %v for a task", ids)
	}
}
