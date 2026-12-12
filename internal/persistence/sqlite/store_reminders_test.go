package sqlite

import (
	"context"
	"errors"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/state"
)

func newStoredReminder(t *testing.T, store *Store) reminders.Reminder {
	t.Helper()

	createdAt := time.Date(2026, 4, 20, 10, 0, 0, 0, time.UTC)
	reminder := reminders.Reminder{
		ID:              "rem_upd",
		Scope:           state.ConversationScope{ChatID: 100, TopicID: 55},
		CreatorUserID:   42,
		Text:            "pay lessons",
		Schedule:        reminders.Schedule{Type: reminders.ScheduleTypeIntervalDays, IntervalValue: 2},
		NextDueAt:       createdAt.Add(time.Hour),
		LastDeliveredAt: createdAt.Add(-time.Hour),
		State:           reminders.StateActive,
		CreatedAt:       createdAt,
		UpdatedAt:       createdAt,
	}
	if err := store.CreateReminder(context.Background(), reminder); err != nil {
		t.Fatalf("create reminder: %v", err)
	}

	return reminder
}

func TestStoreUpdateReminderReplacesEditableFieldsOnly(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	original := newStoredReminder(t, store)

	var weekdays reminders.WeekdayMask
	weekdays.Add(time.Monday)
	weekdays.Add(time.Friday)
	changed := original
	changed.Text = "pay the gym"
	changed.Schedule = reminders.Schedule{
		Type:             reminders.ScheduleTypeWeekdays,
		Timezone:         "Europe/Moscow",
		WeekdayMask:      weekdays,
		TimeOfDayMinutes: 9*60 + 30,
	}
	changed.NextDueAt = original.NextDueAt.Add(48 * time.Hour)
	changed.UpdatedAt = original.UpdatedAt.Add(5 * time.Minute)
	// Fields the update must not touch, even when the caller passes other values.
	changed.CreatorUserID = 1
	changed.Scope = state.ConversationScope{ChatID: 1, TopicID: 1}
	changed.LastDeliveredAt = time.Time{}

	if err := store.UpdateReminder(ctx, changed); err != nil {
		t.Fatalf("UpdateReminder() error = %v", err)
	}

	got, ok, err := store.GetReminder(ctx, original.ID)
	if err != nil || !ok {
		t.Fatalf("GetReminder() = %v, %v", ok, err)
	}
	if got.Text != "pay the gym" || got.Schedule != changed.Schedule {
		t.Fatalf("text/schedule = %q %+v, want the new ones", got.Text, got.Schedule)
	}
	if !got.NextDueAt.Equal(changed.NextDueAt) || !got.UpdatedAt.Equal(changed.UpdatedAt) {
		t.Fatalf("next due %s updated %s, want %s %s", got.NextDueAt, got.UpdatedAt, changed.NextDueAt, changed.UpdatedAt)
	}
	if got.CreatorUserID != 42 || got.Scope != original.Scope || !got.CreatedAt.Equal(original.CreatedAt) {
		t.Fatalf("immutable fields changed: %+v", got)
	}
	if !got.LastDeliveredAt.Equal(original.LastDeliveredAt) || got.State != reminders.StateActive {
		t.Fatalf("delivery state changed: %+v", got)
	}
}

func TestStoreUpdateReminderReportsMissingAndCancelled(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	original := newStoredReminder(t, store)

	missing := original
	missing.ID = "rem_missing"
	if err := store.UpdateReminder(ctx, missing); !errors.Is(err, reminders.ErrReminderNotFound) {
		t.Fatalf("missing reminder error = %v, want ErrReminderNotFound", err)
	}

	if err := store.CancelReminder(ctx, original.ID); err != nil {
		t.Fatalf("CancelReminder() error = %v", err)
	}
	changed := original
	changed.Text = "revived?"
	if err := store.UpdateReminder(ctx, changed); !errors.Is(err, reminders.ErrReminderNotFound) {
		t.Fatalf("cancelled reminder error = %v, want ErrReminderNotFound", err)
	}
	got, _, err := store.GetReminder(ctx, original.ID)
	if err != nil {
		t.Fatalf("GetReminder() error = %v", err)
	}
	if got.State != reminders.StateDone || got.Text != original.Text {
		t.Fatalf("cancelled reminder was modified: %+v", got)
	}
}

