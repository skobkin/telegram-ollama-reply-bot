package reminders

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A stalled send holds the write lock; update and remove must give up when their
// own context ends instead of waiting for it, and must leave the reminder as it
// was.
func TestUpdateAndRemoveStopWaitingWhenContextEnds(t *testing.T) {
	svc, store, sender := raceFixture(t)
	original := store.items["rem_1"]
	finish := startDelivery(t, svc, sender)

	ctx, cancel := context.WithCancel(context.Background())
	errs := make(chan error, 2)
	go func() {
		_, err := svc.UpdateReminder(ctx, updateScope(), 7, "rem_1", UpdateRequest{Text: strPtr("new text")})
		errs <- err
	}()
	go func() {
		_, err := svc.RemoveReminder(ctx, updateScope(), 7, "rem_1")
		errs <- err
	}()
	cancel()

	for range 2 {
		err := <-errs
		if !errors.Is(err, ErrReminderBusy) || !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want ErrReminderBusy wrapping context.Canceled", err)
		}
	}
	if store.items["rem_1"] != original || svc.reminders["rem_1"] != original {
		t.Fatalf("a call that gave up changed the reminder: store %+v memory %+v", store.items["rem_1"], svc.reminders["rem_1"])
	}

	finish()
}

func TestUpdateAndRemoveWithExpiredDeadlineReportBusy(t *testing.T) {
	svc, _, sender := raceFixture(t)
	finish := startDelivery(t, svc, sender)
	defer finish()

	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()

	if _, err := svc.UpdateReminder(ctx, updateScope(), 7, "rem_1", UpdateRequest{Text: strPtr("x")}); !errors.Is(err, ErrReminderBusy) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("UpdateReminder() error = %v", err)
	}
	if _, err := svc.RemoveReminder(ctx, updateScope(), 7, "rem_1"); !errors.Is(err, ErrReminderBusy) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RemoveReminder() error = %v", err)
	}
}

// A send that outlives the delivery timeout is a failed delivery: the schedule
// does not advance, the lock is released, and the reminder is retried after the
// backoff.
func TestSendTimeoutKeepsOccurrenceAndRetriesLater(t *testing.T) {
	svc, store, sender := raceFixture(t)
	svc.deliveryTimeout = time.Millisecond
	original := store.items["rem_1"]

	svc.processDue(context.Background())
	<-sender.started

	if got := store.items["rem_1"]; got != original {
		t.Fatalf("a timed-out send changed the stored reminder: %+v", got)
	}
	if got := svc.reminders["rem_1"]; got != original {
		t.Fatalf("a timed-out send changed the scheduled reminder: %+v", got)
	}
	retryAt, ok := svc.nextAttempt["rem_1"]
	if !ok || !retryAt.Equal(updateNow.Add(accessRetryBackoff)) {
		t.Fatalf("nextAttempt = %v (%v), want a retry after the backoff", retryAt, ok)
	}
	select {
	case svc.writeSem <- struct{}{}:
		svc.unlockWrite()
	default:
		t.Fatal("the write lock was not released after the timeout")
	}

	// Still inside the backoff: nothing is sent.
	retry := &senderStub{}
	svc.sender = retry
	svc.processDue(context.Background())
	if len(retry.sent) != 0 {
		t.Fatalf("retried inside the backoff: %v", retry.sent)
	}

	// Past the backoff the occurrence is delivered and the schedule advances.
	later := updateNow.Add(accessRetryBackoff + time.Second)
	svc.now = func() time.Time { return later }
	svc.processDue(context.Background())
	if len(retry.sent) != 1 {
		t.Fatalf("sent = %d after the backoff, want 1", len(retry.sent))
	}
	stored := store.items["rem_1"]
	if stored.State != StateActive || !stored.NextDueAt.After(later) || !stored.LastDeliveredAt.Equal(later) {
		t.Fatalf("the retried delivery did not advance the schedule: %+v", stored)
	}
	if _, ok := svc.nextAttempt["rem_1"]; ok {
		t.Fatal("the backoff survived a successful delivery")
	}
}

// A send that ends because the service itself is shutting down is not a
// transient failure to back off from.
func TestSendCancelledByShutdownDoesNotBackOff(t *testing.T) {
	svc, store, sender := raceFixture(t)
	original := store.items["rem_1"]

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.deliverDue(ctx, "rem_1") }()
	<-sender.started
	cancel()

	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("deliverDue() error = %v, want context.Canceled", err)
	}
	if _, ok := svc.nextAttempt["rem_1"]; ok {
		t.Fatal("a shutdown must not back the reminder off")
	}
	if store.items["rem_1"] != original {
		t.Fatalf("an interrupted send changed the stored reminder: %+v", store.items["rem_1"])
	}
}

// A send that fails at once (a chat that rejects the bot, a Telegram outage)
// keeps the occurrence pending and backs the reminder off, so the scheduler
// sleeps until the retry instead of resending in a tight loop.
func TestFailedSendBacksOffInsteadOfSpinning(t *testing.T) {
	svc, store, _ := raceFixture(t)
	svc.sender = &configurableSender{err: errors.New("Forbidden: bot was kicked")}
	original := store.items["rem_1"]

	svc.processDue(context.Background())

	if got := store.items["rem_1"]; got != original {
		t.Fatalf("a failed send changed the stored reminder: %+v", got)
	}
	retryAt, ok := svc.nextAttempt["rem_1"]
	if !ok || !retryAt.Equal(updateNow.Add(accessRetryBackoff)) {
		t.Fatalf("nextAttempt = %v (%v), want a retry after the backoff", retryAt, ok)
	}
	if wait := svc.nextWait(); wait != accessRetryBackoff {
		t.Fatalf("nextWait() = %v, want the backoff %v", wait, accessRetryBackoff)
	}
}
