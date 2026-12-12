package reminders

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"

	tg "github.com/mymmrac/telego"
)

// stateNow is a Monday noon, the fixed clock of the state tests.
var stateNow = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func newStateService(store Store, sender Sender) *Service {
	svc := NewService(store, sender, []int64{updateAdminID}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.now = func() time.Time { return stateNow }

	return svc
}

// seed puts a reminder into the store and the scheduler's memory.
func seed(svc *Service, store *storeStub, reminder Reminder) {
	store.items[reminder.ID] = reminder
	svc.reminders[reminder.ID] = reminder
}

func oneShot(id string, due time.Time, st State) Reminder {
	return Reminder{
		ID: id, Scope: state.ConversationScope{ChatID: -100}, CreatorUserID: 7, Text: "text " + id,
		Schedule: Schedule{Type: ScheduleTypeOneShot}, NextDueAt: due, State: st,
		CreatedAt: stateNow.Add(-72 * time.Hour), UpdatedAt: stateNow.Add(-72 * time.Hour),
	}
}

func everyTwoDays(id string, due time.Time, st State) Reminder {
	reminder := oneShot(id, due, st)
	reminder.Schedule = Schedule{Type: ScheduleTypeIntervalDays, IntervalValue: 2}

	return reminder
}

// chanSender reports each delivery on a channel; safe for use from Run.
type chanSender struct {
	sent chan string
}

func newChanSender() *chanSender { return &chanSender{sent: make(chan string, 16)} }

func (s *chanSender) SendMessage(_ context.Context, params *tg.SendMessageParams) (*tg.Message, error) {
	s.sent <- params.Text

	return &tg.Message{MessageID: 1}, nil
}

// lockedSender is a plain recording sender that is safe across goroutines.
type lockedSender struct {
	mu   sync.Mutex
	sent []string
}

func (s *lockedSender) SendMessage(_ context.Context, params *tg.SendMessageParams) (*tg.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, params.Text)

	return &tg.Message{MessageID: 1}, nil
}

func (s *lockedSender) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.sent)
}

func TestPausedItemIsNotDeliveredAtItsDueTime(t *testing.T) {
	store := newStoreStub()
	sender := &senderStub{}
	svc := newStateService(store, sender)
	seed(svc, store, oneShot("rem_p", stateNow.Add(-time.Hour), StatePaused))

	svc.processDue(context.Background())
	if err := svc.deliverDue(context.Background(), "rem_p"); err != nil {
		t.Fatalf("deliverDue() = %v", err)
	}

	if len(sender.sent) != 0 {
		t.Fatalf("a paused reminder was delivered: %v", sender.sent)
	}
	if got := store.items["rem_p"]; got.State != StatePaused || !got.LastDeliveredAt.IsZero() {
		t.Fatalf("a paused reminder was touched: %+v", got)
	}
}

func TestNextWaitIgnoresOverduePausedItems(t *testing.T) {
	store := newStoreStub()
	svc := newStateService(store, &senderStub{})
	seed(svc, store, oneShot("rem_p", stateNow.Add(-time.Hour), StatePaused))

	if wait := svc.nextWait(); wait >= 0 {
		t.Fatalf("nextWait() = %s with only an overdue paused item, want no wake (-1)", wait)
	}

	seed(svc, store, oneShot("rem_a", stateNow.Add(3*time.Hour), StateActive))
	if wait := svc.nextWait(); wait != 3*time.Hour {
		t.Fatalf("nextWait() = %s, want 3h from the active item alone", wait)
	}
}

// An overdue paused item must not make Run spin. A spinning loop would read
// the clock thousands of times in the window; a parked one reads it a handful
// of times.
func TestRunDoesNotSpinOnAnOverduePausedItem(t *testing.T) {
	store := newStoreStub()
	store.items["rem_p"] = oneShot("rem_p", stateNow.Add(-time.Hour), StatePaused)
	sender := &lockedSender{}
	svc := newStateService(store, sender)
	var clockReads atomic.Int64
	svc.now = func() time.Time {
		clockReads.Add(1)

		return stateNow
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run() = %v", err)
	}

	if reads := clockReads.Load(); reads > 20 {
		t.Fatalf("Run read the clock %d times in 100ms with only a paused item: it is spinning", reads)
	}
	if sender.count() != 0 {
		t.Fatal("a paused reminder was delivered")
	}
}

