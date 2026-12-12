package tooluse

import (
	"context"
	"testing"

	"telegram-ollama-reply-bot/internal/reminders"
)

// pausedScheduleRuntime is scheduleRuntime with its one reminder paused by an
// admin.
func pausedScheduleRuntime() (*Runtime, *scheduleStoreStub) {
	runtime, store := scheduleRuntime()
	paused := store.items["rem_1"]
	paused.State = reminders.StatePaused
	store.items["rem_1"] = paused

	return runtime, store
}

func TestListChatScheduleReportsTheStateOfPausedItems(t *testing.T) {
	t.Parallel()

	for state, runtimeFor := range map[reminders.State]func() (*Runtime, *scheduleStoreStub){
		reminders.StateActive: scheduleRuntime,
		reminders.StatePaused: pausedScheduleRuntime,
	} {
		runtime, _ := runtimeFor()
		listed, err := runtime.listChatSchedule(context.Background(), scheduleCall(1, 7), nil)
		if err != nil {
			t.Fatalf("list error = %v", err)
		}
		data, _ := listed.Data.(map[string]any)
		items, _ := data["reminders"].([]map[string]any)
		if len(items) != 1 || items[0]["state"] != string(state) {
			t.Fatalf("state %s: reminders = %#v", state, data["reminders"])
		}
	}
}

func TestRemoveAndUpdateScheduleItemWorkOnAPausedItem(t *testing.T) {
	t.Parallel()

	runtime, store := pausedScheduleRuntime()
	result, err := runtime.updateScheduleItem(context.Background(), scheduleCall(1, 7), updateArgs(t, map[string]any{"text": "reworded"}))
	if err != nil {
		t.Fatalf("update error = %v", err)
	}
	if data, _ := result.Data.(map[string]any); data["state"] != "paused" {
		t.Fatalf("update result = %#v, want the item to stay paused", result.Data)
	}
	if got := store.items["rem_1"]; got.State != reminders.StatePaused || got.Text != "reworded" {
		t.Fatalf("stored = %+v", got)
	}

	if _, err := runtime.removeScheduleItem(context.Background(), scheduleCall(1, 7), removeRem1); err != nil {
		t.Fatalf("remove error = %v", err)
	}
	if store.items["rem_1"].State != reminders.StateDone {
		t.Fatalf("state = %q, want done", store.items["rem_1"].State)
	}
}
