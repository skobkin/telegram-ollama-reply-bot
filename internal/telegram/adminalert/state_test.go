package adminalert

import (
	"maps"
	"math/rand/v2"
	"testing"
	"time"
)

var (
	incSpec = Spec{
		Key: "a.b", Kind: KindIncident, Title: "Backend down", Hint: "The bot is paused.",
		Grace: 2 * time.Minute, ResolveHold: DefaultResolveHold,
	}
	evSpec = Spec{Key: "e", Kind: KindEvent, Title: "Epoch changed", Cooldown: time.Minute}
)

const openText = "⚠️ Backend down\n\nThe bot is paused.\n\nSince: 2026-12-10 08:05 UTC"

func at(d time.Duration) time.Time { return t0.Add(d) }

// tick applies the timers due at now and returns what the key wants.
func tick(k *keyState, now time.Time) wanted {
	k.advance(now)

	return k.want()
}

func raiseAt(k *keyState, now time.Time) bool {
	k.advance(now)

	return k.raise(now, Fields{})
}

func resolveAt(k *keyState, now time.Time) bool {
	k.advance(now)

	return k.resolve(now)
}

func notifyAt(k *keyState, now time.Time) bool {
	k.advance(now)

	return k.notify(now)
}

func wantKind(t *testing.T, w wanted, version uint64, kind msgKind) {
	t.Helper()
	if w.version != version || w.kind != kind {
		t.Fatalf("want() = version %d kind %d, want version %d kind %d", w.version, w.kind, version, kind)
	}
}

func wantText(t *testing.T, w wanted, text string) {
	t.Helper()
	if w.text != text {
		t.Fatalf("text = %q, want %q", w.text, text)
	}
}

func wantOnly(t *testing.T, w wanted, ids ...int64) {
	t.Helper()
	want := map[int64]bool{}
	for _, id := range ids {
		want[id] = true
	}
	if !maps.Equal(w.only, want) {
		t.Fatalf("only = %v, want %v", w.only, want)
	}
}

// openIncident raises at t0 and advances past the grace, so the open is
// version 1, and marks it delivered to admins.
func openIncident(t *testing.T, spec Spec, admins ...int64) *keyState {
	t.Helper()
	k := newKeyState(spec)
	raiseAt(k, t0)
	w := tick(k, t0.Add(spec.Grace))
	wantKind(t, w, 1, msgOpen)
	for _, id := range admins {
		k.markDelivered(id, w.version, msgOpen)
	}

	return k
}

func TestIncidentBlipInsideGraceAndHoldSendsNothing(t *testing.T) {
	t.Parallel()
	k := newKeyState(incSpec)
	if !raiseAt(k, t0) {
		t.Fatal("first raise reported no change")
	}
	if !resolveAt(k, at(30*time.Second)) {
		t.Fatal("resolve reported no change")
	}
	for d := 30 * time.Second; d < 150*time.Second; d += time.Second {
		wantKind(t, tick(k, at(d)), 0, msgNone)
	}
	if info, open := k.snapshot(); !open || !info.Resolving || info.Notified {
		t.Fatalf("at +2m29s: snapshot = %+v, %v; want an open, resolving, unnotified incident", info, open)
	}
	wantKind(t, tick(k, at(150*time.Second)), 0, msgNone)
	if _, open := k.snapshot(); open {
		t.Fatal("incident still open after the hold")
	}
	if next, _ := k.advance(at(time.Hour)); !next.IsZero() {
		t.Fatalf("next = %v, want zero", next)
	}
	wantKind(t, k.want(), 0, msgNone)
}

func TestIncidentOpenAfterGrace(t *testing.T) {
	t.Parallel()
	k := newKeyState(incSpec)
	raiseAt(k, t0)
	wantKind(t, tick(k, at(119*time.Second)), 0, msgNone)
	w := tick(k, at(2*time.Minute))
	wantKind(t, w, 1, msgOpen)
	wantText(t, w, openText)
	if w.only != nil {
		t.Fatalf("open only = %v, want nil (every recipient)", w.only)
	}
	if !w.wantedAt.Equal(at(2 * time.Minute)) {
		t.Fatalf("wantedAt = %v, want +2m", w.wantedAt)
	}
	if title, open := k.openTitle(); !open || title != "Backend down" {
		t.Fatalf("openTitle() = %q, %v", title, open)
	}
}

func TestIncidentOpenWhenAdvanceIsLate(t *testing.T) {
	t.Parallel()
	k := newKeyState(incSpec)
	raiseAt(k, t0)
	w := tick(k, at(5*time.Minute))
	wantKind(t, w, 1, msgOpen)
	if !w.wantedAt.Equal(at(2 * time.Minute)) {
		t.Fatalf("wantedAt = %v, want the grace end", w.wantedAt)
	}
}

func TestIncidentZeroGraceOpensAtOnce(t *testing.T) {
	t.Parallel()
	spec := incSpec
	spec.Grace = 0
	k := newKeyState(spec)
	raiseAt(k, t0)
	w := k.want()
	wantKind(t, w, 1, msgOpen)
	if !w.wantedAt.Equal(t0) {
		t.Fatalf("wantedAt = %v, want t0", w.wantedAt)
	}
}