func TestPausedItemSurvivesARestart(t *testing.T) {
	store := newStoreStub()
	store.items["rem_p"] = everyTwoDays("rem_p", stateNow.Add(-6*time.Hour), StateActive)

	before := newStateService(store, &senderStub{})
	seed(before, store, store.items["rem_p"])
	if res, err := before.Pause(context.Background(), "rem_p", 1); err != nil || !res.Changed {
		t.Fatalf("Pause() = %+v, %v", res, err)
	}

	// A new process over the same store.
	sender := newChanSender()
	after := newStateService(store, sender)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- after.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	deadline := time.After(2 * time.Second)
	for {
		after.mu.Lock()
		loaded, ok := after.reminders["rem_p"]
		after.mu.Unlock()
		if ok {
			if loaded.State != StatePaused {
				t.Fatalf("loaded state = %q, want paused", loaded.State)
			}

			break
		}
		select {
		case <-deadline:
			t.Fatal("the paused reminder was not loaded after the restart")
		case <-time.After(5 * time.Millisecond):
		}
	}
	select {
	case msg := <-sender.sent:
		t.Fatalf("the restarted scheduler delivered a paused reminder: %q", msg)
	case <-time.After(50 * time.Millisecond):
	}

	// The resume after the restart finds it and makes it active, due in the
	// future (the occurrences missed meanwhile are skipped).
	res, err := after.Resume(context.Background(), "rem_p", 1, stateNow)
	if err != nil || !res.Changed {
		t.Fatalf("Resume() = %+v, %v", res, err)
	}
	if got := store.items["rem_p"]; got.State != StateActive || !got.NextDueAt.After(stateNow) {
		t.Fatalf("resumed reminder = %+v", got)
	}
	select {
	case msg := <-sender.sent:
		t.Fatalf("resuming a recurring reminder delivered a missed occurrence: %q", msg)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestResumeRecurringSkipsMissedOccurrences(t *testing.T) {
	store := newStoreStub()
	sender := &senderStub{}
	svc := newStateService(store, sender)
	// Due 5 days and 6 hours ago, every 2 days: occurrences at -5d6h, -3d6h,
	// -1d6h were missed; the next one on the same cadence is +17h.
	paused := everyTwoDays("rem_p", stateNow.Add(-(5*24+6)*time.Hour), StatePaused)
	seed(svc, store, paused)

	res, err := svc.Resume(context.Background(), "rem_p", 1, stateNow)
	if err != nil {
		t.Fatalf("Resume() = %v", err)
	}

	wantNext := stateNow.Add(18 * time.Hour)
	if !res.Changed || res.DeliversNow || res.Reminder.State != StateActive || !res.Reminder.NextDueAt.Equal(wantNext) {
		t.Fatalf("result = %+v, want changed, not delivering, next %s", res, wantNext)
	}
	if got := store.items["rem_p"]; got.State != StateActive || !got.NextDueAt.Equal(wantNext) || !got.LastDeliveredAt.IsZero() {
		t.Fatalf("stored = %+v", got)
	}
	if got := svc.reminders["rem_p"]; got.State != StateActive || !got.NextDueAt.Equal(wantNext) {
		t.Fatalf("in memory = %+v", got)
	}

	svc.processDue(context.Background())
	if len(sender.sent) != 0 {
		t.Fatalf("missed occurrences were delivered: %v", sender.sent)
	}
}

func TestResumeCalendarScheduleSkipsMissedOccurrences(t *testing.T) {
	store := newStoreStub()
	svc := newStateService(store, &senderStub{})
	paused := oneShot("rem_w", time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC), StatePaused) // a Monday 09:00 UTC
	paused.Schedule = Schedule{Type: ScheduleTypeWeekdays, Timezone: "UTC", WeekdayMask: mondayOnly(), TimeOfDayMinutes: 9 * 60}
	seed(svc, store, paused)

	res, err := svc.Resume(context.Background(), "rem_w", 1, stateNow)
	if err != nil {
		t.Fatalf("Resume() = %v", err)
	}

	wantNext := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC) // Monday 14 Dec 09:00 (this week's) already passed at noon
	if !res.Reminder.NextDueAt.Equal(wantNext) {
		t.Fatalf("next due = %s, want %s", res.Reminder.NextDueAt, wantNext)
	}
}

