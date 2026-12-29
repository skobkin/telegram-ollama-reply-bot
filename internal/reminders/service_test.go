package reminders

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"

	t "github.com/mymmrac/telego"
)

type storeStub struct {
	items map[string]Reminder

	// getErr, deliveryErr and lastDeliveredErr make GetReminder,
	// UpdateReminderDelivery and UpdateReminderLastDelivered fail.
	getErr, deliveryErr, lastDeliveredErr error
	// recordErr and reopenErr make RecordReminderOutcome and ReopenOneShotTask fail.
	recordErr, reopenErr error
	// setStateCalls and cancelCalls count the writes of the admin actions.
	setStateCalls, cancelCalls, reopenCalls int
}

func newStoreStub() *storeStub {
	return &storeStub{items: map[string]Reminder{}}
}

func (s *storeStub) CreateReminder(_ context.Context, reminder Reminder) error {
	s.items[reminder.ID] = reminder

	return nil
}

func (s *storeStub) ListReminders(_ context.Context, filter ListFilter) ([]Reminder, error) {
	result := make([]Reminder, 0)
	for _, reminder := range s.items {
		if filter.ChatID != 0 && reminder.Scope.ChatID != filter.ChatID {
			continue
		}
		if slices.Contains(filter.StatesOrLive(), reminder.State) {
			result = append(result, reminder)
		}
	}

	return result, nil
}

func (s *storeStub) GetReminder(_ context.Context, reminderID string) (Reminder, bool, error) {
	if s.getErr != nil {
		return Reminder{}, false, s.getErr
	}
	reminder, ok := s.items[reminderID]

	return reminder, ok, nil
}

func (s *storeStub) UpdateReminderDelivery(_ context.Context, reminderID string, deliveredAt time.Time, nextDueAt time.Time, state State) error {
	if s.deliveryErr != nil {
		return s.deliveryErr
	}
	reminder := s.items[reminderID]
	reminder.LastDeliveredAt = deliveredAt
	reminder.NextDueAt = nextDueAt
	reminder.State = state
	reminder.UpdatedAt = deliveredAt
	s.items[reminderID] = reminder

	return nil
}

func (s *storeStub) CancelReminder(_ context.Context, reminderID string) error {
	s.cancelCalls++
	reminder := s.items[reminderID]
	reminder.State = StateDone
	s.items[reminderID] = reminder

	return nil
}

func (s *storeStub) SetReminderState(_ context.Context, reminderID string, state State, nextDueAt time.Time) error {
	reminder, ok := s.items[reminderID]
	if !ok || !reminder.State.Live() {
		return ErrReminderNotFound
	}
	s.setStateCalls++
	reminder.State = state
	reminder.NextDueAt = nextDueAt
	reminder.PausedByFailures = false
	s.items[reminderID] = reminder

	return nil
}

func (s *storeStub) PauseTaskForFailures(_ context.Context, reminderID string, nextDueAt time.Time) error {
	reminder, ok := s.items[reminderID]
	if !ok || !reminder.State.Live() {
		return ErrReminderNotFound
	}
	reminder.State = StatePaused
	reminder.NextDueAt = nextDueAt
	reminder.PausedByFailures = true
	s.items[reminderID] = reminder

	return nil
}

func (s *storeStub) UpdateReminder(_ context.Context, reminder Reminder) error {
	stored, ok := s.items[reminder.ID]
	if !ok || !stored.State.Live() {
		return ErrReminderNotFound
	}
	stored.Text = reminder.Text
	stored.Schedule = reminder.Schedule
	stored.NextDueAt = reminder.NextDueAt
	stored.State = reminder.State
	stored.UpdatedAt = reminder.UpdatedAt
	s.items[reminder.ID] = stored

	return nil
}

func (s *storeStub) UpdateReminderLastDelivered(_ context.Context, reminderID string, deliveredAt time.Time) error {
	if s.lastDeliveredErr != nil {
		return s.lastDeliveredErr
	}
	reminder := s.items[reminderID]
	reminder.LastDeliveredAt = deliveredAt
	s.items[reminderID] = reminder

	return nil
}

