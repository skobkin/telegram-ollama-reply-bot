package reminders

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"

	tg "github.com/mymmrac/telego"
)

const (
	updateAdminID = int64(99)
	updateChatID  = int64(1)
)

var updateNow = time.Date(2026, 4, 20, 10, 0, 0, 0, time.UTC) // a Monday

func updateScope() state.ConversationScope {
	return state.ConversationScope{ChatID: updateChatID, TopicID: 5}
}

// updateFixture holds one recurring reminder of user 7, loaded in the store and
// in the scheduler's memory, due later today.
func updateFixture(t *testing.T) (*Service, *storeStub, Reminder) {
	t.Helper()

	store := newStoreStub()
	reminder := Reminder{
		ID:            "rem_1",
		Scope:         updateScope(),
		CreatorUserID: 7,
		Text:          "old text",
		Schedule:      Schedule{Type: ScheduleTypeIntervalDays, IntervalValue: 1},
		NextDueAt:     updateNow.Add(2 * time.Hour),
		State:         StateActive,
		CreatedAt:     updateNow.Add(-24 * time.Hour),
		UpdatedAt:     updateNow.Add(-24 * time.Hour),
	}
	store.items[reminder.ID] = reminder

	svc := NewService(store, &senderStub{}, []int64{updateAdminID}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.now = func() time.Time { return updateNow }
	svc.reminders[reminder.ID] = reminder

	return svc, store, reminder
}

func mondayOnly() WeekdayMask {
	var mask WeekdayMask
	mask.Add(time.Monday)

	return mask
}

func strPtr(s string) *string { return &s }

func TestUpdateReminderChecksOwnershipAndScope(t *testing.T) {
	tests := []struct {
		name      string
		chatID    int64
		topicID   int
		requester int64
		reminder  string
		cancelled bool
		want      error
	}{
		{name: "creator", chatID: updateChatID, requester: 7, reminder: "rem_1"},
		{name: "creator from another topic of the chat", chatID: updateChatID, topicID: 9, requester: 7, reminder: "rem_1"},
		{name: "admin", chatID: updateChatID, requester: updateAdminID, reminder: "rem_1"},
		{name: "other user", chatID: updateChatID, requester: 8, reminder: "rem_1", want: ErrReminderForbidden},
		{name: "no personal identity", chatID: updateChatID, requester: 0, reminder: "rem_1", want: ErrReminderForbidden},
		{name: "creator from another chat", chatID: 2, requester: 7, reminder: "rem_1", want: ErrReminderNotFound},
		{name: "admin from another chat", chatID: 2, requester: updateAdminID, reminder: "rem_1", want: ErrReminderNotFound},
		{name: "unknown ID", chatID: updateChatID, requester: 7, reminder: "rem_nope", want: ErrReminderNotFound},
		{name: "cancelled reminder", chatID: updateChatID, requester: 7, reminder: "rem_1", cancelled: true, want: ErrReminderNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc, store, original := updateFixture(t)
			if tc.cancelled {
				original.State = StateDone
				store.items["rem_1"] = original
			}

			_, err := svc.UpdateReminder(context.Background(), state.ConversationScope{ChatID: tc.chatID, TopicID: tc.topicID}, tc.requester, tc.reminder, UpdateRequest{Text: strPtr("new text")})
			if !errors.Is(err, tc.want) {
				t.Fatalf("UpdateReminder() error = %v, want %v", err, tc.want)
			}
			wantText := "new text"
			if tc.want != nil {
				wantText = "old text"
			}
			if got := store.items["rem_1"].Text; got != wantText {
				t.Fatalf("stored text = %q, want %q", got, wantText)
			}
			if tc.cancelled && store.items["rem_1"].State == StateActive {
				t.Fatal("update revived a cancelled reminder")
			}
		})
	}
}