func TestResumeOverdueOneShotIsDeliveredAtOnce(t *testing.T) {
	store := newStoreStub()
	sender := &senderStub{}
	svc := newStateService(store, sender)
	due := stateNow.Add(-2 * time.Hour)
	seed(svc, store, oneShot("rem_p", due, StatePaused))

	res, err := svc.Resume(context.Background(), "rem_p", 1, stateNow)
	if err != nil {
		t.Fatalf("Resume() = %v", err)
	}
	if !res.Changed || !res.DeliversNow || !res.Reminder.NextDueAt.Equal(due) {
		t.Fatalf("result = %+v, want a change that delivers now with the due time kept", res)
	}
	select {
	case <-svc.wake:
	default:
		t.Fatal("Resume did not signal the scheduler")
	}

	svc.processDue(context.Background())
	if len(sender.sent) != 1 || *sender.sent[0] != "Reminder: text rem_p" {
		t.Fatalf("sent = %v, want the overdue one-shot once", sender.sent)
	}
	if got := store.items["rem_p"]; got.State != StateDone {
		t.Fatalf("a delivered one-shot must complete, got %q", got.State)
	}
}

func TestResumeFutureOneShotKeepsItsDueTime(t *testing.T) {
	store := newStoreStub()
	svc := newStateService(store, &senderStub{})
	due := stateNow.Add(4 * time.Hour)
	seed(svc, store, oneShot("rem_p", due, StatePaused))

	res, err := svc.Resume(context.Background(), "rem_p", 1, stateNow)
	if err != nil || !res.Changed || res.DeliversNow || !res.Reminder.NextDueAt.Equal(due) {
		t.Fatalf("Resume() = %+v, %v", res, err)
	}
	if wait := svc.nextWait(); wait != 4*time.Hour {
		t.Fatalf("nextWait() = %s, want 4h", wait)
	}
}

func TestPauseKeepsDueTimeAndStopsDelivery(t *testing.T) {
	store := newStoreStub()
	sender := &senderStub{}
	svc := newStateService(store, sender)
	due := stateNow.Add(-time.Minute)
	seed(svc, store, everyTwoDays("rem_a", due, StateActive))
	svc.nextAttempt["rem_a"] = stateNow.Add(time.Minute)

	res, err := svc.Pause(context.Background(), "rem_a", 1)
	if err != nil || !res.Changed || res.Reminder.State != StatePaused {
		t.Fatalf("Pause() = %+v, %v", res, err)
	}
	if got := store.items["rem_a"]; got.State != StatePaused || !got.NextDueAt.Equal(due) {
		t.Fatalf("stored = %+v", got)
	}
	if _, ok := svc.nextAttempt["rem_a"]; ok {
		t.Fatal("a paused reminder kept its retry backoff")
	}
	svc.processDue(context.Background())
	if len(sender.sent) != 0 {
		t.Fatal("a paused reminder was delivered")
	}
}

func TestPauseWaitsForAnInFlightDelivery(t *testing.T) {
	svc, store, sender := raceFixture(t)
	finish := startDelivery(t, svc, sender)

	paused := make(chan ActionResult, 1)
	go func() {
		res, err := svc.Pause(context.Background(), "rem_1", 1)
		if err != nil {
			t.Errorf("Pause() = %v", err)
		}
		paused <- res
	}()
	select {
	case <-paused:
		t.Fatal("Pause did not wait for the delivery in flight")
	case <-time.After(50 * time.Millisecond):
	}

	finish()
	res := <-paused

	// The delivery that was already under way completed and advanced the
	// schedule; the pause then applied to the advanced item.
	got := store.items["rem_1"]
	if !res.Changed || got.State != StatePaused || got.LastDeliveredAt.IsZero() || !got.NextDueAt.After(updateNow) {
		t.Fatalf("after a raced pause the stored reminder = %+v (result %+v)", got, res)
	}
	if mem := svc.reminders["rem_1"]; mem.State != StatePaused {
		t.Fatalf("in memory = %+v", mem)
	}
}

