package adminalert

import (
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	tu "github.com/mymmrac/telego/telegoutil"
)

// failWhile returns a respondFunc that fails every send with a transport
// error while failing is set.
func failWhile(failing *atomic.Bool) respondFunc {
	return func(int64, int, string) (bool, error) {
		if failing.Load() {
			return false, errTransport
		}

		return false, nil
	}
}

// sleepWait sleeps d and lets the bubble settle.
func sleepWait(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func TestOpenDeliveredAfterGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		spec := incidentSpec(keyA, "Store down")
		spec.Grace = 2 * time.Minute
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}}, spec)
		t0 := time.Now()
		a.Raise(keyA, Fields{})

		sleepWait(spec.Grace - time.Second)
		if n := len(f.all()); n != 0 {
			t.Fatalf("%d sends before the grace ended", n)
		}
		sleepWait(time.Second)
		calls := f.all()
		if len(calls) != 2 {
			t.Fatalf("%d sends at the end of the grace, want 2", len(calls))
		}
		want := renderOpen(spec, t0)
		for i, admin := range []int64{7, 9} {
			c := calls[i]
			p := c.params
			if p.ChatID != tu.ID(admin) || p.Text != want || !c.at.Equal(t0.Add(spec.Grace)) {
				t.Errorf("send %d = chat %v at %v text %q, want chat %d at +grace text %q",
					i, p.ChatID, c.at.Sub(t0), p.Text, admin, want)
			}
			if p.ParseMode != "" || p.Entities != nil || p.ReplyMarkup != nil {
				t.Errorf("send %d is not plain text: parse mode %q", i, p.ParseMode)
			}
			if p.LinkPreviewOptions == nil || !p.LinkPreviewOptions.IsDisabled {
				t.Errorf("send %d has link previews enabled", i)
			}
		}
	})
}

func TestResolvedOnlyToNotified(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		f.setRespond(func(chatID int64, _ int, _ string) (bool, error) {
			if chatID == 9 {
				return false, errRefused()
			}

			return false, nil
		})
		spec := incidentSpec(keyA, "Store down")
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}}, spec)
		t0 := time.Now()
		a.Raise(keyA, Fields{})
		sleepWait(time.Minute)
		a.Resolve(keyA)
		sleepWait(spec.ResolveHold + time.Hour)

		want := []string{renderOpen(spec, t0), renderResolved(spec, t0, t0.Add(time.Minute), nil)}
		if got := f.delivered(7); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("admin 7 got %q, want %q", got, want)
		}
		if got := f.callsTo(9); len(got) != 1 || got[0].params.Text != want[0] {
			t.Errorf("admin 9 got %d calls, want one refused open and no resolved", len(got))
		}
	})
}

func TestResolvedListsStillOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		specA, specB := incidentSpec(keyA, "Store down"), incidentSpec(keyB, "Cache down")
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7}}, specA, specB)
		t0 := time.Now()
		a.Raise(keyA, Fields{})
		a.Raise(keyB, Fields{})
		sleepWait(time.Minute)
		a.Resolve(keyA)
		sleepWait(specA.ResolveHold)

		got := f.delivered(7)
		want := renderResolved(specA, t0, t0.Add(time.Minute), []string{"Cache down"})
		if len(got) != 3 || got[2] != want || !strings.HasSuffix(got[2], "Still open: Cache down") {
			t.Fatalf("admin 7 got %q, want the resolved message last: %q", got, want)
		}
	})
}

func TestTransportFailureSharedBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		var failing atomic.Bool
		failing.Store(true)
		f.setRespond(failWhile(&failing))
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}},
			incidentSpec(keyA, "Store down"), incidentSpec(keyB, "Cache down"))
		a.Raise(keyA, Fields{})
		a.Raise(keyB, Fields{})
		synctest.Wait()

		// expectRound checks that the next attempt comes exactly after d and
		// is the only one.
		expectRound := func(d time.Duration, want int) {
			t.Helper()
			before := len(f.all())
			sleepWait(d - time.Second)
			if n := len(f.all()); n != before {
				t.Fatalf("attempt %v early", d-time.Second)
			}
			start := time.Now().Add(time.Second)
			sleepWait(time.Second)
			calls := f.all()
			if len(calls)-before != want {
				t.Fatalf("%d attempts after %v, want %d", len(calls)-before, d, want)
			}
			for _, c := range calls[before:] {
				if !c.at.Equal(start) {
					t.Fatalf("attempt at %v, want %v", c.at, start)
				}
			}
		}
		if n := len(f.all()); n != 1 {
			t.Fatalf("%d attempts in the first round, want 1", n)
		}
		// Attempts at 0, 30s, 1m30s, 3m30s; the 4m wait is cut short by the
		// undelivered probe at the 5-minute bound (+1m30s); the fifth failure
		// waits 8m.
		for _, d := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 90 * time.Second, 8 * time.Minute, 10 * time.Minute, 10 * time.Minute} {
			expectRound(d, 1)
		}

		failing.Store(false)
		expectRound(10*time.Minute, 4)
		if n := len(f.delivered(7)) + len(f.delivered(9)); n != 4 {
			t.Fatalf("%d delivered after recovery, want 4", n)
		}

		// A success reset the backoff: the next failure waits 30s again.
		failing.Store(true)
		a.Resolve(keyA)
		sleepWait(DefaultResolveHold)
		expectRound(30*time.Second, 1)
	})
}

func TestTransportTimeoutCostsOneSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		f.setRespond(func(int64, int, string) (bool, error) { return true, nil })
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}},
			incidentSpec(keyA, "Store down"), incidentSpec(keyB, "Cache down"))
		t0 := time.Now()
		a.Raise(keyA, Fields{})
		a.Raise(keyB, Fields{})

		sleepWait(sendTimeout + retryFirst - time.Second)
		if n := len(f.all()); n != 1 {
			t.Fatalf("%d attempts in the first %v, want 1", n, sendTimeout+retryFirst-time.Second)
		}
		sleepWait(time.Second)
		calls := f.all()
		if len(calls) != 2 || !calls[1].at.Equal(t0.Add(sendTimeout+retryFirst)) {
			t.Fatalf("second attempt = %d calls, want one at +%v", len(calls), sendTimeout+retryFirst)
		}
	})
}

// TestTimedOutOpenEarnsResolved: a send that timed out may have arrived, so
// that administrator gets the resolved message; one who only saw transport
// failures gets nothing.
func TestTimedOutOpenEarnsResolved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		var failing atomic.Bool
		failing.Store(true)
		f.setRespond(func(chatID int64, n int, _ string) (bool, error) {
			if chatID == 7 && n == 0 {
				return true, nil
			}
			if failing.Load() {
				return false, errTransport
			}

			return false, nil
		})
		spec := incidentSpec(keyA, "Store down")
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}}, spec)
		t0 := time.Now()
		a.Raise(keyA, Fields{})
		sleepWait(20 * time.Second)
		a.Resolve(keyA)
		sleepWait(3 * time.Minute)
		failing.Store(false)
		sleepWait(time.Hour)

		want := renderResolved(spec, t0, t0.Add(20*time.Second), nil)
		if got := f.delivered(7); len(got) != 1 || got[0] != want {
			t.Errorf("admin 7 got %q, want only the resolved message", got)
		}
		if got := f.delivered(9); len(got) != 0 {
			t.Errorf("admin 9 got %q, want nothing", got)
		}
	})
}

func TestRateLimitPerRecipient(t *testing.T) {
	for _, tc := range []struct {
		name       string
		retryAfter int
		wait       time.Duration
	}{
		{"retry after", 40, 40 * time.Second},
		{"absent", 0, retryFirst},
		{"capped", 3600, rateLimitMax},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFakeSender()
				f.setRespond(func(chatID int64, n int, _ string) (bool, error) {
					if chatID == 7 && n == 0 {
						return false, apiErr(429, "Too Many Requests", tc.retryAfter)
					}

					return false, nil
				})
				specA, specE := incidentSpec(keyA, "Store down"), eventSpec(keyE, "Restarted")
				a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}}, specA, specE)
				t0 := time.Now()
				a.Raise(keyA, Fields{})
				a.Notify(keyE)
				sleepWait(10 * time.Second)
				a.Notify(keyE) // a new version does not reset the limit
				sleepWait(tc.wait - 10*time.Second - time.Second)

				if got := f.callsTo(7); len(got) != 1 {
					t.Fatalf("admin 7 got %d calls before the limit ended, want 1", len(got))
				}
				nine := []string{renderOpen(specA, t0), renderEvent(specE, 0, t0), renderEvent(specE, 0, t0.Add(10*time.Second))}
				if got := f.delivered(9); strings.Join(got, "|") != strings.Join(nine, "|") {
					t.Fatalf("admin 9 got %q, want %q", got, nine)
				}

				sleepWait(time.Second)
				seven := f.callsTo(7)
				want := []string{renderOpen(specA, t0), renderEvent(specE, 0, t0.Add(10*time.Second))}
				if got := f.delivered(7); strings.Join(got, "|") != strings.Join(want, "|") {
					t.Fatalf("admin 7 got %q, want %q", got, want)
				}
				for _, c := range seven[1:] {
					if !c.at.Equal(t0.Add(tc.wait)) {
						t.Fatalf("admin 7 retried at %v, want +%v", c.at.Sub(t0), tc.wait)
					}
				}
			})
		})
	}
}

