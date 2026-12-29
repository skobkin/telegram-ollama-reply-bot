package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/provider"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/telegram/adminalert"
)

type operationalFixture struct {
	ops     *operationalAlerts
	alerter *adminalert.Alerter
	sender  *fakeAlertSender
	clock   time.Time
}

func newOperationalFixture(t *testing.T) *operationalFixture {
	t.Helper()

	f := &operationalFixture{sender: &fakeAlertSender{}, clock: time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)}
	alerter, err := adminalert.New(adminalert.Config{
		Sender:   f.sender,
		AdminIDs: []int64{7},
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("adminalert.New: %v", err)
	}
	t.Cleanup(alerter.Close)
	f.alerter = alerter
	f.ops, err = newOperationalAlerts(alerter, func() time.Time { return f.clock })
	if err != nil {
		t.Fatalf("newOperationalAlerts: %v", err)
	}

	return f
}

func (f *operationalFixture) advance(d time.Duration) { f.clock = f.clock.Add(d) }

func (f *operationalFixture) raised(key adminalert.Key) bool {
	info, open := openIncident(f.alerter.Snapshot(), key)

	return open && !info.Resolving
}

func (f *operationalFixture) llm(kind statistics.LLMKind, outcome statistics.LLMOutcome, unavailable bool) {
	f.ops.llmObserver(discardObserver{}).ObserveLLM(statistics.LLMObservation{
		Kind: kind, Outcome: outcome, BackendUnavailable: unavailable,
	})
}

type discardObserver struct{}

func (discardObserver) ObserveLLM(statistics.LLMObservation) bool { return true }

func TestChatFailingNeedsCountAndSpan(t *testing.T) {
	t.Parallel()

	f := newOperationalFixture(t)
	fail := func() { f.llm(statistics.LLMKindChat, statistics.LLMOutcomeFailed, true) }

	// Two failures far apart, then three close together: neither is enough.
	fail()
	f.advance(time.Hour)
	fail()
	if f.raised(alertLLMChatFailing) {
		t.Fatal("raised after two failures")
	}
	f.llm(statistics.LLMKindChat, statistics.LLMOutcomeOK, false)
	for range 3 {
		fail()
		f.advance(2 * time.Minute)
	}
	if f.raised(alertLLMChatFailing) {
		t.Fatal("raised within the span")
	}
	// Other kinds, refusals and neutral failures neither count nor reset.
	f.llm(statistics.LLMKindSummary, statistics.LLMOutcomeOK, false)
	f.llm(statistics.LLMKindImage, statistics.LLMOutcomeOK, false)
	f.llm(statistics.LLMKindChat, statistics.LLMOutcomeFailed, false)
	f.llm(statistics.LLMKindChat, statistics.LLMOutcomeCanceled, false)
	f.advance(10 * time.Minute)
	f.llm(statistics.LLMKindToolTurn, statistics.LLMOutcomeTimeout, true)
	if !f.raised(alertLLMChatFailing) {
		t.Fatal("not raised")
	}

	f.llm(statistics.LLMKindToolTurn, statistics.LLMOutcomeOK, false)
	if f.raised(alertLLMChatFailing) {
		t.Fatal("not resolved by the first success")
	}
}

// failApart reports count failures of part, step apart.
func (f *operationalFixture) failApart(part string, count int, step time.Duration) {
	for i := range count {
		if i > 0 {
			f.advance(step)
		}
		f.ops.database(context.Background(), part, errors.New("disk full"))
	}
}

func TestDatabaseFailingTracksParts(t *testing.T) {
	t.Parallel()

	f := newOperationalFixture(t)
	ctx := context.Background()

	f.failApart("chat_catalog", 1, 0)
	f.advance(10 * time.Minute)
	if f.raised(alertDatabaseFailing) {
		t.Fatal("one failed write opened the incident")
	}
	// Another part succeeding does not reset a part that failed just now.
	f.ops.database(ctx, "statistics:llm", nil)
	f.failApart("chat_catalog", 2, 3*time.Minute)
	if !f.raised(alertDatabaseFailing) {
		t.Fatal("not raised")
	}

	f.failApart("access_check", 1, 0)
	f.ops.database(ctx, "chat_catalog", nil)
	if !f.raised(alertDatabaseFailing) {
		t.Fatal("resolved while a part is failing")
	}
	f.ops.database(ctx, "access_check", nil)
	if f.raised(alertDatabaseFailing) {
		t.Fatal("not resolved")
	}
}