func TestIncidentGraceEndsDuringHoldThenRaise(t *testing.T) {
	t.Parallel()
	k := newKeyState(incSpec)
	raiseAt(k, t0)
	resolveAt(k, at(110*time.Second))
	wantKind(t, tick(k, at(120*time.Second)), 0, msgNone)
	wantKind(t, tick(k, at(124*time.Second)), 0, msgNone)
	if !raiseAt(k, at(125*time.Second)) {
		t.Fatal("raise during hold reported no change")
	}
	w := k.want()
	wantKind(t, w, 1, msgOpen)
	wantText(t, w, openText)
	if !w.wantedAt.Equal(at(125 * time.Second)) {
		t.Fatalf("wantedAt = %v, want +125s", w.wantedAt)
	}
	// The open is wanted, but nobody has received it yet.
	if info, open := k.snapshot(); !open || info.Notified || info.Resolving || !info.Since.Equal(t0) {
		t.Fatalf("snapshot = %+v, %v", info, open)
	}
	k.markDelivered(7, w.version, msgOpen)
	if info, _ := k.snapshot(); !info.Notified {
		t.Fatalf("snapshot after delivery = %+v, want notified", info)
	}
}

// TestNotifiedMeansReceived: Notified is set by a confirmed delivery of the
// incident's open or a reminder, not by the open being wanted, a send that
// only may have arrived, or a late delivery from an earlier incident.
func TestNotifiedMeansReceived(t *testing.T) {
	t.Parallel()
	notified := func(k *keyState) bool {
		t.Helper()
		info, open := k.snapshot()
		if !open {
			t.Fatal("no open incident")
		}

		return info.Notified
	}
	t.Run("open", func(t *testing.T) {
		t.Parallel()
		k := openIncident(t, incSpec)
		if notified(k) {
			t.Fatal("notified before any delivery")
		}
		k.markMaybeDelivered(7, 1, msgOpen)
		if notified(k) {
			t.Fatal("notified by a send that only may have arrived")
		}
		if !k.owed[7] {
			t.Fatal("a send that may have arrived does not owe the resolved message")
		}
		k.markDelivered(7, 1, msgOpen)
		if !notified(k) {
			t.Fatal("not notified after the open was delivered")
		}
	})
	t.Run("reminder", func(t *testing.T) {
		t.Parallel()
		k := openIncident(t, incSpec)
		w := tick(k, at(firstReminder))
		wantKind(t, w, 2, msgReminder)
		k.markDelivered(7, w.version, msgReminder)
		if !notified(k) {
			t.Fatal("not notified after a reminder was delivered")
		}
	})
	t.Run("late delivery of an earlier incident", func(t *testing.T) {
		t.Parallel()
		spec := incSpec
		spec.Grace = 0
		spec.ResolveHold = 0
		k := newKeyState(spec)
		raiseAt(k, t0)                // v1: open
		resolveAt(k, at(time.Minute)) // v2: nothing (nobody owed)
		raiseAt(k, at(2*time.Minute)) // v3: the new open
		wantKind(t, k.want(), 3, msgOpen)
		k.markDelivered(7, 1, msgOpen)
		if notified(k) {
			t.Fatal("the first incident's open marked the second notified")
		}
	})
}

// versionLog records the kind of every version a key wanted.
type versionLog map[uint64]msgKind

func (l versionLog) see(w wanted) {
	if w.version != 0 {
		l[w.version] = w.kind
	}
}

func (l versionLog) count(kind msgKind) int {
	n := 0
	for _, k := range l {
		if k == kind {
			n++
		}
	}

	return n
}

func TestIncidentFlapping(t *testing.T) {
	t.Parallel()
	k := newKeyState(incSpec)
	log := versionLog{}
	var lastResolve time.Time
	for i := range 100 {
		r := at(time.Duration(i) * time.Minute)
		raiseAt(k, r)
		w := k.want()
		log.see(w)
		if w.kind == msgOpen {
			k.markDelivered(7, w.version, msgOpen)
		}
		lastResolve = r.Add(30 * time.Second)
		log.see(tick(k, lastResolve))
		resolveAt(k, lastResolve)
		log.see(k.want())
	}
	if n := log.count(msgOpen); n != 1 || len(log) != 1 {
		t.Fatalf("versions while flapping = %v, want exactly one open", log)
	}
	wantKind(t, tick(k, lastResolve.Add(DefaultResolveHold-time.Second)), 1, msgOpen)
	w := tick(k, lastResolve.Add(DefaultResolveHold))
	log.see(w)
	wantKind(t, w, 2, msgResolved)
	wantText(t, w, "✅ Resolved: Backend down\n\nLasted 1h 39m.")
	wantOnly(t, w, 7)
	if n := log.count(msgResolved); n != 1 || len(log) != 2 {
		t.Fatalf("versions = %v, want one open and one resolved", log)
	}
}