func TestDeliverDueSkipsAnItemPausedAfterTheSnapshot(t *testing.T) {
	svc, store, _ := raceFixture(t)
	sender := &senderStub{}
	svc.sender = sender

	// processDue's snapshot listed the reminder as due; then an admin paused it.
	if _, err := svc.Pause(context.Background(), "rem_1", 1); err != nil {
		t.Fatalf("Pause() = %v", err)
	}
	if err := svc.deliverDue(context.Background(), "rem_1"); err != nil {
		t.Fatalf("deliverDue() = %v", err)
	}
	if len(sender.sent) != 0 || store.items["rem_1"].State != StatePaused {
		t.Fatalf("a reminder paused after the snapshot was delivered: sent=%v", sender.sent)
	}
}

func TestUpdateReminderOnAPausedItemKeepsItPaused(t *testing.T) {
	svc, store, _ := updateFixture(t)
	if _, err := svc.Pause(context.Background(), "rem_1", 1); err != nil {
		t.Fatalf("Pause() = %v", err)
	}

	updated, err := svc.UpdateReminder(context.Background(), updateScope(), 7, "rem_1", UpdateRequest{Text: strPtr("new text")})
	if err != nil {
		t.Fatalf("UpdateReminder() = %v", err)
	}
	if updated.State != StatePaused || store.items["rem_1"].State != StatePaused || store.items["rem_1"].Text != "new text" {
		t.Fatalf("update changed the state: returned %+v, stored %+v", updated, store.items["rem_1"])
	}
	if svc.reminders["rem_1"].State != StatePaused {
		t.Fatal("update un-paused the in-memory reminder")
	}
}

func TestRemoveReminderWorksOnAPausedItem(t *testing.T) {
	svc, store, _ := updateFixture(t)
	if _, err := svc.Pause(context.Background(), "rem_1", 1); err != nil {
		t.Fatalf("Pause() = %v", err)
	}

	if _, err := svc.RemoveReminder(context.Background(), updateScope(), 7, "rem_1"); err != nil {
		t.Fatalf("RemoveReminder() = %v", err)
	}
	if store.items["rem_1"].State != StateDone {
		t.Fatalf("state = %q, want done", store.items["rem_1"].State)
	}
	if _, ok := svc.reminders["rem_1"]; ok {
		t.Fatal("a removed reminder stayed in memory")
	}
}

func TestAdminRemoveDropsAnyLiveItem(t *testing.T) {
	for _, st := range []State{StateActive, StatePaused} {
		t.Run(string(st), func(t *testing.T) {
			store := newStoreStub()
			svc := newStateService(store, &senderStub{})
			seed(svc, store, oneShot("rem_x", stateNow.Add(time.Hour), st))
			svc.nextAttempt["rem_x"] = stateNow

			res, err := svc.AdminRemove(context.Background(), "rem_x", 1)
			if err != nil || !res.Changed || res.Reminder.State != StateDone {
				t.Fatalf("AdminRemove() = %+v, %v", res, err)
			}
			if store.items["rem_x"].State != StateDone {
				t.Fatalf("stored state = %q", store.items["rem_x"].State)
			}
			if _, ok := svc.reminders["rem_x"]; ok {
				t.Fatal("removed item stayed in memory")
			}
			if _, ok := svc.nextAttempt["rem_x"]; ok {
				t.Fatal("removed item kept its backoff")
			}
			if wait := svc.nextWait(); wait >= 0 {
				t.Fatalf("nextWait() = %s, want none", wait)
			}
		})
	}
}

