package adminalert

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// keyC is a third incident key.
const keyC Key = "test.c"

// hookCall is one OnUndelivered or OnReminder call.
type hookCall struct {
	key Key
	at  time.Time
	age time.Duration // OnReminder only
}

// hookLog records hook calls; its methods never block on anything the test
// holds.
type hookLog struct {
	mu    sync.Mutex
	calls []hookCall
}

func (h *hookLog) undelivered(key Key) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, hookCall{key: key, at: time.Now()})
}

func (h *hookLog) reminder(key Key, age time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, hookCall{key: key, at: time.Now(), age: age})
}

func (h *hookLog) all() []hookCall {
	h.mu.Lock()
	defer h.mu.Unlock()

	return append([]hookCall(nil), h.calls...)
}

func alwaysFail(int64, int, string) (bool, error) { return false, errTransport }

func TestUndeliveredAfterBound(t *testing.T) {
	t.Run("every send fails", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeSender()
			f.setRespond(alwaysFail)
			var h hookLog
			a, logs := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}, OnUndelivered: h.undelivered},
				incidentSpec(keyA, "Store down"))
			t0 := time.Now()
			a.Raise(keyA, Fields{})

			sleepWait(undeliveredAfter - time.Second)
			if calls := h.all(); len(calls) != 0 {
				t.Fatalf("OnUndelivered at %v, before the bound", calls[0].at.Sub(t0))
			}
			sleepWait(time.Second)
			calls := h.all()
			if len(calls) != 1 || calls[0].key != keyA || !calls[0].at.Equal(t0.Add(undeliveredAfter)) {
				t.Fatalf("OnUndelivered calls = %v, want one for %s at +%v", calls, keyA, undeliveredAfter)
			}
			sleepWait(time.Hour)
			if n := len(h.all()); n != 1 {
				t.Fatalf("%d OnUndelivered calls after an hour, want 1", n)
			}
			if got := a.Snapshot().Counters.Undelivered; got != 1 {
				t.Fatalf("Undelivered counter = %d, want 1", got)
			}
			recs := logs.withMsg(t, "alert undelivered")
			if len(recs) != 1 || recs[0]["level"] != "ERROR" || recs[0]["key"] != string(keyA) {
				t.Fatalf("undelivered logs = %v, want one ERROR for %s", recs, keyA)
			}
		})
	})
	t.Run("a blip that recovers never fires", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeSender()
			var failing atomic.Bool
			failing.Store(true)
			f.setRespond(failWhile(&failing))
			var h hookLog
			a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}, OnUndelivered: h.undelivered},
				incidentSpec(keyA, "Store down"))
			a.Raise(keyA, Fields{})
			sleepWait(2 * time.Minute)
			failing.Store(false)
			sleepWait(time.Hour)
			if n := len(f.delivered(7)) + len(f.delivered(9)); n != 2 {
				t.Fatalf("%d delivered, want the open to both", n)
			}
			if calls := h.all(); len(calls) != 0 {
				t.Fatalf("OnUndelivered calls = %v, want none", calls)
			}
			if got := a.Snapshot().Counters.Undelivered; got != 0 {
				t.Fatalf("Undelivered counter = %d, want 0", got)
			}
		})
	})
	t.Run("a new version restarts the bound", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeSender()
			f.setRespond(alwaysFail)
			var h hookLog
			a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7}, OnUndelivered: h.undelivered},
				eventSpec(keyE, "Restarted"))
			t0 := time.Now()
			a.Notify(keyE)
			sleepWait(3 * time.Minute)
			a.Notify(keyE) // no cooldown: a new version, wanted at +3m
			sleepWait(time.Hour)
			calls := h.all()
			if len(calls) != 1 || !calls[0].at.Equal(t0.Add(3*time.Minute+undeliveredAfter)) {
				t.Fatalf("OnUndelivered calls = %v, want one at +%v", calls, 3*time.Minute+undeliveredAfter)
			}
		})
	})
}