func (s *storeStub) RecordReminderOutcome(_ context.Context, reminderID string, outcome Outcome, at time.Time) (Reminder, error) {
	if s.recordErr != nil {
		return Reminder{}, s.recordErr
	}
	reminder, ok := s.items[reminderID]
	if !ok {
		return Reminder{}, ErrReminderNotFound
	}
	if at.IsZero() {
		return Reminder{}, errors.New("zero outcome time")
	}
	reminder.LastOutcome, reminder.LastOutcomeAt = outcome, at
	if outcome.Ran() {
		reminder.LastRunAt = at
	}
	switch outcome {
	case OutcomeDelivered:
		reminder.Counters.Delivered++
		reminder.ConsecutiveFailures = 0
	case OutcomeSilent:
		reminder.Counters.Silent++
		reminder.ConsecutiveFailures = 0
	case OutcomeFailed:
		reminder.Counters.Failed++
		reminder.ConsecutiveFailures++
	case OutcomeSkippedAccess:
		reminder.Counters.SkippedAccess++
	case OutcomeSkippedDisabled:
		reminder.Counters.SkippedDisabled++
	}
	s.items[reminderID] = reminder

	return reminder, nil
}

func (s *storeStub) ReopenOneShotTask(_ context.Context, taskID string, state State) (Reminder, error) {
	if s.reopenErr != nil {
		return Reminder{}, s.reopenErr
	}
	task, ok := s.items[taskID]
	if !ok {
		return Reminder{}, ErrReminderNotFound
	}
	if (state != StateFailed && state != StateActive) || task.Kind != KindTask || task.Schedule.Type != ScheduleTypeOneShot || task.State != StateDone {
		return Reminder{}, ErrNotReopenable
	}
	s.reopenCalls++
	task.State = state
	task.PausedByFailures = false
	s.items[taskID] = task

	return task, nil
}

type senderStub struct {
	sent []*string
	last *t.SendMessageParams
}

func (s *senderStub) SendMessage(_ context.Context, params *t.SendMessageParams) (*t.Message, error) {
	text := params.Text
	s.sent = append(s.sent, &text)
	s.last = params

	return &t.Message{}, nil
}