func TestIncidentCrashLoop(t *testing.T) {
	t.Parallel()
	k := newKeyState(incSpec)
	log := versionLog{}
	var lastResolve time.Time
	for i := range 20 {
		r := at(time.Duration(i) * 120 * time.Second)
		raiseAt(k, r)
		w := k.want()
		log.see(w)
		if w.kind == msgOpen {
			k.markDelivered(7, w.version, msgOpen)
		}
		lastResolve = r.Add(110 * time.Second)
		log.see(tick(k, lastResolve))
		resolveAt(k, lastResolve)
		log.see(k.want())
	}
	if n := log.count(msgOpen); n != 1 || len(log) != 1 {
		t.Fatalf("versions while crash-looping = %v, want exactly one open", log)
	}
	w := tick(k, lastResolve.Add(DefaultResolveHold))
	log.see(w)
	wantKind(t, w, 2, msgResolved)
	wantText(t, w, "✅ Resolved: Backend down\n\nLasted 39m.")
	if n := log.count(msgResolved); n != 1 || len(log) != 2 {
		t.Fatalf("versions = %v, want one open and one resolved", log)
	}
}

func TestIncidentRaiseIsIdempotent(t *testing.T) {
	t.Parallel()
	k := newKeyState(incSpec)
	if !raiseAt(k, t0) {
		t.Fatal("first raise reported no change")
	}
	k.advance(at(time.Minute))
	if k.raise(at(time.Minute), Fields{Since: at(-time.Hour)}) {
		t.Fatal("repeated raise in grace reported a change")
	}
	w := tick(k, at(2*time.Minute))
	wantKind(t, w, 1, msgOpen)
	wantText(t, w, openText)
	k.advance(at(3 * time.Minute))
	if k.raise(at(3*time.Minute), Fields{Since: at(-time.Hour)}) {
		t.Fatal("repeated raise while open reported a change")
	}
	wantKind(t, k.want(), 1, msgOpen)
	if info, _ := k.snapshot(); !info.Since.Equal(t0) {
		t.Fatalf("since = %v, want t0 (Ruling 12)", info.Since)
	}
	if k.resolve(at(3*time.Minute)) != true || k.resolve(at(4*time.Minute)) {
		t.Fatal("resolve must change state once, then be a no-op")
	}
}

func TestIncidentSinceFromFields(t *testing.T) {
	t.Parallel()
	t.Run("since an hour earlier", func(t *testing.T) {
		t.Parallel()
		k := newKeyState(incSpec)
		k.advance(t0)
		k.raise(t0, Fields{Since: at(-time.Hour)})
		w := tick(k, at(2*time.Minute))
		wantKind(t, w, 1, msgOpen)
		wantText(t, w, "⚠️ Backend down\n\nThe bot is paused.\n\nSince: 2026-12-10 07:05 UTC")
		if next, _ := k.advance(at(2 * time.Minute)); !next.Equal(at(5 * time.Hour)) {
			t.Fatalf("next = %v, want since+6h = t0+5h", next)
		}
		wantKind(t, tick(k, at(5*time.Hour-time.Second)), 1, msgOpen)
		w = tick(k, at(5*time.Hour))
		wantKind(t, w, 2, msgReminder)
		wantText(t, w, "⚠️ Still ongoing: Backend down\n\nThe bot is paused.\n\nSince: 2026-12-10 07:05 UTC (6h)")
	})
	t.Run("first reminder before the open is skipped", func(t *testing.T) {
		t.Parallel()
		k := newKeyState(incSpec)
		k.raise(t0, Fields{Since: at(-7 * time.Hour)})
		k.advance(at(2 * time.Minute))
		if next, _ := k.advance(at(2 * time.Minute)); !next.Equal(at(23 * time.Hour)) {
			t.Fatalf("next = %v, want since+30h = t0+23h", next)
		}
	})
	t.Run("reminder exactly at the open is skipped", func(t *testing.T) {
		t.Parallel()
		k := newKeyState(incSpec)
		// since+6h is t0+2m, the moment the open becomes wanted.
		k.raise(t0, Fields{Since: at(2*time.Minute - 6*time.Hour)})
		next, rem := k.advance(at(2 * time.Minute))
		if !rem.IsZero() || !next.Equal(at(2*time.Minute+24*time.Hour)) {
			t.Fatalf("advance = %v, %v; want next reminder one day later and no reminder", next, rem)
		}
		wantKind(t, k.want(), 1, msgOpen)
	})
	t.Run("future since is clamped to the raise", func(t *testing.T) {
		t.Parallel()
		k := newKeyState(incSpec)
		k.raise(t0, Fields{Since: at(time.Hour)})
		wantText(t, tick(k, at(2*time.Minute)), openText)
	})
}

func TestIncidentResolveHold(t *testing.T) {
	t.Parallel()
	k := openIncident(t, incSpec, 7)
	if !resolveAt(k, at(10*time.Minute)) {
		t.Fatal("resolve reported no change")
	}
	if resolveAt(k, at(11*time.Minute)) {
		t.Fatal("repeated resolve reported a change")
	}
	if info, open := k.snapshot(); !open || !info.Resolving || !info.Notified {
		t.Fatalf("snapshot in hold = %+v, %v", info, open)
	}
	if title, open := k.openTitle(); !open || title != "Backend down" {
		t.Fatalf("openTitle() in hold = %q, %v; want still open", title, open)
	}
	wantKind(t, tick(k, at(12*time.Minute-time.Second)), 1, msgOpen)
	w := tick(k, at(12*time.Minute))
	wantKind(t, w, 2, msgResolved)
	// resolvedAt is the first resolve call (+10m), not the repeat or the hold end.
	wantText(t, w, "✅ Resolved: Backend down\n\nLasted 10m.")
	wantOnly(t, w, 7)
	if !w.wantedAt.Equal(at(12 * time.Minute)) {
		t.Fatalf("wantedAt = %v, want +12m", w.wantedAt)
	}
	if _, open := k.snapshot(); open {
		t.Fatal("incident open after the resolved message")
	}
	if _, open := k.openTitle(); open {
		t.Fatal("openTitle() open after the resolved message")
	}
	// want returns a copy: callers cannot change the recipients.
	w.only[99] = true
	wantOnly(t, k.want(), 7)
}