func TestUpdateReminderTextOnlyKeepsScheduleAndDueTime(t *testing.T) {
	svc, store, original := updateFixture(t)
	svc.nextAttempt["rem_1"] = updateNow.Add(time.Hour)

	got, err := svc.UpdateReminder(context.Background(), updateScope(), 7, "rem_1", UpdateRequest{Text: strPtr("  new text  ")})
	if err != nil {
		t.Fatalf("UpdateReminder() error = %v", err)
	}

	if got.Text != "new text" || got.Schedule != original.Schedule || !got.NextDueAt.Equal(original.NextDueAt) {
		t.Fatalf("returned = %+v, want trimmed text with the old schedule and due time", got)
	}
	stored := store.items["rem_1"]
	if stored.Text != "new text" || stored.Schedule != original.Schedule || !stored.NextDueAt.Equal(original.NextDueAt) {
		t.Fatalf("stored = %+v", stored)
	}
	if !stored.UpdatedAt.Equal(updateNow) || stored.Scope != original.Scope || stored.CreatorUserID != 7 {
		t.Fatalf("stored metadata = %+v", stored)
	}
	if svc.reminders["rem_1"].Text != "new text" {
		t.Fatal("scheduler memory was not refreshed")
	}
	if _, pending := svc.nextAttempt["rem_1"]; pending {
		t.Fatal("update must clear the access retry backoff")
	}
	select {
	case <-svc.wake:
	default:
		t.Fatal("update must wake the scheduler")
	}
}

func TestUpdateReminderScheduleChangeRecomputesDueTime(t *testing.T) {
	tests := []struct {
		name         string
		req          UpdateRequest
		wantSchedule Schedule
		wantDue      time.Time
	}{
		{
			name: "recurring to weekdays",
			req:  UpdateRequest{ScheduleType: "weekdays", Timezone: "UTC", TimeOfDay: "09:00", Weekdays: []string{"monday"}},
			wantSchedule: Schedule{
				Type: ScheduleTypeWeekdays, Timezone: "UTC", TimeOfDayMinutes: 9 * 60,
				WeekdayMask: mondayOnly(),
			},
			wantDue: time.Date(2026, 4, 27, 9, 0, 0, 0, time.UTC),
		},
		{
			name:         "recurring to one-shot",
			req:          UpdateRequest{ScheduleType: "one_shot", RunAt: "2026-04-22T08:00:00+03:00"},
			wantSchedule: Schedule{Type: ScheduleTypeOneShot},
			wantDue:      time.Date(2026, 4, 22, 5, 0, 0, 0, time.UTC),
		},
		{
			name:         "interval length",
			req:          UpdateRequest{ScheduleType: "interval_weeks", IntervalValue: 2, RunAt: "2026-04-21T09:00:00Z"},
			wantSchedule: Schedule{Type: ScheduleTypeIntervalWeeks, IntervalValue: 2},
			wantDue:      time.Date(2026, 4, 21, 9, 0, 0, 0, time.UTC),
		},
		{
			name:         "monthly",
			req:          UpdateRequest{ScheduleType: "monthly", Timezone: "UTC", DayOfMonth: 25, TimeOfDay: "18:30"},
			wantSchedule: Schedule{Type: ScheduleTypeMonthly, Timezone: "UTC", DayOfMonth: 25, TimeOfDayMinutes: 18*60 + 30},
			wantDue:      time.Date(2026, 4, 25, 18, 30, 0, 0, time.UTC),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc, store, _ := updateFixture(t)
			req := tc.req
			req.Text = strPtr("renamed")

			got, err := svc.UpdateReminder(context.Background(), updateScope(), 7, "rem_1", req)
			if err != nil {
				t.Fatalf("UpdateReminder() error = %v", err)
			}
			stored := store.items["rem_1"]
			if stored.Schedule != tc.wantSchedule || !stored.NextDueAt.Equal(tc.wantDue) || stored.Text != "renamed" {
				t.Fatalf("stored = %+v, want %+v due %s", stored, tc.wantSchedule, tc.wantDue)
			}
			if got.Schedule != stored.Schedule || !got.NextDueAt.Equal(stored.NextDueAt) {
				t.Fatalf("returned %+v differs from stored %+v", got, stored)
			}
			if mem := svc.reminders["rem_1"]; mem.Schedule != tc.wantSchedule || !mem.NextDueAt.Equal(tc.wantDue) {
				t.Fatalf("scheduler memory = %+v", mem)
			}
			if stored.Scope != updateScope() || stored.State != StateActive {
				t.Fatalf("topic or state changed: %+v", stored)
			}
		})
	}
}