func TestUndeliveredWhenAllRefused(t *testing.T) {
	t.Run("both refuse", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeSender()
			f.setRespond(func(int64, int, string) (bool, error) { return false, errRefused() })
			var h hookLog
			a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}, OnUndelivered: h.undelivered},
				incidentSpec(keyA, "Store down"))
			t0 := time.Now()
			a.Raise(keyA, Fields{})
			synctest.Wait()
			calls := h.all()
			if len(calls) != 1 || calls[0].key != keyA || !calls[0].at.Equal(t0) {
				t.Fatalf("OnUndelivered calls = %v, want one for %s at once", calls, keyA)
			}
			sleepWait(time.Hour) // refusals are retried every 10 minutes
			if n := len(h.all()); n != 1 {
				t.Fatalf("%d OnUndelivered calls after an hour, want 1", n)
			}
			if n := len(f.callsTo(9)); n < 2 {
				t.Fatalf("%d attempts to a refusing admin, want the retries", n)
			}
		})
	})
	t.Run("one refuses", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeSender()
			f.setRespond(func(chatID int64, _ int, _ string) (bool, error) {
				if chatID == 9 {
					return false, errRefused()
				}

				return false, nil
			})
			var h hookLog
			a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}, OnUndelivered: h.undelivered},
				incidentSpec(keyA, "Store down"))
			a.Raise(keyA, Fields{})
			sleepWait(time.Hour)
			if calls := h.all(); len(calls) != 0 {
				t.Fatalf("OnUndelivered calls = %v, want none: admin 7 has the open", calls)
			}
		})
	})
}

func TestUndeliveredNeverWithoutRecipients(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		var h hookLog
		a, logs := startAlerter(t, f, Config{AdminIDs: []int64{0, -1}, OnUndelivered: h.undelivered},
			incidentSpec(keyA, "Store down"), eventSpec(keyE, "Restarted"))
		a.Raise(keyA, Fields{})
		a.Notify(keyE)
		sleepWait(time.Hour)
		if calls := h.all(); len(calls) != 0 {
			t.Fatalf("OnUndelivered calls = %v, want none without recipients", calls)
		}
		if got := a.Snapshot().Counters.Undelivered; got != 0 {
			t.Fatalf("Undelivered counter = %d, want 0", got)
		}
		if recs := logs.withMsg(t, "alert undelivered"); len(recs) != 0 {
			t.Fatalf("undelivered logs = %v, want none", recs)
		}
		if n := len(f.all()); n != 0 {
			t.Fatalf("%d sends without recipients", n)
		}
	})
}

func TestOnReminderHookWithoutRecipients(t *testing.T) {
	t.Run("since the raise", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var h hookLog
			a, logs := startAlerter(t, newFakeSender(), Config{OnReminder: h.reminder}, incidentSpec(keyA, "Store down"))
			t0 := time.Now()
			a.Raise(keyA, Fields{})
			sleepWait(6*time.Hour - time.Second)
			if calls := h.all(); len(calls) != 0 {
				t.Fatalf("OnReminder calls = %v before 6h", calls)
			}
			sleepWait(time.Second)
			calls := h.all()
			if len(calls) != 1 || calls[0].key != keyA || !calls[0].at.Equal(t0.Add(6*time.Hour)) || calls[0].age != 6*time.Hour {
				t.Fatalf("OnReminder calls = %v, want one for %s at 6h with age 6h", calls, keyA)
			}
			recs := logs.withMsg(t, "alert reminder")
			if len(recs) != 1 || recs[0]["key"] != string(keyA) || recs[0]["age"] != float64(6*time.Hour) {
				t.Fatalf("reminder logs = %v, want one with age 6h", recs)
			}
		})
	})
	t.Run("age counts from Fields.Since", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var h hookLog
			a, _ := startAlerter(t, newFakeSender(), Config{OnReminder: h.reminder}, incidentSpec(keyA, "Store down"))
			t0 := time.Now()
			a.Raise(keyA, Fields{Since: t0.Add(-2 * time.Hour)})
			sleepWait(4 * time.Hour)
			sleepWait(24 * time.Hour)
			calls := h.all()
			want := []hookCall{
				{key: keyA, at: t0.Add(4 * time.Hour), age: 6 * time.Hour},
				{key: keyA, at: t0.Add(28 * time.Hour), age: 30 * time.Hour},
			}
			if len(calls) != len(want) {
				t.Fatalf("OnReminder calls = %v, want %v", calls, want)
			}
			for i, c := range calls {
				if c.key != want[i].key || !c.at.Equal(want[i].at) || c.age != want[i].age {
					t.Fatalf("OnReminder call %d = %v, want %v", i, c, want[i])
				}
			}
		})
	})
}

func TestCloseDrainsDueOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		// The first send to each chat takes a second.
		f.setRespond(func(_ int64, n int, _ string) (bool, error) {
			if n == 0 {
				time.Sleep(time.Second)
			}

			return false, nil
		})
		inGrace := incidentSpec(keyB, "Cache down")
		inGrace.Grace = 2 * time.Minute
		// keyC and keyE are registered, so the calls after Close would send if
		// Close did not make them no-ops.
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}}, incidentSpec(keyA, "Store down"), inGrace,
			incidentSpec(keyC, "Queue down"), eventSpec(keyE, "Restarted"))
		a.Raise(keyB, Fields{})
		a.Raise(keyA, Fields{})
		synctest.Wait() // the worker is sending the open to 7

		start := time.Now()
		a.Close()
		if d := time.Since(start); d != 2*time.Second {
			t.Fatalf("Close took %v, want 2s: both sends of the due open", d)
		}
		for _, admin := range []int64{7, 9} {
			if got := f.delivered(admin); len(got) != 1 {
				t.Fatalf("admin %d got %d messages during Close, want the open", admin, len(got))
			}
		}

		a.Close()
		a.Resolve(keyA)
		a.Raise(keyC, Fields{})
		a.Notify(keyE)
		sleepWait(time.Hour)
		if n := len(f.all()); n != 2 {
			t.Fatalf("%d sends, want 2: nothing after Close", n)
		}
		s := a.Snapshot()
		if len(s.Open) != 2 || s.Open[0].Key != keyA || s.Open[0].Resolving || s.Open[1].Key != keyB {
			t.Fatalf("Snapshot after Close = %+v, want both incidents open, unchanged", s.Open)
		}
	})
}

func TestCloseDuringBackoffWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		f.setRespond(alwaysFail)
		a, logs := startAlerter(t, f, Config{AdminIDs: []int64{7}}, incidentSpec(keyA, "Store down"))
		a.Raise(keyA, Fields{})
		synctest.Wait() // one failed attempt; the next waits 30s
		a.Resolve(keyA) // the hold would run past Close

		start := time.Now()
		a.Close()
		if d := time.Since(start); d != 0 {
			t.Fatalf("Close took %v, want 0: it must not wait for the backoff", d)
		}
		sleepWait(time.Hour)
		// Close completes the hold; nobody received the open, so nobody is
		// owed a resolved message.
		if n := len(f.all()); n != 1 {
			t.Fatalf("%d attempts, want 1", n)
		}
		if s := a.Snapshot(); len(s.Open) != 0 || s.Counters.Resolved != 1 {
			t.Fatalf("Snapshot after Close = %+v, want the incident ended by Close", s)
		}
		if recs := logs.withMsg(t, "alert resolved"); len(recs) != 1 {
			t.Fatalf("alert resolved logs = %v, want one, at Close", recs)
		}
	})
}

// TestCloseCompletesHold: Close treats a running hold as complete, so the
// resolved message owed to an administrator goes out during the drain; an
// incident still raised at Close is left alone.
func TestCloseCompletesHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		a, logs := startAlerter(t, f, Config{AdminIDs: []int64{7}}, incidentSpec(keyA, "Store down"))
		start := time.Now()
		a.Raise(keyA, Fields{})
		synctest.Wait() // the open is delivered
		a.Resolve(keyA)
		sleepWait(30 * time.Second) // 30s into the 2m hold

		a.Close()
		got := f.delivered(7)
		want := []string{renderOpen(incidentSpec(keyA, "Store down"), start), "✅ Resolved: Store down\n\nLasted less than a minute."}
		if !slices.Equal(got, want) {
			t.Fatalf("delivered = %q, want %q: the resolved message is sent during Close", got, want)
		}
		if s := a.Snapshot(); len(s.Open) != 0 || s.Counters.Resolved != 1 {
			t.Fatalf("Snapshot after Close = %+v, want the incident ended", s)
		}
		if recs := logs.withMsg(t, "alert resolved"); len(recs) != 1 {
			t.Fatalf("alert resolved logs = %v, want one", recs)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7}}, incidentSpec(keyA, "Store down"))
		a.Raise(keyA, Fields{})
		synctest.Wait() // the open is delivered

		a.Close()
		sleepWait(time.Hour)
		if n := len(f.all()); n != 1 {
			t.Fatalf("%d sends, want only the open: a raised incident is left alone at Close", n)
		}
		if s := a.Snapshot(); len(s.Open) != 1 || s.Open[0].Resolving || s.Counters.Resolved != 0 {
			t.Fatalf("Snapshot after Close = %+v, want the incident still raised", s)
		}
	})
}