func TestAddReminderComputesMonthlySchedule(t *testing.T) {
	store := newStoreStub()
	svc := NewService(store, &senderStub{}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.now = func() time.Time { return time.Date(2026, 4, 20, 10, 0, 0, 0, time.UTC) }

	reminder, err := svc.AddReminder(context.Background(), state.ConversationScope{ChatID: 1}, 7, CreateRequest{
		Text:         "pay rent",
		ScheduleType: "monthly",
		Timezone:     "Europe/Moscow",
		DayOfMonth:   20,
		TimeOfDay:    "19:00",
	})
	if err != nil {
		t.Fatalf("AddReminder() error = %v", err)
	}
	if reminder.State != StateActive {
		t.Fatal("expected reminder to be active")
	}
	if reminder.NextDueAt.IsZero() {
		t.Fatal("expected next due time")
	}
}

func TestRemoveReminderChecksOwnership(t *testing.T) {
	store := newStoreStub()
	reminder := Reminder{
		ID:            "rem_1",
		Scope:         state.ConversationScope{ChatID: 1},
		CreatorUserID: 7,
		Text:          "x",
		Schedule:      Schedule{Type: ScheduleTypeOneShot},
		NextDueAt:     time.Now().Add(time.Hour),
		State:         StateActive,
	}
	store.items[reminder.ID] = reminder

	svc := NewService(store, &senderStub{}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := svc.RemoveReminder(context.Background(), reminder.Scope, 8, reminder.ID); !errors.Is(err, ErrReminderForbidden) {
		t.Fatalf("RemoveReminder() error = %v, want ErrReminderForbidden", err)
	}
}

func TestRemoveReminderScopeAndIdentity(t *testing.T) {
	const adminID = int64(99)

	tests := []struct {
		name      string
		creator   int64
		chatID    int64
		topicID   int
		requester int64
		want      error
	}{
		{name: "creator in the same chat", creator: 7, chatID: 1, requester: 7},
		{name: "creator from another topic of the chat", creator: 7, chatID: 1, topicID: 5, requester: 7},
		{name: "admin in the same chat", creator: 7, chatID: 1, requester: adminID},
		{name: "creator from another chat", creator: 7, chatID: 2, requester: 7, want: ErrReminderNotFound},
		{name: "admin from another chat", creator: 7, chatID: 2, requester: adminID, want: ErrReminderNotFound},
		{name: "no personal identity", creator: 0, chatID: 1, requester: 0, want: ErrReminderForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := newStoreStub()
			store.items["rem_1"] = Reminder{ID: "rem_1", Scope: state.ConversationScope{ChatID: 1}, CreatorUserID: tc.creator, State: StateActive}
			svc := NewService(store, &senderStub{}, []int64{adminID}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

			_, err := svc.RemoveReminder(context.Background(), state.ConversationScope{ChatID: tc.chatID, TopicID: tc.topicID}, tc.requester, "rem_1")
			if !errors.Is(err, tc.want) {
				t.Fatalf("RemoveReminder() error = %v, want %v", err, tc.want)
			}
			if got := store.items["rem_1"].State == StateActive; got != (tc.want != nil) {
				t.Fatalf("reminder active = %v after error %v", got, err)
			}
		})
	}
}

func TestAddReminderRequiresPersonalIdentity(t *testing.T) {
	store := newStoreStub()
	svc := NewService(store, &senderStub{}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	_, err := svc.AddReminder(context.Background(), state.ConversationScope{ChatID: 1}, 0, CreateRequest{
		Text:         "x",
		ScheduleType: "one_shot",
		RunAt:        time.Now().Add(time.Hour).Format(time.RFC3339),
	})
	if !errors.Is(err, ErrReminderNoIdentity) {
		t.Fatalf("AddReminder() error = %v, want ErrReminderNoIdentity", err)
	}
	if len(store.items) != 0 {
		t.Fatalf("stored %d reminders, want none", len(store.items))
	}
}

func TestComputeDeliveryWindowKeepsOnlyLatestMissedRecurringOccurrence(t *testing.T) {
	reminder := Reminder{
		ID:        "rem_1",
		Text:      "water plants",
		NextDueAt: time.Date(2026, 4, 20, 8, 0, 0, 0, time.UTC),
		Schedule: Schedule{
			Type:          ScheduleTypeIntervalDays,
			IntervalValue: 1,
		},
		State: StateActive,
	}

	occurrence, next, active, err := computeDeliveryWindow(reminder, time.Date(2026, 4, 23, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("computeDeliveryWindow() error = %v", err)
	}
	if !active {
		t.Fatal("expected recurring reminder to stay active")
	}
	if occurrence.Day() != 23 {
		t.Fatalf("expected latest missed occurrence on day 23, got %s", occurrence)
	}
	if next.Day() != 24 {
		t.Fatalf("expected next occurrence on day 24, got %s", next)
	}
}

func TestScheduleValidationReturnsSpecificSafeErrors(t *testing.T) {
	svc := NewService(newStoreStub(), &senderStub{}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.now = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
	for _, tc := range []struct {
		req  CreateRequest
		want string
	}{
		{CreateRequest{Text: "x", ScheduleType: "one_shot", RunAt: "secret-invalid"}, "run_at must be RFC3339 with timezone offset"},
		{CreateRequest{Text: "x", ScheduleType: "one_shot", RunAt: "2025-01-01T00:00:00Z"}, "run_at must be in the future"},
		{CreateRequest{Text: "x", ScheduleType: "interval_days", IntervalValue: 0}, "interval_value must be positive"},
		{CreateRequest{Text: "x", ScheduleType: "monthly", DayOfMonth: 3, Timezone: "secret-invalid"}, "timezone must be a valid IANA timezone"},
		{CreateRequest{Text: "x", ScheduleType: "weekdays", Timezone: "UTC", TimeOfDay: "12:00", Weekdays: []string{"secret-invalid"}}, "weekdays must contain valid weekday names"},
	} {
		_, err := svc.AddReminder(context.Background(), state.ConversationScope{ChatID: 1}, 7, tc.req)
		var validation *ValidationError
		if !errors.As(err, &validation) || validation.Message != tc.want || strings.Contains(err.Error(), "secret") {
			t.Fatalf("got %v; want %q", err, tc.want)
		}
	}
}

// A monthly schedule on day 29 to 31 is due on the last day of a shorter
// month, so no month is skipped.
func TestMonthlyScheduleClampsToTheLastDayOfAShortMonth(t *testing.T) {
	schedule := Schedule{Type: ScheduleTypeMonthly, Timezone: "Europe/Moscow", DayOfMonth: 31, TimeOfDayMinutes: 9 * 60}
	location, err := time.LoadLocation(schedule.Timezone)
	if err != nil {
		t.Fatalf("load location: %v", err)
	}

	due := time.Date(2027, time.January, 31, 9, 0, 0, 0, location)
	for _, want := range []string{"2027-02-28", "2027-03-31", "2027-04-30", "2027-05-31", "2027-06-30", "2027-07-31", "2027-08-31", "2027-09-30", "2027-10-31", "2027-11-30", "2027-12-31", "2028-01-31", "2028-02-29"} {
		next, err := nextCalendarDue(schedule, due)
		if err != nil {
			t.Fatalf("next due after %s: %v", due, err)
		}
		if got := next.In(location).Format("2006-01-02 15:04"); got != want+" 09:00" {
			t.Fatalf("next due after %s = %s, want %s 09:00", due.In(location).Format("2006-01-02"), got, want)
		}
		due = next
	}
}
