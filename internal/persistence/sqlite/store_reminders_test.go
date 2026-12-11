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
		Active:          true,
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
	if !got.LastDeliveredAt.Equal(original.LastDeliveredAt) || !got.Active {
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
	if got.Active || got.Text != original.Text {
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
	if got.Schedule != original.Schedule || !got.NextDueAt.Equal(original.NextDueAt) || !got.Active || !got.UpdatedAt.Equal(original.UpdatedAt) {
		t.Fatalf("schedule or state changed: %+v", got)
	}
}