// TestNoSecondResolvedWithZeroHold: a resolved message in flight while a
// second incident opens and ends with no hold; the administrator, settled by
// the first resolved, never received the second open and gets no second
// resolved.
func TestNoSecondResolvedWithZeroHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		// The second send (the first resolved) takes five seconds.
		f.setRespond(func(_ int64, n int, _ string) (bool, error) {
			if n == 1 {
				time.Sleep(5 * time.Second)
			}

			return false, nil
		})
		spec := incidentSpec(keyA, "Store down")
		spec.ResolveHold = 0
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7}}, spec)
		a.Raise(keyA, Fields{})
		synctest.Wait() // the open is delivered
		a.Resolve(keyA)
		synctest.Wait() // the resolved is in flight
		a.Raise(keyA, Fields{})
		a.Resolve(keyA)
		sleepWait(time.Hour)

		got := f.delivered(7)
		if len(got) != 2 || !strings.HasPrefix(got[0], "⚠️ Store down") || !strings.HasPrefix(got[1], "✅ Resolved") {
			t.Fatalf("delivered = %q, want the open and one resolved", got)
		}
	})
}

func TestCloseAbortsHangingSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		// 7 answers after a second; 9 hangs until its context ends.
		f.setRespond(func(chatID int64, _ int, _ string) (bool, error) {
			if chatID == 9 {
				return true, nil
			}
			time.Sleep(time.Second)

			return false, nil
		})
		var h hookLog
		a, logs := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}, OnUndelivered: h.undelivered},
			incidentSpec(keyA, "Store down"))
		a.Raise(keyA, Fields{})
		synctest.Wait()

		start := time.Now()
		a.Close()
		if d := time.Since(start); d > closeDrain+sendTimeout {
			t.Fatalf("Close took %v, want at most %v", d, closeDrain+sendTimeout)
		}
		calls := f.callsTo(9)
		if len(calls) != 1 || !calls[0].done || calls[0].err == nil {
			t.Fatalf("calls to 9 = %+v, want one aborted send", calls)
		}
		sleepWait(time.Hour)
		c := a.Snapshot().Counters
		if c.Sent != 1 || c.SendFailures != 0 || c.Undelivered != 0 {
			t.Fatalf("counters = %+v, want 1 sent, no failure, nothing undelivered", c)
		}
		if got := h.all(); len(got) != 0 {
			t.Fatalf("OnUndelivered calls = %v, want none", got)
		}
		if failed := logs.withMsg(t, "alert delivery failed"); len(failed) != 0 {
			t.Fatalf("aborted send logged as a failure: %v", failed)
		}
	})
}

func TestSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		// 9 refuses everything; nobody accepts the open of B, told apart by
		// its hint (the still-open line of a resolved message names B too).
		f.setRespond(func(chatID int64, _ int, text string) (bool, error) {
			if chatID == 9 || strings.Contains(text, "CACHE-HINT") {
				return false, errRefused()
			}

			return false, nil
		})
		inGrace := incidentSpec(keyC, "Queue down")
		inGrace.Grace = 2 * time.Minute
		refused := incidentSpec(keyB, "Cache down")
		refused.Hint = "CACHE-HINT"
		// Registered out of order: Open is sorted by key.
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}},
			inGrace, refused, eventSpec(keyE, "Restarted"), incidentSpec(keyA, "Store down"))
		t0 := time.Now()
		a.Raise(keyC, Fields{})
		a.Raise(keyA, Fields{})
		a.Raise(keyB, Fields{})
		synctest.Wait() // A: 7 ok, 9 refused; B: both refused
		a.Notify(keyE)
		synctest.Wait() // 7 ok, 9 refused
		a.Notify(keyE)
		synctest.Wait() // a new version: 7 ok, 9 refused
		a.Resolve(keyA)

		s := a.Snapshot()
		wantOpen := []IncidentInfo{
			{Key: keyA, Since: t0, Notified: true, Resolving: true},
			{Key: keyB, Since: t0},
			{Key: keyC, Since: t0},
		}
		if !sameOpen(s.Open, wantOpen) {
			t.Fatalf("Open = %+v\nwant %+v", s.Open, wantOpen)
		}
		want := Counters{Raised: 3, Events: 2, Sent: 3, SendFailures: 5, Undelivered: 1}
		if s.Counters != want {
			t.Fatalf("Counters = %+v, want %+v", s.Counters, want)
		}

		// The hold of A and the grace of C end together: the resolved goes to 7,
		// the open of C to 7 (and is refused by 9).
		sleepWait(DefaultResolveHold)
		s = a.Snapshot()
		wantOpen = []IncidentInfo{
			{Key: keyB, Since: t0},
			{Key: keyC, Since: t0, Notified: true},
		}
		if !sameOpen(s.Open, wantOpen) {
			t.Fatalf("Open = %+v\nwant %+v", s.Open, wantOpen)
		}
		want = Counters{Raised: 3, Resolved: 1, Events: 2, Sent: 5, SendFailures: 6, Undelivered: 1}
		if s.Counters != want {
			t.Fatalf("Counters = %+v, want %+v", s.Counters, want)
		}
	})
}