func TestIncidentZeroHoldResolvesAtOnce(t *testing.T) {
	t.Parallel()
	spec := incSpec
	spec.ResolveHold = 0
	k := openIncident(t, spec, 7)
	resolveAt(k, at(10*time.Minute))
	w := k.want()
	wantKind(t, w, 2, msgResolved)
	wantText(t, w, "✅ Resolved: Backend down\n\nLasted 10m.")
}

// TestLateResolvedMarkLeavesNewerResolved: with no grace and no hold, a
// whole incident can start and end while an older resolved message is in
// flight; once that one is reported delivered, the admin is settled and is
// dropped from the newer resolved message.
func TestLateResolvedMarkLeavesNewerResolved(t *testing.T) {
	t.Parallel()
	spec := incSpec
	spec.Grace = 0
	spec.ResolveHold = 0
	k := openIncident(t, spec, 7, 9)
	resolveAt(k, at(time.Minute))
	wantKind(t, k.want(), 2, msgResolved)
	k.markDelivered(9, 2, msgResolved) // 7's copy is still in flight

	raiseAt(k, at(time.Minute+time.Second))
	wantKind(t, k.want(), 3, msgOpen)
	k.markDelivered(9, 3, msgOpen)
	resolveAt(k, at(time.Minute+2*time.Second))
	w := k.want()
	wantKind(t, w, 4, msgResolved)
	wantOnly(t, w, 7, 9)

	k.markDelivered(7, 2, msgResolved)
	w = k.want()
	wantKind(t, w, 4, msgResolved)
	wantOnly(t, w, 9)
}

func TestIncidentRaiseDuringHoldCancels(t *testing.T) {
	t.Parallel()
	k := openIncident(t, incSpec, 7)
	resolveAt(k, at(10*time.Minute))
	if !raiseAt(k, at(11*time.Minute)) {
		t.Fatal("raise during hold reported no change")
	}
	for _, d := range []time.Duration{11 * time.Minute, 12 * time.Minute, 13 * time.Minute} {
		wantKind(t, tick(k, at(d)), 1, msgOpen)
	}
	if info, _ := k.snapshot(); info.Resolving {
		t.Fatal("still resolving after the raise")
	}
	resolveAt(k, at(20*time.Minute))
	wantKind(t, tick(k, at(22*time.Minute-time.Second)), 1, msgOpen)
	w := tick(k, at(22*time.Minute))
	wantKind(t, w, 2, msgResolved)
	wantText(t, w, "✅ Resolved: Backend down\n\nLasted 20m.")
}

func TestIncidentNoResolvedWithoutDelivery(t *testing.T) {
	t.Parallel()
	k := openIncident(t, incSpec)
	resolveAt(k, at(10*time.Minute))
	w := tick(k, at(12*time.Minute))
	// The open must stop being wanted, and nobody saw it, so nothing is.
	if w.kind != msgNone || w.version <= 1 {
		t.Fatalf("want() = version %d kind %d, want msgNone above version 1", w.version, w.kind)
	}
	if _, open := k.snapshot(); open {
		t.Fatal("incident still open")
	}
}

// A send of the open can finish after the incident ended: the admin saw an
// open, so the resolved message must reach them too.
func TestIncidentLateDeliveryAfterEnd(t *testing.T) {
	t.Parallel()
	t.Run("nobody else had it", func(t *testing.T) {
		t.Parallel()
		k := openIncident(t, incSpec)
		resolveAt(k, at(10*time.Minute))
		wantKind(t, tick(k, at(12*time.Minute)), 2, msgNone)
		k.markDelivered(7, 1, msgOpen)
		w := k.want()
		wantKind(t, w, 3, msgResolved)
		wantText(t, w, "✅ Resolved: Backend down\n\nLasted 10m.")
		wantOnly(t, w, 7)
		if !w.wantedAt.Equal(at(12 * time.Minute)) {
			t.Fatalf("wantedAt = %v, want the incident end +12m", w.wantedAt)
		}
		k.markDelivered(9, 1, msgOpen)
		w = k.want()
		wantKind(t, w, 3, msgResolved)
		wantOnly(t, w, 7, 9)
		// A resolved delivery neither adds a recipient nor shrinks the set.
		k.markDelivered(5, 3, msgResolved)
		k.markDelivered(7, 3, msgResolved)
		wantOnly(t, k.want(), 7, 9)
	})
	t.Run("added to a resolved already wanted", func(t *testing.T) {
		t.Parallel()
		k := openIncident(t, incSpec, 7)
		resolveAt(k, at(10*time.Minute))
		wantKind(t, tick(k, at(12*time.Minute)), 2, msgResolved)
		k.markDelivered(9, 1, msgOpen)
		w := k.want()
		wantKind(t, w, 2, msgResolved)
		wantOnly(t, w, 7, 9)
	})
	t.Run("while the next incident is in grace", func(t *testing.T) {
		t.Parallel()
		k := openIncident(t, incSpec)
		resolveAt(k, at(10*time.Minute))
		tick(k, at(12*time.Minute))
		raiseAt(k, at(20*time.Minute))
		k.markDelivered(7, 1, msgOpen)
		w := k.want()
		wantKind(t, w, 3, msgResolved)
		wantOnly(t, w, 7)
		wantKind(t, tick(k, at(22*time.Minute)), 4, msgOpen)
	})
	t.Run("after a new open is wanted the admin stays owed", func(t *testing.T) {
		t.Parallel()
		k := openIncident(t, incSpec)
		resolveAt(k, at(10*time.Minute))
		tick(k, at(12*time.Minute))
		raiseAt(k, at(20*time.Minute))
		wantKind(t, tick(k, at(22*time.Minute)), 3, msgOpen)
		k.markDelivered(7, 1, msgOpen) // incident 1's open, sent before v3
		resolveAt(k, at(30*time.Minute))
		w := tick(k, at(32*time.Minute))
		wantKind(t, w, 4, msgResolved)
		wantOnly(t, w, 7)
	})
	t.Run("unknown or inconsistent marks are ignored", func(t *testing.T) {
		t.Parallel()
		k := openIncident(t, incSpec)
		k.markDelivered(7, 0, msgOpen)
		k.markDelivered(7, 2, msgOpen)
		k.markDelivered(7, 1, msgNone)
		k.markDelivered(7, 1, msgEvent)
		resolveAt(k, at(10*time.Minute))
		wantKind(t, tick(k, at(12*time.Minute)), 2, msgNone)
		k.markDelivered(9, 2, msgOpen) // v2 is not an open
		wantKind(t, k.want(), 2, msgNone)
	})
}

