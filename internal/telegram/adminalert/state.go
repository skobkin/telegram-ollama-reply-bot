package adminalert

import (
	"maps"
	"time"
)

// Reminder schedule, counted from the incident's since (Ruling 4).
const (
	firstReminder = 6 * time.Hour
	reminderEvery = 24 * time.Hour
	// lossReminder warns before Telegram starts dropping updates.
	lossReminder = 20 * time.Hour
)

// msgKind is the kind of message a key wants delivered.
type msgKind int

const (
	msgNone msgKind = iota
	msgOpen
	msgReminder
	msgResolved
	msgEvent
)

// wanted is the message a key currently wants delivered. version only grows;
// kind msgNone means nothing is wanted. A version names one kind and text;
// only of a resolved version may still change (see markDelivered).
type wanted struct {
	version uint64
	kind    msgKind
	// text is rendered; a resolved text has no still-open line (the worker
	// adds it at send time).
	text string
	// only is nil for every recipient; for resolved it holds the admins owed
	// a resolved message when the incident ended (Ruling 6).
	only map[int64]bool
	// wantedAt is when this version became wanted: the due time of the timer
	// that produced it, or the time of the call.
	wantedAt time.Time
}

// IncidentInfo describes one open incident for Snapshot.
type IncidentInfo struct {
	Key   Key
	Since time.Time
	// Notified is true once at least one administrator has received the
	// open message or a reminder of this incident; a send that timed out and
	// only may have arrived does not count.
	Notified bool
	// Resolving is true during the resolve hold.
	Resolving bool
}

// incident is a condition between its first raise and the end of the hold
// that completes it.
type incident struct {
	since    time.Time
	graceEnd time.Time // fixed at the first raise (Ruling 3)
	// graceDone is set once graceEnd has passed, raised or not.
	graceDone bool
	raised    bool
	// holdEnd and resolvedAt are set while the incident is not raised.
	holdEnd    time.Time
	resolvedAt time.Time
	// openVersion is the version of the open message; zero until wanted.
	openVersion  uint64
	nextReminder time.Time // zero when none is scheduled
	// notified: an administrator received the open or a reminder.
	notified bool
}

// ended remembers the last incident whose open was wanted, while its end (a
// resolved message, or nothing) is still the wanted message, so that a
// delivery of an open or reminder reported after the end still earns the
// administrator the resolved message.
type ended struct {
	text    string // the resolved text
	endedAt time.Time
}

// eventState combines repeated notifications (Ruling 11).
type eventState struct {
	emitted  bool
	lastEmit time.Time
	pending  int       // notifications since the last emitted message
	lastAt   time.Time // the newest pending notification
	due      time.Time // when the pending message is emitted; zero when none
	// trailing: the pending message ends a cooldown and carries the count.
	trailing bool
}

// keyState is the alert state machine of one key. It has no clock and no
// locking: every method takes the time explicitly and the caller serialises
// access. Callers call advance before raise, resolve, notify, want and
// snapshot.
type keyState struct {
	spec Spec
	cur  wanted
	inc  *incident
	// prev is set from the end of an incident whose open was wanted until
	// the next open is wanted; while set, the current version is that end.
	prev *ended
	// owed holds the admins whose last delivered message of this key was an
	// open or a reminder (Ruling 6). It spans incidents: a new open that
	// supersedes a pending resolved message does not clear it.
	owed map[int64]bool
	ev   eventState
}

func newKeyState(spec Spec) *keyState {
	return &keyState{spec: spec, owed: map[int64]bool{}}
}

// raise opens an incident or cancels its hold. It reports whether the key's
// state changed in any way (wanted message or timers); a repeated raise of a
// raised incident changes nothing and keeps the original since (Ruling 12).
func (k *keyState) raise(now time.Time, f Fields) (changed bool) {
	if k.spec.Kind != KindIncident {
		return false
	}
	if k.inc == nil {
		since := now
		if !f.Since.IsZero() && f.Since.Before(now) {
			since = f.Since
		}
		k.inc = &incident{
			since:    since,
			graceEnd: now.Add(k.spec.Grace),
			raised:   true,
		}
		if !k.inc.graceEnd.After(now) {
			k.inc.graceDone = true
			k.wantOpen(now)
		}

		return true
	}
	if k.inc.raised {
		return false
	}
	// A raise during the hold cancels it (Ruling 3); if the grace ended
	// during the hold, the open is wanted at once.
	k.inc.raised = true
	k.inc.holdEnd = time.Time{}
	k.inc.resolvedAt = time.Time{}
	if k.inc.graceDone && k.inc.openVersion == 0 {
		k.wantOpen(now)
	}

	return true
}