func TestStoreUpdateReminderLastDeliveredKeepsScheduleAndState(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	original := newStoredReminder(t, store)

	deliveredAt := original.CreatedAt.Add(3 * time.Hour)
	if err := store.UpdateReminderLastDelivered(ctx, original.ID, deliveredAt); err != nil {
		t.Fatalf("UpdateReminderLastDelivered() error = %v", err)
	}

	got, _, err := store.GetReminder(ctx, original.ID)
	if err != nil {
		t.Fatalf("GetReminder() error = %v", err)
	}
	if !got.LastDeliveredAt.Equal(deliveredAt) {
		t.Fatalf("last delivered = %s, want %s", got.LastDeliveredAt, deliveredAt)
	}
	if got.Schedule != original.Schedule || !got.NextDueAt.Equal(original.NextDueAt) || got.State != reminders.StateActive || !got.UpdatedAt.Equal(original.UpdatedAt) {
		t.Fatalf("schedule or state changed: %+v", got)
	}
}

// A delivery decides from an in-memory copy and then compares it with the
// stored reminder; if the round trip through SQLite altered the text, the
// schedule or the due time of an unchanged reminder, every delivery would be
// treated as raced and the schedule would never advance. Reminders are built by
// the service so the schedules are the real ones, for every schedule type.
func TestStoredReminderRoundTripMatchesInMemoryCopy(t *testing.T) {
	cases := []struct {
		name string
		req  reminders.CreateRequest
	}{
		{"one_shot", reminders.CreateRequest{Text: "once", ScheduleType: "one_shot", RunAt: "2099-01-02T03:04:05.75+03:00"}},
		{"interval_days", reminders.CreateRequest{Text: "daily-ish", ScheduleType: "interval_days", IntervalValue: 3, RunAt: "2099-01-02T03:04:05.5Z"}},
		{"interval_weeks", reminders.CreateRequest{Text: "weekly-ish", ScheduleType: "interval_weeks", IntervalValue: 2, RunAt: "2099-01-02T03:04:05Z"}},
		{"weekdays", reminders.CreateRequest{Text: "standup", ScheduleType: "weekdays", Weekdays: []string{"monday", "friday"}, Timezone: "Europe/Moscow", TimeOfDay: "09:30"}},
		{"monthly", reminders.CreateRequest{Text: "rent", ScheduleType: "monthly", DayOfMonth: 31, Timezone: "America/New_York", TimeOfDay: "23:59"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := openTestStore(t)
			svc := reminders.NewService(store, nil, nil, nil, nil)

			created, err := svc.AddReminder(ctx, state.ConversationScope{ChatID: 100, TopicID: 7}, 42, tc.req)
			if err != nil {
				t.Fatalf("AddReminder() error = %v", err)
			}
			if string(created.Schedule.Type) != tc.name {
				t.Fatalf("schedule type = %q, want %q", created.Schedule.Type, tc.name)
			}

			got, ok, err := store.GetReminder(ctx, created.ID)
			if err != nil || !ok {
				t.Fatalf("GetReminder() = %v, %v", ok, err)
			}
			if !reminders.SameDeliveryState(got, created) || !reminders.SameDeliveryState(created, got) {
				t.Fatalf("stored reminder differs from the in-memory one:\nstored %+v\nmemory %+v", got, created)
			}

			loaded, err := store.ListReminders(ctx, reminders.ListFilter{})
			if err != nil || len(loaded) != 1 {
				t.Fatalf("ListReminders() = %v, %v", loaded, err)
			}
			if !reminders.SameDeliveryState(loaded[0], created) {
				t.Fatalf("loaded reminder differs from the in-memory one:\nloaded %+v\nmemory %+v", loaded[0], created)
			}

			// The comparison must still notice a real change.
			edited := created
			edited.Text += " changed"
			if reminders.SameDeliveryState(got, edited) {
				t.Fatal("a text change was not detected")
			}
			edited = created
			edited.NextDueAt = created.NextDueAt.Add(time.Second)
			if reminders.SameDeliveryState(got, edited) {
				t.Fatal("a due time change was not detected")
			}
		})
	}
}