// Review I1: admin 7 saw incident 1's open but never its resolved, which a
// second incident superseded; when that one ends unseen, 7 still gets a
// resolved message.
func TestResolvedOwedAcrossIncidents(t *testing.T) {
	t.Parallel()
	k := openIncident(t, incSpec, 7)
	resolveAt(k, at(10*time.Minute))
	wantKind(t, tick(k, at(12*time.Minute)), 2, msgResolved)
	raiseAt(k, at(20*time.Minute))
	wantKind(t, tick(k, at(22*time.Minute)), 3, msgOpen)
	resolveAt(k, at(30*time.Minute))
	w := tick(k, at(32*time.Minute))
	wantKind(t, w, 4, msgResolved)
	wantText(t, w, "✅ Resolved: Backend down\n\nLasted 10m.")
	wantOnly(t, w, 7)
}

// Review M1: an admin who got only the open is owed the resolved message
// even after a reminder they did not get.
func TestResolvedOwedAfterMissedReminder(t *testing.T) {
	t.Parallel()
	k := openIncident(t, incSpec, 7)
	wantKind(t, tick(k, at(6*time.Hour)), 2, msgReminder)
	resolveAt(k, at(7*time.Hour))
	w := tick(k, at(7*time.Hour+DefaultResolveHold))
	wantKind(t, w, 3, msgResolved)
	wantOnly(t, w, 7)
}