// A part that stopped running cannot keep the incident open: a later success
// elsewhere drops failures older than 15 minutes.
func TestDatabaseForgetsStalePartsOnSuccess(t *testing.T) {
	t.Parallel()

	t.Run("one old failure", func(t *testing.T) {
		t.Parallel()

		f := newOperationalFixture(t)
		f.failApart(databasePartReminderStore, 1, 0)
		f.advance(14 * 24 * time.Hour)
		f.failApart("chat_catalog", 4, 2*time.Minute)
		if !f.raised(alertDatabaseFailing) {
			t.Fatal("not raised")
		}
		f.ops.database(context.Background(), "chat_catalog", nil)
		if f.raised(alertDatabaseFailing) {
			t.Fatal("the old failure kept the incident open")
		}
	})

	t.Run("the part that opened it never runs again", func(t *testing.T) {
		t.Parallel()

		f := newOperationalFixture(t)
		f.failApart(databasePartReminderStore, 3, 5*time.Minute)
		f.advance(15 * time.Minute)
		f.ops.database(context.Background(), "chat_catalog", nil)
		if !f.raised(alertDatabaseFailing) {
			t.Fatal("resolved while the failure was recent")
		}
		f.advance(time.Second)
		f.ops.database(context.Background(), "chat_catalog", nil)
		if f.raised(alertDatabaseFailing) {
			t.Fatal("not resolved")
		}
	})
}

// Failures close together are one: the alert needs three separate ones.
// The access check only reads, which works on a full disk: it must not close an
// incident about failing writes, however long ago the last one was tried.
func TestDatabaseReadDoesNotForgetFailedWrites(t *testing.T) {
	t.Parallel()

	f := newOperationalFixture(t)
	ctx := context.Background()

	f.failApart("chat_catalog", 3, 3*time.Minute)
	f.advance(time.Hour)
	f.ops.database(ctx, databasePartAccessCheck, nil)
	if !f.raised(alertDatabaseFailing) {
		t.Fatal("a successful read resolved failing writes")
	}
	f.ops.database(ctx, databasePartReminderStore, nil)
	if f.raised(alertDatabaseFailing) {
		t.Fatal("a successful write did not resolve")
	}
}

func TestFailuresCloseTogetherCountOnce(t *testing.T) {
	t.Parallel()

	f := newOperationalFixture(t)
	fail := func() { f.llm(statistics.LLMKindChat, statistics.LLMOutcomeTimeout, true) }

	fail()
	f.advance(9 * time.Hour)
	fail()
	f.advance(5 * time.Second)
	fail()
	f.advance(time.Minute)
	fail()
	if f.raised(alertLLMChatFailing) {
		t.Fatal("raised by failures close together")
	}
	f.advance(time.Minute)
	fail()
	if !f.raised(alertLLMChatFailing) {
		t.Fatal("not raised by the third separate failure")
	}
}