// sameOpen compares incident lists, times by Equal.
func sameOpen(got, want []IncidentInfo) bool {
	if len(got) != len(want) {
		return false
	}
	for i, g := range got {
		w := want[i]
		if g.Key != w.Key || !g.Since.Equal(w.Since) || g.Notified != w.Notified || g.Resolving != w.Resolving {
			return false
		}
	}

	return true
}

// TestUndeliveredProbe: at the 5-minute bound one attempt is made at once,
// even inside the shared transport backoff, and the version is reported only
// if nobody has it after that attempt (ruling I1).
func TestUndeliveredProbe(t *testing.T) {
	t.Run("a 4-minute outage is delivered at the bound", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeSender()
			var failing atomic.Bool
			failing.Store(true)
			f.setRespond(failWhile(&failing))
			var h hookLog
			a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}, OnUndelivered: h.undelivered},
				incidentSpec(keyA, "Store down"))
			t0 := time.Now()
			a.Raise(keyA, Fields{})
			sleepWait(4 * time.Minute) // attempts at 0, 30s, 1m30s, 3m30s failed
			failing.Store(false)
			sleepWait(undeliveredAfter - 4*time.Minute - time.Second)
			if n := len(f.delivered(7)) + len(f.delivered(9)); n != 0 {
				t.Fatalf("%d delivered before the bound, want none (the backoff runs to 7m30s)", n)
			}
			sleepWait(time.Second)
			for _, admin := range []int64{7, 9} {
				calls := f.callsTo(admin)
				last := calls[len(calls)-1]
				if len(f.delivered(admin)) != 1 || !last.at.Equal(t0.Add(undeliveredAfter)) {
					t.Fatalf("admin %d: delivered %d, last attempt at +%v; want the open at the bound",
						admin, len(f.delivered(admin)), last.at.Sub(t0))
				}
			}
			sleepWait(time.Hour)
			if calls := h.all(); len(calls) != 0 {
				t.Fatalf("OnUndelivered calls = %v, want none", calls)
			}
		})
	})
	t.Run("an outage past the probe reports right after it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeSender()
			f.setRespond(alwaysFail)
			var h hookLog
			a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}, OnUndelivered: h.undelivered},
				incidentSpec(keyA, "Store down"), incidentSpec(keyB, "Cache down"))
			t0 := time.Now()
			a.Raise(keyA, Fields{})
			a.Raise(keyB, Fields{})
			sleepWait(undeliveredAfter)
			var probes int
			for _, c := range f.all() {
				if c.at.Equal(t0.Add(undeliveredAfter)) {
					probes++
				}
			}
			if probes != 1 {
				t.Fatalf("%d attempts at the bound, want one probe", probes)
			}
			// The failed probe answers for both keys.
			calls := h.all()
			if len(calls) != 2 || !calls[0].at.Equal(t0.Add(undeliveredAfter)) || !calls[1].at.Equal(t0.Add(undeliveredAfter)) {
				t.Fatalf("OnUndelivered calls = %v, want A and B right after the probe", calls)
			}
			sleepWait(time.Hour)
			if n := len(h.all()); n != 2 {
				t.Fatalf("%d OnUndelivered calls after an hour, want 2", n)
			}
		})
	})
	t.Run("never reported before an attempt", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeSender()
			// Rate limited for 10 minutes, twice; the third attempt succeeds.
			f.setRespond(func(_ int64, n int, _ string) (bool, error) {
				if n < 2 {
					return false, apiErr(429, "Too Many Requests", 600)
				}

				return false, nil
			})
			var (
				h        hookLog
				mu       sync.Mutex
				attempts []int // attempts made when each hook call came
			)
			onUndelivered := func(k Key) {
				n := len(f.all())
				mu.Lock()
				attempts = append(attempts, n)
				mu.Unlock()
				h.undelivered(k)
			}
			a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7}, OnUndelivered: onUndelivered},
				incidentSpec(keyA, "Store down"))
			t0 := time.Now()
			a.Raise(keyA, Fields{})
			sleepWait(time.Hour)
			calls := f.callsTo(7)
			if len(calls) != 3 || !calls[1].at.Equal(t0.Add(10*time.Minute)) || !calls[2].at.Equal(t0.Add(20*time.Minute)) ||
				len(f.delivered(7)) != 1 {
				t.Fatalf("%d attempts, want them at 0, +10m and +20m, the last delivered", len(calls))
			}
			// No attempt was possible at the bound (+5m): the report waits for
			// the attempt at +10m and follows it.
			got := h.all()
			mu.Lock()
			defer mu.Unlock()
			if len(got) != 1 || !got[0].at.Equal(t0.Add(10*time.Minute)) || attempts[0] != 2 {
				t.Fatalf("OnUndelivered calls = %v after %v attempts, want one right after the attempt at +10m",
					got, attempts)
			}
		})
	})
}