func TestIncidentReminders(t *testing.T) {
	t.Parallel()
	const sinceLine = "\n\nSince: 2026-12-10 08:05 UTC"
	tests := []struct {
		name  string
		loss  bool
		times []time.Duration
		texts map[time.Duration]string
	}{
		{
			name:  "plain",
			times: []time.Duration{6 * time.Hour, 30 * time.Hour, 54 * time.Hour},
			texts: map[time.Duration]string{
				6 * time.Hour:  "⚠️ Still ongoing: Backend down\n\nThe bot is paused." + sinceLine + " (6h)",
				30 * time.Hour: "⚠️ Still ongoing: Backend down\n\nThe bot is paused." + sinceLine + " (1d 6h)",
			},
		},
		{
			name:  "update loss warning",
			loss:  true,
			times: []time.Duration{6 * time.Hour, 20 * time.Hour, 30 * time.Hour, 54 * time.Hour},
			texts: map[time.Duration]string{
				20 * time.Hour: "⚠️ Still ongoing: Backend down\n\nThe bot is paused." + sinceLine + " (20h)" + lossLine,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			spec := incSpec
			spec.UpdateLossWarning = tt.loss
			k := openIncident(t, spec, 7)
			var got []time.Duration
			for d := 10 * time.Minute; d <= 55*time.Hour; d += 10 * time.Minute {
				before := k.want().version
				_, rem := k.advance(at(d))
				w := k.want()
				if !rem.IsZero() {
					if !rem.Equal(at(d)) {
						t.Fatalf("at %v: reminderDue = %v", d, rem)
					}
					got = append(got, d)
					if w.kind != msgReminder || w.version != before+1 || w.only != nil {
						t.Fatalf("at %v: want() = %+v after a reminder", d, w)
					}
					if !w.wantedAt.Equal(at(d)) {
						t.Fatalf("at %v: wantedAt = %v", d, w.wantedAt)
					}
					if text, ok := tt.texts[d]; ok {
						wantText(t, w, text)
					}
					k.markDelivered(7, w.version, msgReminder)
				} else if w.version != before {
					t.Fatalf("at %v: version moved without a reminder", d)
				}
			}
			if !slicesEqual(got, tt.times) {
				t.Fatalf("reminders at %v, want %v", got, tt.times)
			}
		})
	}

	t.Run("open text carries the loss line", func(t *testing.T) {
		t.Parallel()
		spec := incSpec
		spec.UpdateLossWarning = true
		k := openIncident(t, spec)
		wantText(t, k.want(), openText+lossLine)
	})

	t.Run("reminder inside a hold is skipped", func(t *testing.T) {
		t.Parallel()
		k := openIncident(t, incSpec, 7)
		resolveAt(k, at(6*time.Hour-time.Minute))
		if _, rem := k.advance(at(6 * time.Hour)); !rem.IsZero() {
			t.Fatal("reminder became wanted during the hold")
		}
		wantKind(t, k.want(), 1, msgOpen)
		raiseAt(k, at(6*time.Hour+30*time.Second))
		wantKind(t, k.want(), 1, msgOpen)
		next, rem := k.advance(at(6*time.Hour + time.Minute))
		if !rem.IsZero() || !next.Equal(at(30*time.Hour)) {
			t.Fatalf("advance = %v, %v; want next +30h, no reminder", next, rem)
		}
		if _, rem := k.advance(at(30 * time.Hour)); !rem.Equal(at(30 * time.Hour)) {
			t.Fatal("schedule did not continue after the skipped reminder")
		}
		wantKind(t, k.want(), 2, msgReminder)
	})

	t.Run("late advance renders the due time", func(t *testing.T) {
		t.Parallel()
		k := openIncident(t, incSpec)
		_, rem := k.advance(at(7 * time.Hour))
		if !rem.Equal(at(6 * time.Hour)) {
			t.Fatalf("reminderDue = %v, want +6h", rem)
		}
		w := k.want()
		wantText(t, w, "⚠️ Still ongoing: Backend down\n\nThe bot is paused."+sinceLine+" (6h)")
		if !w.wantedAt.Equal(at(6 * time.Hour)) {
			t.Fatalf("wantedAt = %v, want +6h", w.wantedAt)
		}
	})

	t.Run("delivered reminders count for resolved", func(t *testing.T) {
		t.Parallel()
		k := openIncident(t, incSpec)
		k.advance(at(6 * time.Hour))
		k.markDelivered(9, 2, msgReminder)
		resolveAt(k, at(7*time.Hour))
		w := tick(k, at(7*time.Hour+DefaultResolveHold))
		wantKind(t, w, 3, msgResolved)
		wantOnly(t, w, 9)
	})
}

func slicesEqual(a, b []time.Duration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}

	return true
}

func TestPendingResolvedSurvivesNewIncidentInGrace(t *testing.T) {
	t.Parallel()
	k := openIncident(t, incSpec, 7)
	resolveAt(k, at(10*time.Minute))
	wantKind(t, tick(k, at(12*time.Minute)), 2, msgResolved)

	raiseAt(k, at(20*time.Minute))
	resolveAt(k, at(21*time.Minute))
	for _, d := range []time.Duration{21 * time.Minute, 22 * time.Minute, 23 * time.Minute, time.Hour} {
		w := tick(k, at(d))
		wantKind(t, w, 2, msgResolved)
		wantOnly(t, w, 7)
	}
	if _, open := k.snapshot(); open {
		t.Fatal("blip incident still open")
	}

	raiseAt(k, at(2*time.Hour))
	wantKind(t, tick(k, at(2*time.Hour+119*time.Second)), 2, msgResolved)
	w := tick(k, at(2*time.Hour+2*time.Minute))
	wantKind(t, w, 3, msgOpen)
	wantText(t, w, "⚠️ Backend down\n\nThe bot is paused.\n\nSince: 2026-12-10 10:05 UTC")
}

func TestIncidentNewAfterResolved(t *testing.T) {
	t.Parallel()
	k := openIncident(t, incSpec, 7, 9)
	resolveAt(k, at(10*time.Minute))
	w := tick(k, at(12*time.Minute))
	wantKind(t, w, 2, msgResolved)
	wantOnly(t, w, 7, 9)
	// Both got the resolved message, so neither is owed one any more.
	k.markDelivered(7, 2, msgResolved)
	k.markDelivered(9, 2, msgResolved)

	raiseAt(k, at(20*time.Minute))
	w = tick(k, at(22*time.Minute))
	wantKind(t, w, 3, msgOpen)
	k.markDelivered(9, 3, msgOpen)
	resolveAt(k, at(30*time.Minute))
	w = tick(k, at(32*time.Minute))
	wantKind(t, w, 4, msgResolved)
	wantText(t, w, "✅ Resolved: Backend down\n\nLasted 10m.")
	wantOnly(t, w, 9)
}

