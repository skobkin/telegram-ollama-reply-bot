package tooluse

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/state"
)

const scheduleAdminID = int64(99)

type scheduleStoreStub struct {
	items map[string]reminders.Reminder
}

func (s *scheduleStoreStub) CreateReminder(_ context.Context, reminder reminders.Reminder) error {
	s.items[reminder.ID] = reminder

	return nil
}

func (s *scheduleStoreStub) ListReminders(_ context.Context, filter reminders.ListFilter) ([]reminders.Reminder, error) {
	result := make([]reminders.Reminder, 0, len(s.items))
	states := filter.StatesOrLive()
	for _, reminder := range s.items {
		if slices.Contains(states, reminder.State) && (filter.ChatID == 0 || reminder.Scope.ChatID == filter.ChatID) {
			result = append(result, reminder)
		}
	}

	return result, nil
}

func (s *scheduleStoreStub) GetReminder(_ context.Context, id string) (reminders.Reminder, bool, error) {
	reminder, ok := s.items[id]

	return reminder, ok, nil
}

func (s *scheduleStoreStub) UpdateReminderDelivery(context.Context, string, time.Time, time.Time, reminders.State) error {
	return nil
}

func (s *scheduleStoreStub) CancelReminder(_ context.Context, id string) error {
	reminder := s.items[id]
	reminder.State = reminders.StateDone
	s.items[id] = reminder

	return nil
}

func (s *scheduleStoreStub) UpdateReminder(_ context.Context, reminder reminders.Reminder) error {
	stored, ok := s.items[reminder.ID]
	if !ok || !stored.State.Live() {
		return reminders.ErrReminderNotFound
	}
	stored.Text = reminder.Text
	stored.Schedule = reminder.Schedule
	stored.NextDueAt = reminder.NextDueAt
	stored.UpdatedAt = reminder.UpdatedAt
	s.items[reminder.ID] = stored

	return nil
}

func (s *scheduleStoreStub) SetReminderState(_ context.Context, id string, state reminders.State, nextDueAt time.Time) error {
	reminder, ok := s.items[id]
	if !ok || !reminder.State.Live() {
		return reminders.ErrReminderNotFound
	}
	reminder.State = state
	reminder.NextDueAt = nextDueAt
	s.items[id] = reminder

	return nil
}

func (s *scheduleStoreStub) UpdateReminderLastDelivered(context.Context, string, time.Time) error {
	return nil
}

func (s *scheduleStoreStub) RecordReminderOutcome(context.Context, string, reminders.Outcome, time.Time) (reminders.Reminder, error) {
	return reminders.Reminder{}, nil
}

func (s *scheduleStoreStub) PauseTaskForFailures(context.Context, string, time.Time) error {
	return nil
}

func (s *scheduleStoreStub) ReopenOneShotTask(context.Context, string, reminders.State) (reminders.Reminder, error) {
	return reminders.Reminder{}, reminders.ErrNotReopenable
}