func TestUpdateReminderOneShotToRecurring(t *testing.T) {
	svc, store, original := updateFixture(t)
	original.Schedule = Schedule{Type: ScheduleTypeOneShot}
	store.items["rem_1"] = original

	_, err := svc.UpdateReminder(context.Background(), updateScope(), 7, "rem_1", UpdateRequest{ScheduleType: "interval_days", IntervalValue: 3, RunAt: "2026-04-21T09:00:00Z"})
	if err != nil {
		t.Fatalf("UpdateReminder() error = %v", err)
	}
	if got := store.items["rem_1"].Schedule; got != (Schedule{Type: ScheduleTypeIntervalDays, IntervalValue: 3}) {
		t.Fatalf("schedule = %+v", got)
	}
}

func TestUpdateReminderRejectsInvalidRequestsWithoutChangingAnything(t *testing.T) {
	tests := []struct {
		name string
		req  UpdateRequest
		want string
	}{
		{name: "past run_at", req: UpdateRequest{ScheduleType: "one_shot", RunAt: "2026-04-19T09:00:00Z"}, want: "run_at must be in the future"},
		{name: "malformed run_at", req: UpdateRequest{Text: strPtr("x"), ScheduleType: "one_shot", RunAt: "tomorrow"}, want: "run_at must be RFC3339 with timezone offset"},
		{name: "bad interval", req: UpdateRequest{ScheduleType: "interval_days", RunAt: "2026-04-21T09:00:00Z"}, want: "interval_value must be positive"},
		{name: "bad timezone", req: UpdateRequest{ScheduleType: "monthly", DayOfMonth: 3, Timezone: "Nowhere/Land", TimeOfDay: "10:00"}, want: "timezone must be a valid IANA timezone"},
		{name: "unknown type", req: UpdateRequest{ScheduleType: "hourly"}, want: scheduleValidationHint("hourly")},
		{name: "run_at without a type", req: UpdateRequest{RunAt: "2026-04-21T09:00:00Z"}, want: "schedule_type is required"},
		{name: "timezone without a type next to text", req: UpdateRequest{Text: strPtr("x"), Timezone: "UTC"}, want: "schedule_type is required"},
		{name: "weekdays without a type", req: UpdateRequest{Weekdays: []string{"monday"}}, want: "schedule_type is required"},
		{name: "interval without a type", req: UpdateRequest{IntervalValue: 2}, want: "schedule_type is required"},
		{name: "day of month without a type", req: UpdateRequest{DayOfMonth: 3}, want: "schedule_type is required"},
		{name: "time of day without a type", req: UpdateRequest{TimeOfDay: "10:00"}, want: "schedule_type is required"},
		{name: "empty update", req: UpdateRequest{}, want: "nothing to update"},
		{name: "blank type only", req: UpdateRequest{ScheduleType: "  "}, want: "nothing to update"},
		{name: "blank text", req: UpdateRequest{Text: strPtr("   ")}, want: "text must not be empty"},
		{name: "blank text with a valid schedule", req: UpdateRequest{Text: strPtr(""), ScheduleType: "one_shot", RunAt: "2026-04-21T09:00:00Z"}, want: "text must not be empty"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc, store, _ := updateFixture(t)
			before := maps.Clone(store.items)
			memBefore := svc.reminders["rem_1"]

			_, err := svc.UpdateReminder(context.Background(), updateScope(), 7, "rem_1", tc.req)
			var validation *ValidationError
			if !errors.As(err, &validation) {
				t.Fatalf("error = %v, want a ValidationError", err)
			}
			if len(validation.Message) < len(tc.want) || validation.Message[:len(tc.want)] != tc.want {
				t.Fatalf("message = %q, want prefix %q", validation.Message, tc.want)
			}
			if !maps.Equal(store.items, before) {
				t.Fatalf("store changed: %+v", store.items)
			}
			if svc.reminders["rem_1"] != memBefore {
				t.Fatal("scheduler memory changed")
			}
		})
	}
}

type failingUpdateStore struct{ *storeStub }