func TestNoOpActionsWriteNothing(t *testing.T) {
	store := newStoreStub()
	svc := newStateService(store, &senderStub{})
	seed(svc, store, oneShot("rem_a", stateNow.Add(time.Hour), StateActive))
	seed(svc, store, oneShot("rem_p", stateNow.Add(time.Hour), StatePaused))
	store.items["rem_d"] = oneShot("rem_d", stateNow.Add(time.Hour), StateDone)
	ctx := context.Background()

	noops := map[string]func() (ActionResult, error){
		"resume active":   func() (ActionResult, error) { return svc.Resume(ctx, "rem_a", 1, stateNow) },
		"pause paused":    func() (ActionResult, error) { return svc.Pause(ctx, "rem_p", 1) },
		"pause done":      func() (ActionResult, error) { return svc.Pause(ctx, "rem_d", 1) },
		"resume done":     func() (ActionResult, error) { return svc.Resume(ctx, "rem_d", 1, stateNow) },
		"remove done":     func() (ActionResult, error) { return svc.AdminRemove(ctx, "rem_d", 1) },
		"resume zero now": func() (ActionResult, error) { return svc.Resume(ctx, "rem_a", 1, time.Time{}) },
	}
	for name, call := range noops {
		res, err := call()
		if err != nil || res.Changed {
			t.Errorf("%s = %+v, %v, want an unchanged result", name, res, err)
		}
	}
	if store.setStateCalls != 0 || store.cancelCalls != 0 {
		t.Fatalf("no-op actions wrote: setState=%d cancel=%d", store.setStateCalls, store.cancelCalls)
	}
	if store.items["rem_d"].State != StateDone || store.items["rem_a"].State != StateActive || store.items["rem_p"].State != StatePaused {
		t.Fatal("a no-op changed a state")
	}
	select {
	case <-svc.wake:
		t.Fatal("a no-op signalled the scheduler")
	default:
	}
}

func TestActionsOnAnUnknownIDReportNotFound(t *testing.T) {
	svc := newStateService(newStoreStub(), &senderStub{})
	ctx := context.Background()

	if _, err := svc.Pause(ctx, "nope", 1); !errors.Is(err, ErrReminderNotFound) {
		t.Errorf("Pause() = %v", err)
	}
	if _, err := svc.Resume(ctx, "nope", 1, stateNow); !errors.Is(err, ErrReminderNotFound) {
		t.Errorf("Resume() = %v", err)
	}
	if _, err := svc.AdminRemove(ctx, "nope", 1); !errors.Is(err, ErrReminderNotFound) {
		t.Errorf("AdminRemove() = %v", err)
	}
}

func TestActionsGiveUpWhenTheWriteLockStaysBusy(t *testing.T) {
	store := newStoreStub()
	svc := newStateService(store, &senderStub{})
	seed(svc, store, oneShot("rem_a", stateNow.Add(time.Hour), StateActive))
	svc.writeSem <- struct{}{}
	defer svc.unlockWrite()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.Pause(ctx, "rem_a", 1); !errors.Is(err, ErrReminderBusy) {
		t.Fatalf("Pause() = %v, want ErrReminderBusy", err)
	}
	if store.items["rem_a"].State != StateActive {
		t.Fatal("a busy pause changed the reminder")
	}
}

func TestListAllAndChatListsIncludePausedItems(t *testing.T) {
	store := newStoreStub()
	svc := newStateService(store, &senderStub{})
	late := oneShot("rem_late", stateNow.Add(2*time.Hour), StateActive)
	early := oneShot("rem_early", stateNow.Add(time.Hour), StatePaused)
	other := oneShot("rem_other", stateNow.Add(30*time.Minute), StateActive)
	other.Scope.ChatID = -200
	for _, r := range []Reminder{late, early, other, oneShot("rem_done", stateNow, StateDone)} {
		store.items[r.ID] = r
	}
	ctx := context.Background()

	all, err := svc.ListAll(ctx, ListFilter{})
	if err != nil || len(all) != 3 || all[0].ID != "rem_other" || all[1].ID != "rem_early" || all[2].ID != "rem_late" {
		t.Fatalf("ListAll() = %+v, %v", all, err)
	}
	paused, err := svc.ListAll(ctx, ListFilter{States: []State{StatePaused}})
	if err != nil || len(paused) != 1 || paused[0].ID != "rem_early" {
		t.Fatalf("ListAll(paused) = %+v, %v", paused, err)
	}
	chat, err := svc.ListChatReminders(ctx, -100)
	if err != nil || len(chat) != 2 || chat[0].ID != "rem_early" || chat[0].State != StatePaused {
		t.Fatalf("ListChatReminders() = %+v, %v", chat, err)
	}
	none, err := svc.ListChatReminders(ctx, 0)
	if err != nil || len(none) != 0 {
		t.Fatalf("ListChatReminders(0) must not list every chat, got %+v, %v", none, err)
	}
}