// scheduleRuntime holds one active reminder of user 7 in chat 1.
func scheduleRuntime() (*Runtime, *scheduleStoreStub) {
	store := &scheduleStoreStub{items: map[string]reminders.Reminder{
		"rem_1": {ID: "rem_1", Scope: state.ConversationScope{ChatID: 1}, CreatorUserID: 7, State: reminders.StateActive},
	}}
	service := reminders.NewService(store, nil, []int64{scheduleAdminID}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	return &Runtime{reminders: service}, store
}

func scheduleCall(chatID, fromID int64) CallContext {
	return CallContext{
		Scope:     state.ConversationScope{ChatID: chatID},
		Requester: state.Message{FromID: fromID},
	}
}

var removeRem1 = json.RawMessage(`{"reminder_id":"rem_1"}`)

func TestRemoveScheduleItemRefusedOnProactiveTurn(t *testing.T) {
	t.Parallel()

	for _, requester := range []int64{7, scheduleAdminID} {
		runtime, store := scheduleRuntime()
		call := scheduleCall(1, requester)
		call.run = &runState{proactive: true}

		_, err := runtime.removeScheduleItem(context.Background(), call, removeRem1)
		var toolErr *ToolError
		if !errors.As(err, &toolErr) || toolErr.Code != "explicit_request_required" {
			t.Fatalf("requester %d: error = %v, want explicit_request_required", requester, err)
		}
		if store.items["rem_1"].State != reminders.StateActive {
			t.Fatalf("requester %d: reminder was cancelled on a proactive turn", requester)
		}
	}
}

func TestRemoveScheduleItemUsesRequestChat(t *testing.T) {
	t.Parallel()

	runtime, store := scheduleRuntime()
	_, err := runtime.removeScheduleItem(context.Background(), scheduleCall(2, scheduleAdminID), removeRem1)
	if !errors.Is(err, reminders.ErrReminderNotFound) {
		t.Fatalf("error = %v, want ErrReminderNotFound", err)
	}
	if store.items["rem_1"].State != reminders.StateActive {
		t.Fatal("reminder of another chat was cancelled")
	}

	if _, err := runtime.removeScheduleItem(context.Background(), scheduleCall(1, 7), removeRem1); err != nil {
		t.Fatalf("creator removal error = %v", err)
	}
	if store.items["rem_1"].State == reminders.StateActive {
		t.Fatal("expected the reminder to be cancelled")
	}
}

func TestScheduleToolsIgnoreSharedSenderIdentity(t *testing.T) {
	t.Parallel()

	runtime, store := scheduleRuntime()
	call := scheduleCall(1, 7)
	call.Requester.SharedSender = true

	if _, err := runtime.removeScheduleItem(context.Background(), call, removeRem1); !errors.Is(err, reminders.ErrReminderForbidden) {
		t.Fatalf("remove error = %v, want ErrReminderForbidden", err)
	}

	add := json.RawMessage(`{"text":"x","schedule_type":"one_shot","run_at":"` + time.Now().Add(time.Hour).Format(time.RFC3339) + `"}`)
	_, err := runtime.addScheduleItem(context.Background(), call, add)
	if !errors.Is(err, reminders.ErrReminderNoIdentity) {
		t.Fatalf("add error = %v, want ErrReminderNoIdentity", err)
	}
	if got := ClassifyError(err, true).Code; got != "reminder_forbidden" {
		t.Fatalf("add error code = %q, want reminder_forbidden", got)
	}
	if len(store.items) != 1 {
		t.Fatalf("stored %d reminders, want 1", len(store.items))
	}

	listed, err := runtime.listChatSchedule(context.Background(), call, nil)
	if err != nil {
		t.Fatalf("list error = %v", err)
	}
	if canManage := scheduleCanManage(t, listed); canManage {
		t.Fatal("a shared sender must not manage reminders")
	}
}

func TestListChatScheduleCanManage(t *testing.T) {
	t.Parallel()

	runtime, _ := scheduleRuntime()
	for requester, want := range map[int64]bool{7: true, scheduleAdminID: true, 8: false} {
		listed, err := runtime.listChatSchedule(context.Background(), scheduleCall(1, requester), nil)
		if err != nil {
			t.Fatalf("list error = %v", err)
		}
		if got := scheduleCanManage(t, listed); got != want {
			t.Fatalf("requester %d: can_manage = %v, want %v", requester, got, want)
		}
	}
}

func scheduleCanManage(t *testing.T, result toolResult) bool {
	t.Helper()

	data, ok := result.Data.(map[string]any)
	if !ok {
		t.Fatalf("unexpected data %#v", result.Data)
	}
	items, ok := data["reminders"].([]map[string]any)
	if !ok || len(items) != 1 {
		t.Fatalf("unexpected reminders %#v", data["reminders"])
	}

	return items[0]["can_manage"] == true
}