// resolve starts the hold of a raised incident. It reports whether the
// key's state changed; resolving an incident that is not raised does not
// restart the hold.
func (k *keyState) resolve(now time.Time) (changed bool) {
	if k.spec.Kind != KindIncident || k.inc == nil || !k.inc.raised {
		return false
	}
	k.inc.raised = false
	k.inc.resolvedAt = now
	k.inc.holdEnd = now.Add(k.spec.ResolveHold)
	if !k.inc.holdEnd.After(now) {
		k.endIncident(now)
	}

	return true
}

// completeHold ends an incident in its hold at now, as if the hold had run
// out (Close: the condition is known clear). A raised incident is left alone.
func (k *keyState) completeHold(now time.Time) {
	if k.inc != nil && !k.inc.raised {
		k.endIncident(now)
	}
}

// notify records one occurrence of an event. It reports whether the key's
// state changed, which is always the case for an event key.
func (k *keyState) notify(now time.Time) (changed bool) {
	if k.spec.Kind != KindEvent {
		return false
	}
	ev := &k.ev
	ev.pending++
	ev.lastAt = now
	if !ev.due.IsZero() {
		return true
	}
	ev.trailing = ev.emitted && now.Before(ev.lastEmit.Add(k.spec.Cooldown))
	if ev.trailing {
		ev.due = ev.lastEmit.Add(k.spec.Cooldown)
	} else {
		ev.due = now.Add(k.spec.Grace)
	}
	if !ev.due.After(now) {
		k.emitEvent(now)
	}

	return true
}

// advance applies every timer due at now, oldest first; callers call it
// before raise/resolve/notify/want/snapshot. next is the earliest future
// timer (zero when none); reminderDue is the due time of the latest reminder
// made wanted in this call (zero when none), so a late call that spans
// several reminders reports one.
func (k *keyState) advance(now time.Time) (next, reminderDue time.Time) {
	for {
		due := k.nextTimer()
		if due.IsZero() || due.After(now) {
			return due, reminderDue
		}
		if k.fire(due) {
			reminderDue = due
		}
	}
}