// Run loads the stored reminders under the write lock, so a Pause or
// AdminRemove that is still running at boot is not overwritten by a stale load.
func TestRunLoadsRemindersOnlyOnceTheWriteLockIsFree(t *testing.T) {
	store := newStoreStub()
	store.items["rem_a"] = oneShot("rem_a", stateNow.Add(time.Hour), StateActive)
	svc := newStateService(store, &senderStub{})
	if err := svc.lockWrite(context.Background()); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	time.Sleep(50 * time.Millisecond)
	svc.mu.Lock()
	loadedEarly := len(svc.reminders)
	svc.mu.Unlock()
	if loadedEarly != 0 {
		t.Fatal("Run filled the working set while a write was in progress")
	}

	// The write in progress changes the store; the load that follows sees it.
	store.items["rem_a"] = oneShot("rem_a", stateNow.Add(time.Hour), StatePaused)
	svc.unlockWrite()
	deadline := time.After(2 * time.Second)
	for {
		svc.mu.Lock()
		got, ok := svc.reminders["rem_a"]
		svc.mu.Unlock()
		if ok {
			if got.State != StatePaused {
				t.Fatalf("Run loaded a stale copy: %+v", got)
			}

			return
		}
		select {
		case <-deadline:
			t.Fatal("Run never loaded the reminders")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func TestAdminGetReadsAnyStateAndReportsUnknownIDs(t *testing.T) {
	store := newStoreStub()
	svc := newStateService(store, &senderStub{})
	for _, st := range []State{StateActive, StatePaused, StateDone} {
		store.items["rem_"+string(st)] = oneShot("rem_"+string(st), stateNow.Add(time.Hour), st)
	}
	ctx := context.Background()

	for _, st := range []State{StateActive, StatePaused, StateDone} {
		got, err := svc.AdminGet(ctx, "rem_"+string(st))
		if err != nil || got.State != st {
			t.Fatalf("AdminGet(%s) = %+v, %v", st, got, err)
		}
	}
	if _, err := svc.AdminGet(ctx, "rem_missing"); !errors.Is(err, ErrReminderNotFound) {
		t.Fatalf("AdminGet(unknown) error = %v, want ErrReminderNotFound", err)
	}
}

func TestScheduleConfigDescribesTheScheduleWithoutADueTime(t *testing.T) {
	mask := WeekdayMask(0)
	mask.Add(time.Monday)
	mask.Add(time.Friday)

	for _, tc := range []struct {
		schedule Schedule
		want     string
	}{
		{Schedule{Type: ScheduleTypeOneShot}, "once"},
		{Schedule{Type: ScheduleTypeIntervalDays, IntervalValue: 2}, "every 2 day(s)"},
		{Schedule{Type: ScheduleTypeIntervalWeeks, IntervalValue: 3}, "every 3 week(s)"},
		{Schedule{Type: ScheduleTypeWeekdays, WeekdayMask: mask, TimeOfDayMinutes: 9*60 + 5, Timezone: "Europe/Berlin"}, "on Monday, Friday at 09:05 (Europe/Berlin)"},
		{Schedule{Type: ScheduleTypeMonthly, DayOfMonth: 31, TimeOfDayMinutes: 600, Timezone: "UTC"}, "monthly on day 31 at 10:00 (UTC)"},
		{Schedule{Type: "bogus"}, ""},
	} {
		if got := ScheduleConfig(tc.schedule); got != tc.want {
			t.Errorf("ScheduleConfig(%+v) = %q, want %q", tc.schedule, got, tc.want)
		}
	}

	// The model-facing summary keeps its wording.
	reminder := everyTwoDays("rem_x", time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC), StateActive)
	if got, want := ScheduleSummary(reminder), "every 2 day(s), next at 2026-12-14T12:00:00Z"; got != want {
		t.Errorf("ScheduleSummary = %q, want %q", got, want)
	}
	if got, want := ScheduleSummary(oneShot("rem_y", reminder.NextDueAt, StateActive)), "once at 2026-12-14T12:00:00Z"; got != want {
		t.Errorf("ScheduleSummary(one-shot) = %q, want %q", got, want)
	}
}