func TestEventCooldown(t *testing.T) {
	t.Parallel()
	k := newKeyState(evSpec)
	if !notifyAt(k, t0) {
		t.Fatal("notify reported no change")
	}
	w := k.want()
	wantKind(t, w, 1, msgEvent)
	wantText(t, w, "⚠️ Epoch changed\n\nAt: 2026-12-10 08:05 UTC")
	if w.only != nil || !w.wantedAt.Equal(t0) {
		t.Fatalf("event only = %v wantedAt = %v", w.only, w.wantedAt)
	}

	notifyAt(k, at(10*time.Second))
	notifyAt(k, at(20*time.Second))
	wantKind(t, tick(k, at(59*time.Second)), 1, msgEvent)
	if next, _ := k.advance(at(59 * time.Second)); !next.Equal(at(time.Minute)) {
		t.Fatalf("next = %v, want +1m", next)
	}
	w = tick(k, at(time.Minute))
	wantKind(t, w, 2, msgEvent)
	wantText(t, w, "⚠️ Epoch changed\n\nAt: 2026-12-10 08:05 UTC (2 more times since the last message)")
	if !w.wantedAt.Equal(at(time.Minute)) {
		t.Fatalf("wantedAt = %v, want +1m", w.wantedAt)
	}

	// Within the cooldown of the trailing message: held until it ends.
	notifyAt(k, at(90*time.Second))
	wantKind(t, tick(k, at(119*time.Second)), 2, msgEvent)
	w = tick(k, at(2*time.Minute))
	wantKind(t, w, 3, msgEvent)
	wantText(t, w, "⚠️ Epoch changed\n\nAt: 2026-12-10 08:06 UTC (1 more time since the last message)")

	// After a quiet cooldown: wanted at once.
	if next, _ := k.advance(at(5 * time.Minute)); !next.IsZero() {
		t.Fatalf("next = %v, want zero when quiet", next)
	}
	notifyAt(k, at(5*time.Minute))
	w = k.want()
	wantKind(t, w, 4, msgEvent)
	wantText(t, w, "⚠️ Epoch changed\n\nAt: 2026-12-10 08:10 UTC")
	if _, open := k.snapshot(); open {
		t.Fatal("an event reported an open incident")
	}
	if _, open := k.openTitle(); open {
		t.Fatal("an event reported an open title")
	}
}

// TestEventTrailingNotRepeated: two events in the same minute give two
// messages that differ, since the trailing one says what its count covers.
func TestEventTrailingNotRepeated(t *testing.T) {
	t.Parallel()
	k := newKeyState(evSpec)
	notifyAt(k, t0)
	first := k.want()
	notifyAt(k, at(41*time.Second))
	trailing := tick(k, at(time.Minute))
	wantKind(t, trailing, 2, msgEvent)
	if trailing.text == first.text {
		t.Fatalf("trailing message repeats the first: %q", trailing.text)
	}
	wantText(t, trailing, "⚠️ Epoch changed\n\nAt: 2026-12-10 08:05 UTC (1 more time since the last message)")
}

func TestEventGrace(t *testing.T) {
	t.Parallel()
	spec := evSpec
	spec.Grace = 30 * time.Second
	k := newKeyState(spec)
	notifyAt(k, t0)
	notifyAt(k, at(10*time.Second))
	wantKind(t, tick(k, at(29*time.Second)), 0, msgNone)
	w := tick(k, at(30*time.Second))
	wantKind(t, w, 1, msgEvent)
	// The first message of a burst carries no count.
	wantText(t, w, "⚠️ Epoch changed\n\nAt: 2026-12-10 08:05 UTC")
}

func TestWrongKindCallsAreNoops(t *testing.T) {
	t.Parallel()
	ev := newKeyState(evSpec)
	if ev.raise(t0, Fields{}) || ev.resolve(t0) {
		t.Fatal("incident call on an event changed state")
	}
	wantKind(t, ev.want(), 0, msgNone)
	inc := newKeyState(incSpec)
	if inc.notify(t0) {
		t.Fatal("notify on an incident changed state")
	}
	if inc.resolve(t0) {
		t.Fatal("resolve without an incident changed state")
	}
	wantKind(t, inc.want(), 0, msgNone)
	if next, _ := inc.advance(t0); !next.IsZero() {
		t.Fatalf("next = %v", next)
	}
}

func TestAdvanceNext(t *testing.T) {
	t.Parallel()
	k := newKeyState(incSpec)
	if next, rem := k.advance(t0); !next.IsZero() || !rem.IsZero() {
		t.Fatalf("idle advance = %v, %v", next, rem)
	}
	raiseAt(k, t0)
	if next, _ := k.advance(t0); !next.Equal(at(2 * time.Minute)) {
		t.Fatalf("in grace next = %v, want grace end", next)
	}
	k.advance(at(2 * time.Minute))
	if next, _ := k.advance(at(2 * time.Minute)); !next.Equal(at(6 * time.Hour)) {
		t.Fatalf("open next = %v, want first reminder", next)
	}
	resolveAt(k, at(time.Hour))
	if next, _ := k.advance(at(time.Hour)); !next.Equal(at(time.Hour + DefaultResolveHold)) {
		t.Fatalf("in hold next = %v, want hold end", next)
	}
	if next, _ := k.advance(at(2 * time.Hour)); !next.IsZero() {
		t.Fatalf("after the incident next = %v, want zero", next)
	}

	ev := newKeyState(evSpec)
	notifyAt(ev, t0)
	if next, _ := ev.advance(t0); !next.IsZero() {
		t.Fatalf("event after emit next = %v, want zero", next)
	}
	notifyAt(ev, at(10*time.Second))
	if next, _ := ev.advance(at(10 * time.Second)); !next.Equal(at(time.Minute)) {
		t.Fatalf("event pending next = %v, want cooldown end", next)
	}
}