func (failingUpdateStore) UpdateReminder(context.Context, Reminder) error {
	return errors.New("disk full")
}

func TestUpdateReminderStoreFailureKeepsTheReminder(t *testing.T) {
	svc, store, original := updateFixture(t)
	svc.store = failingUpdateStore{store}

	_, err := svc.UpdateReminder(context.Background(), updateScope(), 7, "rem_1", UpdateRequest{Text: strPtr("new")})
	if err == nil {
		t.Fatal("expected the store error")
	}
	if store.items["rem_1"] != original || svc.reminders["rem_1"] != original {
		t.Fatalf("a failed update changed the reminder: store %+v memory %+v", store.items["rem_1"], svc.reminders["rem_1"])
	}
}

// blockingSender holds SendMessage until released, so a test can interleave
// other calls with a delivery that is in flight.
type blockingSender struct {
	started chan struct{}
	release chan struct{}
}

func newBlockingSender() *blockingSender {
	return &blockingSender{started: make(chan struct{}, 1), release: make(chan struct{})}
}

func (s *blockingSender) SendMessage(ctx context.Context, _ *tg.SendMessageParams) (*tg.Message, error) {
	s.started <- struct{}{}
	select {
	case <-s.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	return &tg.Message{MessageID: 1}, nil
}

// raceFixture is a recurring reminder that is due, wired to a blocking sender.
func raceFixture(t *testing.T) (*Service, *storeStub, *blockingSender) {
	t.Helper()

	svc, store, reminder := updateFixture(t)
	reminder.NextDueAt = updateNow.Add(-time.Hour)
	store.items["rem_1"] = reminder
	svc.reminders["rem_1"] = reminder
	sender := newBlockingSender()
	svc.sender = sender

	return svc, store, sender
}

// startDelivery runs processDue in the background and returns once the sender
// holds the delivery, plus a function that releases it and waits for the end.
func startDelivery(t *testing.T, svc *Service, sender *blockingSender) (finish func()) {
	t.Helper()

	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.processDue(context.Background())
	}()
	<-sender.started
	select {
	case svc.writeSem <- struct{}{}:
		svc.unlockWrite()
		t.Fatal("a delivery in flight must hold the write lock")
	default:
	}

	return func() {
		close(sender.release)
		<-done
	}
}

func TestUpdateDuringDeliveryIsNotOverwritten(t *testing.T) {
	svc, store, sender := raceFixture(t)
	finish := startDelivery(t, svc, sender)

	type result struct {
		reminder Reminder
		err      error
	}
	updated := make(chan result, 1)
	go func() {
		reminder, err := svc.UpdateReminder(context.Background(), updateScope(), 7, "rem_1", UpdateRequest{
			Text: strPtr("new text"), ScheduleType: "interval_weeks", IntervalValue: 2, RunAt: "2026-04-25T09:00:00Z",
		})
		updated <- result{reminder, err}
	}()
	finish()
	res := <-updated
	if res.err != nil {
		t.Fatalf("UpdateReminder() error = %v", res.err)
	}

	wantSchedule := Schedule{Type: ScheduleTypeIntervalWeeks, IntervalValue: 2}
	wantDue := time.Date(2026, 4, 25, 9, 0, 0, 0, time.UTC)
	stored := store.items["rem_1"]
	if stored.Text != "new text" || stored.Schedule != wantSchedule || !stored.NextDueAt.Equal(wantDue) || stored.State != StateActive {
		t.Fatalf("the delivery overwrote the update: %+v", stored)
	}
	if stored.LastDeliveredAt.IsZero() {
		t.Fatal("the delivery must still be recorded")
	}
	if mem := svc.reminders["rem_1"]; mem.Schedule != wantSchedule || !mem.NextDueAt.Equal(wantDue) {
		t.Fatalf("scheduler memory = %+v", mem)
	}
}