func TestRefusalLoggedOnceRetriedSilently(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		var started atomic.Bool
		f.setRespond(func(chatID int64, _ int, _ string) (bool, error) {
			if chatID == 9 && !started.Load() {
				return false, errRefused()
			}

			return false, nil
		})
		spec := incidentSpec(keyA, "Store down")
		a, logs := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}}, spec)
		t0 := time.Now()
		a.Raise(keyA, Fields{})
		synctest.Wait()

		refused := func() int { return len(logs.withMsg(t, "alert recipient refused")) }
		if n := refused(); n != 1 {
			t.Fatalf("%d refused logs after the open, want 1", n)
		}
		r := logs.withMsg(t, "alert recipient refused")[0]
		if r["admin_id"] != float64(9) || r["level"] != "WARN" || !strings.Contains(r["hint"].(string), "Start") {
			t.Fatalf("refused log = %v, want admin 9 at WARN with the Start hint", r)
		}

		sleepWait(firstReminder - time.Minute)
		if n := refused(); n != 1 {
			t.Fatalf("%d refused logs before the reminder, want 1 (retries are silent)", n)
		}
		sleepWait(time.Minute) // the reminder is a new version
		if n := refused(); n != 2 {
			t.Fatalf("%d refused logs after the reminder, want 2", n)
		}
		calls := f.callsTo(9)
		if len(calls) != 37 {
			t.Fatalf("admin 9 got %d attempts in 6h, want 37 (every 10 min)", len(calls))
		}
		for i, c := range calls {
			if want := t0.Add(time.Duration(i) * refusalRetry); !c.at.Equal(want) {
				t.Fatalf("attempt %d at %v, want %v", i, c.at.Sub(t0), want.Sub(t0))
			}
		}
		if n := len(logs.withMsg(t, "alert delivery failed")); n != 0 {
			t.Fatalf("refusals logged %d delivery failures, want none", n)
		}

		sleepWait(5 * time.Minute)
		started.Store(true) // the administrator pressed Start
		sleepWait(5 * time.Minute)
		want := renderReminder(spec, t0, t0.Add(firstReminder))
		if got := f.delivered(9); len(got) != 1 || got[0] != want {
			t.Fatalf("admin 9 got %q, want only the current reminder", got)
		}
		if n := refused(); n != 2 {
			t.Fatalf("%d refused logs, want 2", n)
		}
	})
}

func TestChatNotFoundIsRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		f.setRespond(func(int64, int, string) (bool, error) {
			return false, apiErr(400, "Bad Request: chat not found", 0)
		})
		a, logs := startAlerter(t, f, Config{AdminIDs: []int64{7}}, incidentSpec(keyA, "Store down"))
		a.Raise(keyA, Fields{})
		sleepWait(refusalRetry - time.Second)
		if n := len(f.all()); n != 1 {
			t.Fatalf("%d attempts before %v, want 1", n, refusalRetry)
		}
		sleepWait(time.Second)
		if n := len(f.all()); n != 2 {
			t.Fatalf("%d attempts at %v, want 2", n, refusalRetry)
		}
		if n := len(logs.withMsg(t, "alert recipient refused")); n != 1 {
			t.Fatalf("%d refused logs, want 1", n)
		}
	})
}

func TestOtherAPIErrorBacksOffPerKeyAndRecipient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		specA, specB := incidentSpec(keyA, "Store down"), incidentSpec(keyB, "Cache down")
		specA.ResolveHold = 0
		f.setRespond(func(_ int64, _ int, text string) (bool, error) {
			if strings.Contains(text, specA.Title) {
				return false, apiErr(400, "Bad Request: something", 0)
			}

			return false, nil
		})
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7}}, specA, specB)
		t0 := time.Now()
		a.Raise(keyA, Fields{})
		a.Raise(keyB, Fields{})
		sleepWait(100 * time.Second)

		if got := f.delivered(7); len(got) != 1 || !strings.Contains(got[0], specB.Title) {
			t.Fatalf("admin 7 got %q, want B unaffected by A's failures", got)
		}
		var at []time.Duration
		for _, c := range f.callsTo(7) {
			if c.err != nil {
				at = append(at, c.at.Sub(t0))
			}
		}
		if want := []time.Duration{0, 30 * time.Second, 90 * time.Second}; len(at) != 3 || at[0] != want[0] || at[1] != want[1] || at[2] != want[2] {
			t.Fatalf("A attempts at %v, want %v", at, want)
		}

		// A new version resets the backoff: the new open is tried at once,
		// not at +210s.
		a.Resolve(keyA)
		a.Raise(keyA, Fields{})
		synctest.Wait()
		calls := f.callsTo(7)
		if last := calls[len(calls)-1]; len(calls) != 5 || !last.at.Equal(t0.Add(100*time.Second)) {
			t.Fatalf("%d calls, last at %v; want the new open tried at +100s", len(calls), last.at.Sub(t0))
		}
	})
}