// TestHooksCalledWithoutLock: OnUndelivered and OnReminder run outside the
// alerter's lock.
func TestHooksCalledWithoutLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		f.setRespond(func(int64, int, string) (bool, error) { return false, errRefused() })
		var (
			h      hookLog
			a      *Alerter
			mu     sync.Mutex
			locked []string
		)
		check := func(name string) {
			if a.mu.TryLock() {
				a.mu.Unlock()

				return
			}
			mu.Lock()
			defer mu.Unlock()
			locked = append(locked, name)
		}
		a, _ = startAlerter(t, f, Config{
			AdminIDs:      []int64{7},
			OnUndelivered: func(k Key) { check("OnUndelivered"); h.undelivered(k) },
			OnReminder:    func(k Key, age time.Duration) { check("OnReminder"); h.reminder(k, age) },
		}, incidentSpec(keyA, "Store down"))
		a.Raise(keyA, Fields{})
		sleepWait(firstReminder)
		// The open and the reminder are both refused by everybody.
		if n := len(h.all()); n != 3 {
			t.Fatalf("%d hook calls, want OnUndelivered, OnReminder, OnUndelivered", n)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(locked) != 0 {
			t.Fatalf("called with the alerter's lock held: %v", locked)
		}
	})
}

// TestUndeliveredNeverForNothing: an incident that ends with nobody owed
// wants no message, and that is never reported, even when the failing sends
// of another key answer its probe.
func TestUndeliveredNeverForNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		f.setRespond(alwaysFail)
		var h hookLog
		spec := incidentSpec(keyA, "Store down")
		spec.ResolveHold = 0
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7}, OnUndelivered: h.undelivered},
			spec, incidentSpec(keyB, "Cache down"))
		a.Raise(keyA, Fields{})
		a.Raise(keyB, Fields{})
		sleepWait(time.Minute)
		a.Resolve(keyA) // nobody has the open: nothing is wanted
		sleepWait(time.Hour)
		if calls := h.all(); len(calls) != 1 || calls[0].key != keyB {
			t.Fatalf("OnUndelivered calls = %v, want only B's open", calls)
		}
	})
}

