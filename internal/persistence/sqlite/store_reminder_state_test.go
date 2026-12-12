package sqlite

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/state"
)

// legacyActiveIDs is what an older binary loads: it knows only is_active.
func legacyActiveIDs(t *testing.T, store *Store) []string {
	t.Helper()

	rows, err := store.db.QueryContext(context.Background(), `SELECT id FROM reminders WHERE is_active = 1 ORDER BY id`)
	if err != nil {
		t.Fatalf("legacy select: %v", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		ids = append(ids, id)
	}

	return ids
}

func addReminderIn(t *testing.T, store *Store, id string, chatID int64, due time.Time) reminders.Reminder {
	t.Helper()

	reminder := reminders.Reminder{
		ID: id, Scope: state.ConversationScope{ChatID: chatID}, CreatorUserID: 7, Text: "text " + id,
		Schedule:  reminders.Schedule{Type: reminders.ScheduleTypeOneShot},
		NextDueAt: due, State: reminders.StateActive, CreatedAt: due, UpdatedAt: due,
	}
	if err := store.CreateReminder(context.Background(), reminder); err != nil {
		t.Fatalf("create %s: %v", id, err)
	}

	return reminder
}

func TestStoreSetReminderStateKeepsLegacyMirrorInStep(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	addReminderIn(t, store, "rem_a", -100, due)
	addReminderIn(t, store, "rem_b", -100, due.Add(time.Hour))

	if err := store.SetReminderState(ctx, "rem_a", reminders.StatePaused, due); err != nil {
		t.Fatalf("pause: %v", err)
	}
	got, _, _ := store.GetReminder(ctx, "rem_a")
	if got.State != reminders.StatePaused || !got.NextDueAt.Equal(due) {
		t.Fatalf("paused reminder = %+v", got)
	}
	// A downgrade-style read must never see the paused item.
	if ids := legacyActiveIDs(t, store); !slices.Equal(ids, []string{"rem_b"}) {
		t.Fatalf("is_active = 1 returned %v, want only rem_b", ids)
	}

	newDue := due.Add(48 * time.Hour)
	if err := store.SetReminderState(ctx, "rem_a", reminders.StateActive, newDue); err != nil {
		t.Fatalf("resume: %v", err)
	}
	got, _, _ = store.GetReminder(ctx, "rem_a")
	if got.State != reminders.StateActive || !got.NextDueAt.Equal(newDue) {
		t.Fatalf("resumed reminder = %+v", got)
	}
	if ids := legacyActiveIDs(t, store); !slices.Equal(ids, []string{"rem_a", "rem_b"}) {
		t.Fatalf("is_active = 1 returned %v after resume", ids)
	}
}

func TestStoreSetReminderStateNeverRevivesDoneOrMissing(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	addReminderIn(t, store, "rem_a", -100, due)
	if err := store.CancelReminder(ctx, "rem_a"); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	for _, id := range []string{"rem_a", "rem_missing"} {
		if err := store.SetReminderState(ctx, id, reminders.StateActive, due); !errors.Is(err, reminders.ErrReminderNotFound) {
			t.Fatalf("SetReminderState(%s) = %v, want ErrReminderNotFound", id, err)
		}
	}
	if err := store.SetReminderState(ctx, "rem_a", reminders.StateDone, due); err == nil {
		t.Fatal("done is not a state SetReminderState may set")
	}
	got, _, _ := store.GetReminder(ctx, "rem_a")
	if got.State != reminders.StateDone || len(legacyActiveIDs(t, store)) != 0 {
		t.Fatalf("a done reminder was revived: %+v", got)
	}
}

func TestStoreListRemindersFiltersByChatAndState(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	addReminderIn(t, store, "rem_late", -100, due.Add(2*time.Hour))
	addReminderIn(t, store, "rem_paused", -100, due.Add(time.Hour))
	addReminderIn(t, store, "rem_other", -200, due)
	addReminderIn(t, store, "rem_done", -100, due)
	if err := store.SetReminderState(ctx, "rem_paused", reminders.StatePaused, due.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.CancelReminder(ctx, "rem_done"); err != nil {
		t.Fatal(err)
	}

	ids := func(filter reminders.ListFilter) []string {
		t.Helper()
		items, err := store.ListReminders(ctx, filter)
		if err != nil {
			t.Fatalf("ListReminders(%+v): %v", filter, err)
		}
		out := make([]string, 0, len(items))
		for _, item := range items {
			out = append(out, item.ID)
		}

		return out
	}

	if got := ids(reminders.ListFilter{}); !slices.Equal(got, []string{"rem_other", "rem_paused", "rem_late"}) {
		t.Errorf("all live = %v", got)
	}
	if got := ids(reminders.ListFilter{ChatID: -100}); !slices.Equal(got, []string{"rem_paused", "rem_late"}) {
		t.Errorf("chat -100 = %v", got)
	}
	if got := ids(reminders.ListFilter{States: []reminders.State{reminders.StatePaused}}); !slices.Equal(got, []string{"rem_paused"}) {
		t.Errorf("paused = %v", got)
	}
	if got := ids(reminders.ListFilter{States: []reminders.State{reminders.StateDone}}); !slices.Equal(got, []string{"rem_done"}) {
		t.Errorf("done = %v", got)
	}
}

func TestStoreUpdateReminderKeepsPausedState(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	reminder := addReminderIn(t, store, "rem_a", -100, due)
	if err := store.SetReminderState(ctx, "rem_a", reminders.StatePaused, due); err != nil {
		t.Fatal(err)
	}

	reminder.Text = "edited"
	reminder.UpdatedAt = due.Add(time.Minute)
	if err := store.UpdateReminder(ctx, reminder); err != nil {
		t.Fatalf("update paused reminder: %v", err)
	}
	got, _, _ := store.GetReminder(ctx, "rem_a")
	if got.Text != "edited" || got.State != reminders.StatePaused || len(legacyActiveIDs(t, store)) != 0 {
		t.Fatalf("paused reminder after update = %+v", got)
	}
}

func TestStoreCancelAndDeliveryKeepMirror(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	addReminderIn(t, store, "rem_paused", -100, due)
	addReminderIn(t, store, "rem_oneshot", -100, due)
	if err := store.SetReminderState(ctx, "rem_paused", reminders.StatePaused, due); err != nil {
		t.Fatal(err)
	}

	if err := store.CancelReminder(ctx, "rem_paused"); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateReminderDelivery(ctx, "rem_oneshot", due, time.Time{}, reminders.StateDone); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"rem_paused", "rem_oneshot"} {
		got, _, _ := store.GetReminder(ctx, id)
		if got.State != reminders.StateDone {
			t.Errorf("%s state = %q, want done", id, got.State)
		}
	}
	if ids := legacyActiveIDs(t, store); len(ids) != 0 {
		t.Fatalf("is_active = 1 returned %v for done reminders", ids)
	}
}

// A delivery that finishes after the reminder was cancelled must not move the
// done row back to active.
func TestStoreUpdateReminderDeliveryLeavesDoneRowsDone(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	addReminderIn(t, store, "rem_cancelled", -100, due)

	if err := store.CancelReminder(ctx, "rem_cancelled"); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateReminderDelivery(ctx, "rem_cancelled", due, due.Add(time.Hour), reminders.StateActive); err != nil {
		t.Fatalf("UpdateReminderDelivery on a done row: %v", err)
	}

	got, ok, err := store.GetReminder(ctx, "rem_cancelled")
	if err != nil || !ok {
		t.Fatalf("GetReminder: ok=%v err=%v", ok, err)
	}
	if got.State != reminders.StateDone {
		t.Errorf("state = %q, want done", got.State)
	}
	if ids := legacyActiveIDs(t, store); len(ids) != 0 {
		t.Errorf("is_active = 1 returned %v for a done reminder", ids)
	}
}

func TestStoreCreateReminderRejectsInvalidState(t *testing.T) {
	store := openTestStore(t)
	due := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

	err := store.CreateReminder(context.Background(), reminders.Reminder{
		ID: "rem_a", Scope: state.ConversationScope{ChatID: -100}, Schedule: reminders.Schedule{Type: reminders.ScheduleTypeOneShot},
		NextDueAt: due, CreatedAt: due, UpdatedAt: due,
	})
	if err == nil {
		t.Fatal("a reminder without a state must be rejected")
	}
}

// A v20 binary on a migrated database finishes reminders with is_active = 0
// alone. After the next upgrade the new code must not load them as active.
func TestStoreLegacyBinaryCompletionAndCancelStayDoneAfterReupgrade(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	addReminderIn(t, store, "rem_oneshot", -100, due)
	addReminderIn(t, store, "rem_cancelled", -100, due)
	addReminderIn(t, store, "rem_paused", -100, due)
	addReminderIn(t, store, "rem_resumed", -100, due)
	for _, id := range []string{"rem_paused", "rem_resumed"} {
		if err := store.SetReminderState(ctx, id, reminders.StatePaused, due); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetReminderState(ctx, "rem_resumed", reminders.StateActive, due.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	// The legacy completion and cancellation statements, verbatim.
	if _, err := store.db.ExecContext(ctx, `UPDATE reminders SET last_delivered_at = ?, next_due_at = ?, is_active = 0, updated_at = CURRENT_TIMESTAMP WHERE id = ?`,
		formatSQLiteTime(due), formatSQLiteTime(time.Time{}), "rem_oneshot"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE reminders SET is_active = 0, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, "rem_cancelled"); err != nil {
		t.Fatal(err)
	}

	items, err := store.ListReminders(ctx, reminders.ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]reminders.State{}
	for _, item := range items {
		got[item.ID] = item.State
	}
	want := map[string]reminders.State{"rem_paused": reminders.StatePaused, "rem_resumed": reminders.StateActive}
	if len(got) != len(want) || got["rem_paused"] != want["rem_paused"] || got["rem_resumed"] != want["rem_resumed"] {
		t.Fatalf("live reminders = %v, want %v (finished ones must not return)", got, want)
	}
	for _, id := range []string{"rem_oneshot", "rem_cancelled"} {
		stored, _, _ := store.GetReminder(ctx, id)
		if stored.State != reminders.StateDone {
			t.Errorf("%s state = %q, want done", id, stored.State)
		}
	}
}

// The state set is closed: failed is accepted since scheduled tasks use it, and
// anything else is refused before it reaches the schema.
func TestStoreRefusesUnknownStatesFromGo(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	due := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	addReminderIn(t, store, "rem_a", -100, due)
	unknown := reminders.State("bogus")

	if err := store.SetReminderState(ctx, "rem_a", unknown, due); err == nil {
		t.Error("SetReminderState must refuse an unknown state")
	}
	if err := store.UpdateReminderDelivery(ctx, "rem_a", due, due, unknown); err == nil {
		t.Error("UpdateReminderDelivery must refuse an unknown state")
	}
	err := store.CreateReminder(ctx, reminders.Reminder{
		ID: "rem_b", Scope: state.ConversationScope{ChatID: -100}, Schedule: reminders.Schedule{Type: reminders.ScheduleTypeOneShot},
		NextDueAt: due, State: unknown, CreatedAt: due, UpdatedAt: due,
	})
	if err == nil {
		t.Error("CreateReminder must refuse an unknown state")
	}
	if got, _, _ := store.GetReminder(ctx, "rem_a"); got.State != reminders.StateActive {
		t.Errorf("state = %q after refused writes", got.State)
	}
}