func TestDatabaseIgnoresCancellation(t *testing.T) {
	t.Parallel()

	f := newOperationalFixture(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for range 5 {
		f.ops.database(context.Background(), "access_check", context.Canceled)
		f.ops.database(cancelled, "access_check", errors.New("interrupted"))
		f.advance(time.Hour)
	}
	if f.raised(alertDatabaseFailing) {
		t.Fatal("cancellation raised the incident")
	}
}

type failingReminderStore struct {
	reminders.Store
	err error
}

func (s *failingReminderStore) CancelReminder(context.Context, string) error { return s.err }

func (s *failingReminderStore) GetReminder(context.Context, string) (reminders.Reminder, bool, error) {
	return reminders.Reminder{}, false, s.err
}

func TestReminderStoreFeedsDatabaseFailing(t *testing.T) {
	t.Parallel()

	f := newOperationalFixture(t)
	inner := &failingReminderStore{err: errors.New("database is locked")}
	store := f.ops.reminderStore(inner)
	ctx := context.Background()

	_, _, _ = store.GetReminder(ctx, "rem")
	f.advance(10 * time.Minute)
	_ = store.CancelReminder(ctx, "rem")
	f.advance(2 * time.Minute)
	_ = store.CancelReminder(ctx, "rem")
	if !f.raised(alertDatabaseFailing) {
		t.Fatal("not raised")
	}
	// A read that works says nothing about writes.
	inner.err = nil
	_, _, _ = store.GetReminder(ctx, "rem")
	if !f.raised(alertDatabaseFailing) {
		t.Fatal("resolved by a read")
	}
	// The database answered, so a missing item is a success.
	inner.err = reminders.ErrReminderNotFound
	_ = store.CancelReminder(ctx, "rem")
	if f.raised(alertDatabaseFailing) {
		t.Fatal("not resolved")
	}
}

func TestSearchRejection(t *testing.T) {
	t.Parallel()

	f := newOperationalFixture(t)
	rejected := provider.NewError("a", provider.ErrorKindCreditsExhausted)
	both := []string{"a", "b"}

	f.ops.searchOutcome(both, "a", provider.NewError("a", provider.ErrorKindUpstreamUnavailable))
	if f.raised(alertSearchRejected) {
		t.Fatal("a transient error raised it")
	}
	f.ops.searchOutcome(both, "a", rejected)
	f.ops.searchOutcome(both, "b", nil)
	f.ops.searchOutcome(both, "a", errors.New("timeout"))
	if !f.raised(alertSearchRejected) {
		t.Fatal("not open")
	}
	f.ops.searchOutcome(both, "a", nil)
	if f.raised(alertSearchRejected) {
		t.Fatal("not resolved by its success")
	}

	f.ops.searchOutcome(both, "a", rejected)
	f.ops.searchOutcome([]string{"b"}, "b", errors.New("timeout"))
	if f.raised(alertSearchRejected) {
		t.Fatal("not resolved once the provider is no longer selected")
	}
}

// A boot rejection and a runtime one are told apart, so neither hides the
// other.
func TestSearchRejectedAtBootStaysOpen(t *testing.T) {
	t.Parallel()

	f := newOperationalFixture(t)
	f.ops.searchRejectedAtBoot(0)
	if f.raised(alertSearchRejectedAtBoot) {
		t.Fatal("raised without a rejection")
	}
	f.ops.searchRejectedAtBoot(1)
	if f.raised(alertSearchRejected) {
		t.Fatal("a boot rejection used the runtime key")
	}
	f.ops.searchOutcome([]string{"b"}, "b", provider.NewError("b", provider.ErrorKindAuthFailed))
	if !f.raised(alertSearchRejected) {
		t.Fatal("the runtime rejection is hidden")
	}
	f.ops.searchOutcome([]string{"b"}, "b", nil)
	if f.raised(alertSearchRejected) || !f.raised(alertSearchRejectedAtBoot) {
		t.Fatal("want only the boot rejection, which lasts until the restart")
	}
}

func TestReminderAlerts(t *testing.T) {
	t.Parallel()

	f := newOperationalFixture(t)
	f.ops.reminderDeliveryRejected()
	f.ops.reminderDeliveryRejected()
	f.ops.schedulerStopped()

	if got := f.alerter.Snapshot().Counters.Events; got != 2 {
		t.Fatalf("events = %d", got)
	}
	if !f.raised(alertSchedulerStopped) {
		t.Fatal("scheduler incident not raised")
	}
	f.alerter.Close()
	sent := strings.Join(f.sender.sent(), "\n---\n")
	if !strings.Contains(sent, reminderRejectedTitle) || !strings.Contains(sent, schedulerStoppedTitle) {
		t.Fatalf("sent:\n%s", sent)
	}
}

func TestOperationalAlertsAreQuietDuringShutdown(t *testing.T) {
	t.Parallel()

	f := newOperationalFixture(t)
	f.ops.beginShutdown()

	for range 5 {
		f.llm(statistics.LLMKindChat, statistics.LLMOutcomeFailed, true)
		f.ops.database(context.Background(), "chat_catalog", errors.New("closed"))
		f.advance(time.Hour)
	}
	f.ops.reminderDeliveryRejected()
	f.ops.schedulerStopped()
	f.ops.searchRejectedAtBoot(1)
	f.ops.searchOutcome([]string{"a"}, "a", provider.NewError("a", provider.ErrorKindAuthFailed))

	snapshot := f.alerter.Snapshot()
	if len(snapshot.Open) != 0 || snapshot.Counters.Events != 0 || snapshot.Counters.Raised != 0 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}
