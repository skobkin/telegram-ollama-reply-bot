package adminalert

import "time"

// Snapshot is the alerter's state for display.
type Snapshot struct {
	// Open lists the incidents between their first raise and the end of
	// their hold, in grace or hold included, sorted by key.
	Open     []IncidentInfo
	Counters Counters
}

// Counters count since New.
type Counters struct {
	// Raised and Resolved count incidents started and ended (an incident that
	// ended silently included).
	Raised, Resolved uint64
	// Events counts Notify calls on event keys.
	Events uint64
	// Sent and SendFailures count send attempts; a send aborted by Close is
	// neither.
	Sent, SendFailures uint64
	// Undelivered counts message versions reported through OnUndelivered.
	Undelivered uint64
}

// Snapshot returns the open incidents and the counters. It never waits for
// Telegram; after Close it describes the state as Close left it.
func (a *Alerter) Snapshot() Snapshot {
	a.mu.Lock()
	if !a.closed {
		now := time.Now()
		for _, key := range a.order {
			a.advanceKey(a.keys[key], now)
		}
	}
	s := Snapshot{Counters: a.counters}
	for _, key := range a.order {
		if info, open := a.keys[key].state.snapshot(); open {
			s.Open = append(s.Open, info)
		}
	}
	hooks := len(a.hooks) > 0
	a.mu.Unlock()
	if hooks {
		a.poke()
	}

	return s
}
