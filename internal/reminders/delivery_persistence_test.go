package reminders

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A reminder that Telegram accepted but whose outcome the store could not
// record stays due. It must back off instead of being sent again on the next
// scheduler pass; after the backoff it is retried (at-least-once: the retry may
// duplicate the message, which is preferred to losing the reminder).
func TestFailedOutcomeWriteAfterSendBacksOff(t *testing.T) {
	storeErr := errors.New("database is locked")
	cases := map[string]struct {
		breakStore func(*storeStub)
		fixStore   func(*storeStub)
	}{
		"store read fails": {
			breakStore: func(s *storeStub) { s.getErr = storeErr },
			fixStore:   func(s *storeStub) { s.getErr = nil },
		},
		"delivery write fails": {
			breakStore: func(s *storeStub) { s.deliveryErr = storeErr },
			fixStore:   func(s *storeStub) { s.deliveryErr = nil },
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			svc, store, _ := raceFixture(t)
			sender := &senderStub{}
			svc.sender = sender
			original := store.items["rem_1"]
			tc.breakStore(store)

			svc.processDue(context.Background())
			if len(sender.sent) != 1 {
				t.Fatalf("sent = %d, want 1", len(sender.sent))
			}
			assertBackedOff(t, svc)
			if got := store.items["rem_1"]; got != original {
				t.Fatalf("a failed write changed the stored reminder: %+v", got)
			}

			// Further passes inside the backoff send nothing.
			for range 3 {
				svc.processDue(context.Background())
			}
			if err := svc.deliverDue(context.Background(), "rem_1"); err != nil {
				t.Fatalf("deliverDue() inside the backoff = %v", err)
			}
			if len(sender.sent) != 1 {
				t.Fatalf("resent inside the backoff: sent = %d", len(sender.sent))
			}

			// Past the backoff, with the store healthy again, the occurrence is
			// retried once and the schedule advances.
			tc.fixStore(store)
			later := updateNow.Add(accessRetryBackoff + time.Second)
			svc.now = func() time.Time { return later }
			svc.processDue(context.Background())
			if len(sender.sent) != 2 {
				t.Fatalf("sent = %d after the backoff, want 2", len(sender.sent))
			}
			if stored := store.items["rem_1"]; !stored.NextDueAt.After(later) || !stored.LastDeliveredAt.Equal(later) {
				t.Fatalf("the retry did not advance the schedule: %+v", stored)
			}
			if _, ok := svc.nextAttempt["rem_1"]; ok {
				t.Fatal("the backoff survived a recorded delivery")
			}
		})
	}
}

// The raced path (the stored reminder changed while it was being sent) records
// only the delivery time; when that write fails the reminder backs off too.
func TestFailedLastDeliveredWriteAfterSendBacksOff(t *testing.T) {
	svc, store, _ := raceFixture(t)
	sender := &senderStub{}
	svc.sender = sender
	changed := store.items["rem_1"]
	changed.Text = "changed elsewhere"
	store.items["rem_1"] = changed
	store.lastDeliveredErr = errors.New("disk I/O error")

	svc.processDue(context.Background())
	svc.processDue(context.Background())

	if len(sender.sent) != 1 {
		t.Fatalf("sent = %d, want 1", len(sender.sent))
	}
	assertBackedOff(t, svc)
}

// A policy denial sends nothing, but a failed write would leave it due and
// re-run the access check in a loop; it backs off as well.
func TestFailedOutcomeWriteAfterPolicyDenialBacksOff(t *testing.T) {
	svc, store, _ := raceFixture(t)
	sender := &senderStub{}
	svc.sender = sender
	checks := 0
	svc.canDeliver = func(context.Context, int64) (bool, error) {
		checks++

		return false, nil
	}
	store.deliveryErr = errors.New("database is locked")

	svc.processDue(context.Background())
	svc.processDue(context.Background())

	if checks != 1 || len(sender.sent) != 0 {
		t.Fatalf("checks = %d, sent = %d, want 1 and 0", checks, len(sender.sent))
	}
	assertBackedOff(t, svc)
}

func assertBackedOff(t *testing.T, svc *Service) {
	t.Helper()

	retryAt, ok := svc.nextAttempt["rem_1"]
	if !ok || !retryAt.Equal(updateNow.Add(accessRetryBackoff)) {
		t.Fatalf("nextAttempt = %v (%v), want a retry after the backoff", retryAt, ok)
	}
	if wait := svc.nextWait(); wait != accessRetryBackoff {
		t.Fatalf("nextWait() = %v, want the backoff %v", wait, accessRetryBackoff)
	}
}