// nextTimer returns the earliest pending timer, or zero.
func (k *keyState) nextTimer() time.Time {
	var next time.Time
	consider := func(t time.Time) {
		if !t.IsZero() && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	if inc := k.inc; inc != nil {
		if !inc.graceDone {
			consider(inc.graceEnd)
		}
		if inc.openVersion != 0 {
			consider(inc.nextReminder)
		}
		if !inc.raised {
			consider(inc.holdEnd)
		}
	}
	consider(k.ev.due)

	return next
}

// fire applies the timers due at exactly due, in the order grace, reminder,
// hold, event. Each step clears or moves its timer, so advance always makes
// progress. It reports whether a reminder became wanted.
func (k *keyState) fire(due time.Time) (reminder bool) {
	if inc := k.inc; inc != nil {
		if !inc.graceDone && !inc.graceEnd.After(due) {
			inc.graceDone = true
			if inc.raised {
				k.wantOpen(due)
			}
		}
		if inc.openVersion != 0 && !inc.nextReminder.IsZero() && !inc.nextReminder.After(due) {
			inc.nextReminder = k.reminderAfter(due)
			// A reminder due during the hold is skipped (Ruling 4).
			if inc.raised {
				k.setWanted(msgReminder, renderReminder(k.spec, inc.since, due), nil, due)
				reminder = true
			}
		}
		if !inc.raised && !inc.holdEnd.After(due) {
			k.endIncident(due)
		}
	}
	if !k.ev.due.IsZero() && !k.ev.due.After(due) {
		k.emitEvent(due)
	}

	return reminder
}

// wantOpen makes the open message wanted. It supersedes a pending resolved
// message of the previous incident (Ruling 6).
func (k *keyState) wantOpen(at time.Time) {
	inc := k.inc
	k.setWanted(msgOpen, renderOpen(k.spec, inc.since), nil, at)
	inc.openVersion = k.cur.version
	inc.nextReminder = k.reminderAfter(at)
	k.prev = nil
}

// endIncident completes the hold. An incident whose open was never wanted
// ends silently and leaves the wanted message alone. Otherwise the resolved
// message is wanted for the owed administrators; when there are none,
// nothing is wanted, so a stale open is never sent.
func (k *keyState) endIncident(at time.Time) {
	inc := k.inc
	k.inc = nil
	if inc.openVersion == 0 {
		return
	}
	text := renderResolved(k.spec, inc.since, inc.resolvedAt, nil)
	if len(k.owed) > 0 {
		k.setWanted(msgResolved, text, maps.Clone(k.owed), at)
	} else {
		k.setWanted(msgNone, "", nil, at)
	}
	k.prev = &ended{text: text, endedAt: at}
}

func (k *keyState) emitEvent(at time.Time) {
	ev := &k.ev
	more := 0
	if ev.trailing {
		more = ev.pending
	}
	k.setWanted(msgEvent, renderEvent(k.spec, more, ev.lastAt), nil, at)
	ev.emitted = true
	ev.lastEmit = at
	ev.pending = 0
	ev.due = time.Time{}
	ev.trailing = false
}

func (k *keyState) setWanted(kind msgKind, text string, only map[int64]bool, at time.Time) {
	k.cur = wanted{version: k.cur.version + 1, kind: kind, text: text, only: only, wantedAt: at}
}

// reminderAfter returns the first reminder time strictly after t, or zero
// when the schedule cannot move past t (a since so old that durations
// saturate).
func (k *keyState) reminderAfter(t time.Time) time.Time {
	since := k.inc.since
	next := since.Add(firstReminder)
	if !next.After(t) {
		n := t.Sub(next)/reminderEvery + 1
		next = next.Add(n * reminderEvery)
	}
	if k.spec.UpdateLossWarning {
		if w := since.Add(lossReminder); w.After(t) && w.Before(next) {
			next = w
		}
	}
	if !next.After(t) {
		return time.Time{}
	}

	return next
}

// want returns the message the key currently wants delivered; only is a
// copy.
func (k *keyState) want() wanted {
	w := k.cur
	if w.only != nil {
		w.only = maps.Clone(w.only)
	}

	return w
}

// markDelivered records that adminID received version, of the given kind.
// The worker calls it for every successful send, in delivery order per admin,
// including sends that finished after the wanted version moved on. An open
// or a reminder makes the admin owed a resolved message; a resolved message
// settles it, also for a newer resolved message still wanted. When the open
// or reminder is reported while the end of its incident is the wanted
// message, the admin joins the resolved recipients
// without a version change, or, when nobody else was owed, the resolved
// message becomes wanted as a new version, wanted since the incident ended.
// A zero, future or inconsistent version, or any other kind, is ignored.
// An open or a reminder of the current incident marks it notified.
func (k *keyState) markDelivered(adminID int64, version uint64, kind msgKind) {
	if !k.markOwed(adminID, version, kind) {
		return
	}
	if inc := k.inc; inc != nil && inc.openVersion != 0 && version >= inc.openVersion &&
		(kind == msgOpen || kind == msgReminder) {
		inc.notified = true
	}
}

// markMaybeDelivered records a send of version that timed out and may have
// arrived: like markDelivered, except that the incident is not marked
// notified.
func (k *keyState) markMaybeDelivered(adminID int64, version uint64, kind msgKind) {
	k.markOwed(adminID, version, kind)
}

// markOwed applies the owed bookkeeping of markDelivered and reports whether
// version and kind were accepted.
func (k *keyState) markOwed(adminID int64, version uint64, kind msgKind) bool {
	if version == 0 || version > k.cur.version || (version == k.cur.version && kind != k.cur.kind) {
		return false
	}
	switch kind {
	case msgResolved:
		delete(k.owed, adminID)
		// A late resolved of an older version settles the admin for a newer
		// resolved too: the opens in between never reached them, since sends
		// to one admin are in order. Possible only with a hold shorter than a
		// send. An emptied only still means nobody, not everyone.
		if version < k.cur.version && k.cur.kind == msgResolved {
			delete(k.cur.only, adminID)
		}
	case msgOpen, msgReminder:
		k.owed[adminID] = true
		if k.prev == nil {
			return true
		}
		if k.cur.kind == msgResolved {
			k.cur.only[adminID] = true
		} else {
			k.setWanted(msgResolved, k.prev.text, map[int64]bool{adminID: true}, k.prev.endedAt)
		}
	}

	return true
}

// openTitle reports the title for the still-open line: an incident whose
// open is wanted and whose resolved message is not, including one in its
// hold, which may still be raised again without a new message.
func (k *keyState) openTitle() (title string, open bool) {
	if k.inc == nil || k.inc.openVersion == 0 {
		return "", false
	}

	return k.spec.Title, true
}

// snapshot describes the open incident, in grace or hold included.
func (k *keyState) snapshot() (info IncidentInfo, open bool) {
	if k.inc == nil {
		return IncidentInfo{}, false
	}

	return IncidentInfo{
		Key:       k.spec.Key,
		Since:     k.inc.since,
		Notified:  k.inc.notified,
		Resolving: !k.inc.raised,
	}, true
}