func TestOnlyLatestStateDelivered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		var failing atomic.Bool
		failing.Store(true)
		f.setRespond(failWhile(&failing))
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}}, incidentSpec(keyA, "Store down"))
		a.Raise(keyA, Fields{})
		sleepWait(time.Minute)
		a.Resolve(keyA)
		sleepWait(DefaultResolveHold + 20*time.Second)
		attempts := len(f.all())
		failing.Store(false)
		sleepWait(24 * time.Hour)

		if got := f.delivered(7); len(got) != 0 {
			t.Errorf("admin 7 got %q after recovery, want nothing", got)
		}
		if got := f.delivered(9); len(got) != 0 {
			t.Errorf("admin 9 got %q after recovery, want nothing", got)
		}
		if n := len(f.all()); n != attempts {
			t.Errorf("%d attempts after the incident ended, want none", n-attempts)
		}
	})
}

// slowFirst delays the first send to each chat by 5s, then succeeds.
func slowFirst(_ int64, n int, _ string) (bool, error) {
	if n == 0 {
		time.Sleep(5 * time.Second)
	}

	return false, nil
}

// TestOutcomeRecordedForVersionSent: a send that finishes after the wanted
// version moved on counts for the version it carried, not the newer one.
func TestOutcomeRecordedForVersionSent(t *testing.T) {
	t.Run("newer event", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeSender()
			f.setRespond(slowFirst)
			spec := eventSpec(keyE, "Restarted")
			a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7}}, spec)
			t0 := time.Now()
			a.Notify(keyE)
			sleepWait(time.Second)
			a.Notify(keyE) // while the first is in flight
			sleepWait(time.Minute)

			want := []string{renderEvent(spec, 0, t0), renderEvent(spec, 0, t0.Add(time.Second))}
			if got := f.delivered(7); strings.Join(got, "|") != strings.Join(want, "|") {
				t.Fatalf("admin 7 got %q, want %q", got, want)
			}
		})
	})
	t.Run("resolved while the open is in flight", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeSender()
			f.setRespond(slowFirst)
			spec := incidentSpec(keyA, "Store down")
			spec.ResolveHold = 0
			a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7}}, spec)
			t0 := time.Now()
			a.Raise(keyA, Fields{})
			sleepWait(time.Second)
			a.Resolve(keyA) // while the open is in flight
			sleepWait(time.Minute)

			want := []string{renderOpen(spec, t0), renderResolved(spec, t0, t0.Add(time.Second), nil)}
			if got := f.delivered(7); strings.Join(got, "|") != strings.Join(want, "|") {
				t.Fatalf("admin 7 got %q, want %q", got, want)
			}
		})
	})
}

// TestNewVersionKeepsTransportBackoff: the shared transport backoff holds
// for every message, a new one included (Ruling 8).
func TestNewVersionKeepsTransportBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		f.setRespond(func(int64, int, string) (bool, error) { return false, errTransport })
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7}}, eventSpec(keyE, "Restarted"))
		a.Notify(keyE)
		sleepWait(10 * time.Second)
		a.Notify(keyE)
		synctest.Wait()
		if n := len(f.all()); n != 1 {
			t.Fatalf("%d attempts within the backoff, want 1", n)
		}
	})
}

// TestNewVersionRetriesRefusedAtOnce: a refusing recipient is tried again at
// the next change, not only every 10 minutes.
func TestNewVersionRetriesRefusedAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		f.setRespond(func(int64, int, string) (bool, error) { return false, errRefused() })
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7}}, eventSpec(keyE, "Restarted"))
		t0 := time.Now()
		a.Notify(keyE)
		sleepWait(5 * time.Minute)
		a.Notify(keyE)
		synctest.Wait()
		calls := f.all()
		if len(calls) != 2 || !calls[1].at.Equal(t0.Add(5*time.Minute)) {
			t.Fatalf("%d attempts; want the new version tried at +5m", len(calls))
		}
	})
}