// Review I2: one advance applies every timer that is due, in order.
func TestAdvanceFiresSeveralTimers(t *testing.T) {
	t.Parallel()
	t.Run("grace and hold end silently", func(t *testing.T) {
		t.Parallel()
		k := newKeyState(incSpec)
		raiseAt(k, t0)
		resolveAt(k, at(30*time.Second))
		next, rem := k.advance(at(time.Hour))
		if !next.IsZero() || !rem.IsZero() {
			t.Fatalf("advance = %v, %v; want zero, zero", next, rem)
		}
		wantKind(t, k.want(), 0, msgNone)
		if _, open := k.snapshot(); open {
			t.Fatal("incident still open")
		}
	})
	t.Run("hold before a reminder resolves", func(t *testing.T) {
		t.Parallel()
		k := openIncident(t, incSpec, 7)
		resolveAt(k, at(time.Hour))
		next, rem := k.advance(at(7 * time.Hour))
		if !next.IsZero() || !rem.IsZero() {
			t.Fatalf("advance = %v, %v; want zero, zero", next, rem)
		}
		wantKind(t, k.want(), 2, msgResolved)
	})
	t.Run("two reminders in one call", func(t *testing.T) {
		t.Parallel()
		k := openIncident(t, incSpec)
		next, rem := k.advance(at(31 * time.Hour))
		if !rem.Equal(at(30*time.Hour)) || !next.Equal(at(54*time.Hour)) {
			t.Fatalf("advance = %v, %v; want next +54h, reminderDue +30h", next, rem)
		}
		w := k.want()
		wantKind(t, w, 3, msgReminder)
		wantText(t, w, "⚠️ Still ongoing: Backend down\n\nThe bot is paused.\n\nSince: 2026-12-10 08:05 UTC (1d 6h)")
	})
}

// Review I3: a raise during a hold that started inside the grace keeps the
// original grace deadline.
func TestRaiseDuringHoldInsideGraceWaitsForGrace(t *testing.T) {
	t.Parallel()
	k := newKeyState(incSpec)
	raiseAt(k, t0)
	resolveAt(k, at(30*time.Second))
	raiseAt(k, at(60*time.Second))
	wantKind(t, k.want(), 0, msgNone)
	wantKind(t, tick(k, at(119*time.Second)), 0, msgNone)
	w := tick(k, at(120*time.Second))
	wantKind(t, w, 1, msgOpen)
	if !w.wantedAt.Equal(at(120 * time.Second)) {
		t.Fatalf("wantedAt = %v, want +120s", w.wantedAt)
	}
}

// TestRandomizedLastMessageMatchesState drives the key with random raises,
// resolves and time steps against a sequential worker model whose sends can
// fail and can complete after the state moved on. When the condition
// settles and every send succeeds, each admin's last delivered message must
// match the final state: an open or reminder if raised, else nothing or a
// resolved message.
func TestRandomizedLastMessageMatchesState(t *testing.T) {
	t.Parallel()
	admins := []int64{7, 9, 11}
	type send struct {
		admin int64
		w     wanted
	}
	for seed := uint64(1); seed <= 500; seed++ {
		rng := rand.New(rand.NewPCG(seed, 0)) //nolint:gosec // fixed seeds, reproducible model
		k := newKeyState(incSpec)
		now := t0
		got := map[int64]uint64{}
		last := map[int64]msgKind{}
		pick := func() *send {
			w := k.want()
			if w.kind == msgNone {
				return nil
			}
			for _, i := range rng.Perm(len(admins)) {
				a := admins[i]
				if got[a] < w.version && (w.only == nil || w.only[a]) {
					return &send{a, w}
				}
			}

			return nil
		}
		complete := func(s *send) {
			got[s.admin] = s.w.version
			last[s.admin] = s.w.kind
			k.markDelivered(s.admin, s.w.version, s.w.kind)
		}
		var inflight *send
		for range 300 {
			now = now.Add(time.Duration(rng.IntN(240)) * time.Second)
			k.advance(now)
			switch rng.IntN(4) {
			case 0:
				k.raise(now, Fields{})
			case 1:
				k.resolve(now)
			case 2:
				if inflight == nil {
					inflight = pick()
				}
			case 3:
				if inflight != nil && rng.IntN(3) != 0 {
					complete(inflight)
				}
				inflight = nil
			}
		}
		if inflight != nil {
			complete(inflight)
		}
		raised := rng.IntN(2) == 0
		k.advance(now)
		if raised {
			k.raise(now, Fields{})
		} else {
			k.resolve(now)
		}
		k.advance(now.Add(time.Hour))
		for s := pick(); s != nil; s = pick() {
			complete(s)
		}
		for _, a := range admins {
			l, ok := last[a]
			stillOpen := ok && (l == msgOpen || l == msgReminder)
			if raised != stillOpen {
				t.Fatalf("seed %d: admin %d last message kind %d (delivered %v), condition raised %v", seed, a, l, ok, raised)
			}
		}
	}
}

func TestReminderScheduleNeverStalls(t *testing.T) {
	t.Parallel()
	// A since far enough back to saturate durations must not loop forever.
	k := newKeyState(incSpec)
	k.raise(t0, Fields{Since: time.Date(1, 1, 2, 0, 0, 0, 0, time.UTC)})
	k.advance(at(2 * time.Minute))
	k.advance(at(100 * time.Hour))
	if k.want().version == 0 {
		t.Fatal("open never became wanted")
	}
}