// TestCloseDrainUsesCloseTime: what falls due while the drain runs is not
// sent.
func TestCloseDrainUsesCloseTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		f.setRespond(func(_ int64, n int, _ string) (bool, error) {
			if n == 0 {
				time.Sleep(2 * time.Second)
			}

			return false, nil
		})
		soon := incidentSpec(keyB, "Cache down")
		soon.Grace = time.Second
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7}}, incidentSpec(keyA, "Store down"), soon)
		a.Raise(keyA, Fields{})
		a.Raise(keyB, Fields{})
		synctest.Wait() // the open of A is in flight for 2s

		start := time.Now()
		a.Close()
		if d := time.Since(start); d != 2*time.Second {
			t.Fatalf("Close took %v, want 2s", d)
		}
		if calls := f.all(); len(calls) != 1 {
			t.Fatalf("%d sends, want only the open of A: B's grace ended during the drain", len(calls))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		// A timer of the key whose send is in flight.
		f := newFakeSender()
		f.setRespond(func(_ int64, n int, _ string) (bool, error) {
			if n == 0 {
				time.Sleep(2 * time.Second)
			}

			return false, nil
		})
		spec := eventSpec(keyE, "Restarted")
		spec.Cooldown = time.Second
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7}}, spec)
		a.Notify(keyE)
		synctest.Wait() // the first event message is in flight for 2s
		a.Notify(keyE)  // the trailing message falls due at +1s
		a.Close()
		if calls := f.all(); len(calls) != 1 {
			t.Fatalf("%d sends, want only the first event: the trailing one fell due during the drain", len(calls))
		}
	})
}

// TestTimedOutOpenNotNotified: an open that timed out may have arrived: the
// incident is not notified, but the administrator gets the resolved message.
func TestTimedOutOpenNotNotified(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		f.setRespond(func(_ int64, n int, _ string) (bool, error) { return n == 0, nil })
		spec := incidentSpec(keyA, "Store down")
		spec.ResolveHold = 0
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7}}, spec)
		a.Raise(keyA, Fields{})
		sleepWait(sendTimeout + time.Second) // the open timed out; retry in 30s
		if s := a.Snapshot(); len(s.Open) != 1 || s.Open[0].Notified {
			t.Fatalf("Open = %+v, want one incident, not notified", s.Open)
		}
		a.Resolve(keyA)
		sleepWait(time.Hour)
		got := f.delivered(7)
		if len(got) != 1 || !strings.Contains(got[0], "Resolved") {
			t.Fatalf("delivered %q, want only the resolved message", got)
		}
	})
}

// TestResolvedCountsSilentEnds: an incident that ends inside its grace is
// counted as resolved.
func TestResolvedCountsSilentEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		spec := incidentSpec(keyA, "Store down")
		spec.Grace = 2 * time.Minute
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7}}, spec)
		a.Raise(keyA, Fields{})
		sleepWait(30 * time.Second)
		a.Resolve(keyA)
		sleepWait(time.Hour)
		if c := a.Snapshot().Counters; c.Raised != 1 || c.Resolved != 1 {
			t.Fatalf("counters = %+v, want 1 raised and 1 resolved", c)
		}
		if n := len(f.all()); n != 0 {
			t.Fatalf("%d sends, want none", n)
		}
	})
}

// TestUndeliveredNeedsRefusalOfThisVersion: a refusal of an earlier version
// does not make the current one refused by everybody.
func TestUndeliveredNeedsRefusalOfThisVersion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		// Each admin refuses the first message, then the network fails.
		f.setRespond(func(_ int64, n int, _ string) (bool, error) {
			if n == 0 {
				return false, errRefused()
			}

			return false, errTransport
		})
		var h hookLog
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}, OnUndelivered: h.undelivered},
			eventSpec(keyE, "Restarted"))
		a.Notify(keyE)
		synctest.Wait() // v1 refused by both: reported
		sleepWait(time.Second)
		a.Notify(keyE) // v2: the attempt to 7 fails in transport; 9 is not tried
		sleepWait(4 * time.Minute)
		if n := len(h.all()); n != 1 {
			t.Fatalf("%d OnUndelivered calls, want only v1's", n)
		}
	})
}

// TestUndeliveredRespectsOnly: a resolved message refused by everybody it is
// for is reported at once, whatever the other administrators did.
func TestUndeliveredRespectsOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		// 7 takes the open and refuses later; 9 refuses everything.
		f.setRespond(func(chatID int64, n int, _ string) (bool, error) {
			if chatID == 7 && n == 0 {
				return false, nil
			}

			return false, errRefused()
		})
		var h hookLog
		spec := incidentSpec(keyA, "Store down")
		spec.ResolveHold = 0
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}, OnUndelivered: h.undelivered}, spec)
		a.Raise(keyA, Fields{})
		sleepWait(time.Minute)
		resolvedAt := time.Now()
		a.Resolve(keyA) // the resolved message is for 7 only
		synctest.Wait()
		calls := h.all()
		if len(calls) != 1 || !calls[0].at.Equal(resolvedAt) {
			t.Fatalf("OnUndelivered calls = %v, want one at the resolve", calls)
		}
	})
}