func TestRemoveDuringDeliveryDoesNotRevive(t *testing.T) {
	svc, store, sender := raceFixture(t)
	finish := startDelivery(t, svc, sender)

	removed := make(chan error, 1)
	go func() {
		_, err := svc.RemoveReminder(context.Background(), updateScope(), 7, "rem_1")
		removed <- err
	}()
	finish()
	if err := <-removed; err != nil {
		t.Fatalf("RemoveReminder() error = %v", err)
	}

	if store.items["rem_1"].State == StateActive {
		t.Fatal("the delivery brought a removed recurring reminder back")
	}
	if _, ok := svc.reminders["rem_1"]; ok {
		t.Fatal("a removed reminder is still scheduled in memory")
	}
	if _, ok := svc.nextAttempt["rem_1"]; ok {
		t.Fatal("a removed reminder kept its retry backoff")
	}
}

// recordDelivery must not trust the copy it was handed, even when nothing
// serialised the change before it: it re-reads the stored reminder.
func TestRecordDeliveryKeepsNewerStoredSchedule(t *testing.T) {
	svc, store, stale := updateFixture(t)
	stale.NextDueAt = updateNow.Add(-time.Hour)
	deliveredAt := updateNow
	nextFromStale := stale.NextDueAt.Add(24 * time.Hour)

	changed, err := svc.UpdateReminder(context.Background(), updateScope(), 7, "rem_1", UpdateRequest{ScheduleType: "one_shot", RunAt: "2026-04-25T09:00:00Z"})
	if err != nil {
		t.Fatalf("UpdateReminder() error = %v", err)
	}

	if err := svc.recordDelivery(context.Background(), stale, deliveredAt, nextFromStale, true); err != nil {
		t.Fatalf("recordDelivery() error = %v", err)
	}

	stored := store.items["rem_1"]
	if stored.Schedule != changed.Schedule || !stored.NextDueAt.Equal(changed.NextDueAt) || stored.State != StateActive {
		t.Fatalf("stale delivery overwrote the update: %+v", stored)
	}
	if !stored.LastDeliveredAt.Equal(deliveredAt) {
		t.Fatalf("last delivered = %s, want %s", stored.LastDeliveredAt, deliveredAt)
	}
	mem := svc.reminders["rem_1"]
	if mem.Schedule != changed.Schedule || !mem.NextDueAt.Equal(changed.NextDueAt) || !mem.LastDeliveredAt.Equal(deliveredAt) {
		t.Fatalf("scheduler memory was not refreshed from the stored reminder: %+v", mem)
	}
}

func TestRecordDeliveryKeepsCancellation(t *testing.T) {
	svc, store, stale := updateFixture(t)
	if _, err := svc.RemoveReminder(context.Background(), updateScope(), 7, "rem_1"); err != nil {
		t.Fatalf("RemoveReminder() error = %v", err)
	}
	svc.reminders["rem_1"] = stale // as if the scheduler still held the old copy

	if err := svc.recordDelivery(context.Background(), stale, updateNow, stale.NextDueAt.Add(24*time.Hour), true); err != nil {
		t.Fatalf("recordDelivery() error = %v", err)
	}

	if store.items["rem_1"].State == StateActive {
		t.Fatal("recordDelivery revived a cancelled reminder")
	}
	if _, ok := svc.reminders["rem_1"]; ok {
		t.Fatal("a cancelled reminder stayed scheduled in memory")
	}
	if !store.items["rem_1"].LastDeliveredAt.Equal(updateNow) {
		t.Fatal("the delivery time was not recorded")
	}
}

func TestDeliverDueSkipsReminderChangedAfterTheSnapshot(t *testing.T) {
	svc, store, _ := raceFixture(t)
	sender := &senderStub{}
	svc.sender = sender

	// The snapshot processDue took listed the reminder as due; then the user
	// moved it into the future.
	if _, err := svc.UpdateReminder(context.Background(), updateScope(), 7, "rem_1", UpdateRequest{ScheduleType: "one_shot", RunAt: "2026-04-25T09:00:00Z"}); err != nil {
		t.Fatalf("UpdateReminder() error = %v", err)
	}
	if err := svc.deliverDue(context.Background(), "rem_1"); err != nil {
		t.Fatalf("deliverDue() error = %v", err)
	}
	if len(sender.sent) != 0 {
		t.Fatalf("delivered a reminder that is no longer due: %v", sender.sent)
	}
	if store.items["rem_1"].State != StateActive {
		t.Fatal("the reminder must stay scheduled")
	}
}
