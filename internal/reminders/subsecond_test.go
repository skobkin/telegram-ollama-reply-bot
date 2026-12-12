package reminders

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

// wholeSecondStore keeps times at whole-second precision on every write, as
// the sqlite store does (formatSQLiteTime is RFC3339).
type wholeSecondStore struct{ *storeStub }

func (s wholeSecondStore) CreateReminder(ctx context.Context, r Reminder) error {
	return s.storeStub.CreateReminder(ctx, truncateTimes(r))
}

func (s wholeSecondStore) UpdateReminder(ctx context.Context, r Reminder) error {
	return s.storeStub.UpdateReminder(ctx, truncateTimes(r))
}

func (s wholeSecondStore) UpdateReminderDelivery(ctx context.Context, id string, deliveredAt, nextDueAt time.Time, state State) error {
	return s.storeStub.UpdateReminderDelivery(ctx, id, deliveredAt.Truncate(time.Second), nextDueAt.Truncate(time.Second), state)
}

func truncateTimes(r Reminder) Reminder {
	r.NextDueAt = r.NextDueAt.Truncate(time.Second)
	r.LastDeliveredAt = r.LastDeliveredAt.Truncate(time.Second)
	r.CreatedAt = r.CreatedAt.Truncate(time.Second)
	r.UpdatedAt = r.UpdatedAt.Truncate(time.Second)

	return r
}

func subsecondService(now *time.Time) (*Service, *storeStub, *senderStub) {
	stub := newStoreStub()
	sender := &senderStub{}
	svc := NewService(wholeSecondStore{stub}, sender, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.now = func() time.Time { return *now }

	return svc, stub, sender
}

func TestSubsecondRunAtOneShotIsDeliveredOnceAndCompletes(t *testing.T) {
	now := time.Date(2026, 12, 12, 7, 0, 0, 250_000_000, time.UTC)
	svc, store, sender := subsecondService(&now)

	reminder, err := svc.AddReminder(context.Background(), state.ConversationScope{ChatID: 1}, 7, CreateRequest{
		Text: "x", ScheduleType: "one_shot", RunAt: "2026-12-12T10:00:00.5+03:00",
	})
	if err != nil {
		t.Fatalf("AddReminder() error = %v", err)
	}
	if reminder.NextDueAt.Nanosecond() != 0 {
		t.Fatalf("NextDueAt = %s keeps a sub-second part", reminder.NextDueAt)
	}

	now = now.Add(time.Second)
	svc.processDue(context.Background())
	svc.processDue(context.Background())

	if len(sender.sent) != 1 {
		t.Fatalf("sent %d times, want once", len(sender.sent))
	}
	if store.items[reminder.ID].State == StateActive {
		t.Fatal("the one-shot reminder must complete after its delivery")
	}
	if _, scheduled := svc.reminders[reminder.ID]; scheduled {
		t.Fatal("the completed reminder is still scheduled in memory")
	}
}

func TestSubsecondRunAtIntervalAdvancesAfterOneDelivery(t *testing.T) {
	now := time.Date(2026, 12, 12, 7, 0, 0, 250_000_000, time.UTC)
	svc, store, sender := subsecondService(&now)

	reminder, err := svc.AddReminder(context.Background(), state.ConversationScope{ChatID: 1}, 7, CreateRequest{
		Text: "x", ScheduleType: "interval_days", IntervalValue: 1, RunAt: "2026-12-12T10:00:00.5+03:00",
	})
	if err != nil {
		t.Fatalf("AddReminder() error = %v", err)
	}

	now = now.Add(time.Second)
	svc.processDue(context.Background())
	svc.processDue(context.Background())

	if len(sender.sent) != 1 {
		t.Fatalf("sent %d times, want once", len(sender.sent))
	}
	wantNext := time.Date(2026, 12, 13, 7, 0, 0, 0, time.UTC)
	stored := store.items[reminder.ID]
	if stored.State != StateActive || !stored.NextDueAt.Equal(wantNext) {
		t.Fatalf("stored = %+v, want active with next due %s", stored, wantNext)
	}
	if mem := svc.reminders[reminder.ID]; !mem.NextDueAt.Equal(wantNext) {
		t.Fatalf("memory next due = %s, want %s", mem.NextDueAt, wantNext)
	}
}

// Even when a fractional due time reaches memory by another route, the stored
// whole-second copy must not read as a concurrent change.
func TestDeliveryAdvancesWhenMemoryKeepsSubsecondDueTime(t *testing.T) {
	now := time.Date(2026, 12, 12, 7, 0, 1, 0, time.UTC)
	svc, store, sender := subsecondService(&now)

	reminder := Reminder{
		ID: "rem_1", Scope: state.ConversationScope{ChatID: 1}, CreatorUserID: 7, Text: "x",
		Schedule:  Schedule{Type: ScheduleTypeIntervalDays, IntervalValue: 1},
		NextDueAt: time.Date(2026, 12, 12, 7, 0, 0, 500_000_000, time.UTC),
		State:     StateActive,
	}
	store.items[reminder.ID] = truncateTimes(reminder)
	svc.reminders[reminder.ID] = reminder

	svc.processDue(context.Background())
	svc.processDue(context.Background())

	if len(sender.sent) != 1 {
		t.Fatalf("sent %d times, want once", len(sender.sent))
	}
	if got := store.items[reminder.ID].NextDueAt; !got.Equal(time.Date(2026, 12, 13, 7, 0, 0, 0, time.UTC)) {
		t.Fatalf("next due = %s, the schedule did not advance", got)
	}
}

func TestChangedSinceIgnoresSubsecondDifferences(t *testing.T) {
	due := time.Date(2026, 12, 12, 7, 0, 0, 0, time.UTC)
	schedule := Schedule{Type: ScheduleTypeIntervalDays, IntervalValue: 1}
	stored := Reminder{Text: "x", Schedule: schedule, NextDueAt: due}

	for name, delivered := range map[string]Reminder{
		"fraction in memory":  {Text: "x", Schedule: schedule, NextDueAt: due.Add(500 * time.Millisecond)},
		"almost a second":     {Text: "x", Schedule: schedule, NextDueAt: due.Add(999 * time.Millisecond)},
		"other zone, same ts": {Text: "x", Schedule: schedule, NextDueAt: due.In(time.FixedZone("x", 3*3600))},
	} {
		if changedSince(stored, delivered) {
			t.Errorf("%s: reported as changed", name)
		}
	}

	for name, delivered := range map[string]Reminder{
		"next second": {Text: "x", Schedule: schedule, NextDueAt: due.Add(time.Second)},
		"text":        {Text: "y", Schedule: schedule, NextDueAt: due},
		"schedule":    {Text: "x", Schedule: Schedule{Type: ScheduleTypeIntervalDays, IntervalValue: 2}, NextDueAt: due},
	} {
		if !changedSince(stored, delivered) {
			t.Errorf("%s: not reported as changed", name)
		}
	}
}

func TestNextDueTimesAreWholeSeconds(t *testing.T) {
	from := time.Date(2026, 12, 12, 7, 0, 0, 700_000_000, time.UTC)
	for _, typ := range []ScheduleType{ScheduleTypeIntervalDays, ScheduleTypeIntervalWeeks} {
		next := nextIntervalDue(Reminder{Schedule: Schedule{Type: typ, IntervalValue: 1}}, from)
		if next.Nanosecond() != 0 {
			t.Errorf("%s: next due %s keeps a sub-second part", typ, next)
		}
	}
}
