package state

import (
	"context"
	"sync"
	"time"
)

// Availability is whether the history backend can serve requests.
type Availability int

const (
	// Available means the backend answers.
	Available Availability = iota + 1
	// Unavailable means the backend cannot be reached.
	Unavailable
	// Incompatible means the backend rejects the bot's credentials or speaks
	// another protocol; only an operator can fix it.
	Incompatible
)

// String returns the lower-case name used in logs; the zero value is "unknown".
func (a Availability) String() string {
	switch a {
	case Available:
		return "available"
	case Unavailable:
		return "unavailable"
	case Incompatible:
		return "incompatible"
	default:
		return "unknown"
	}
}

// AvailabilityStatus is an Availability and when it began.
type AvailabilityStatus struct {
	State Availability
	Since time.Time
}

// AvailabilitySource reports whether the history backend can serve. Callers
// take Changed() before reading Status() so no change is missed.
type AvailabilitySource interface {
	Status() AvailabilityStatus
	// Changed returns a channel that is closed at the next State change.
	Changed() <-chan struct{}
}

type alwaysAvailable struct{}

func (alwaysAvailable) Status() AvailabilityStatus { return AvailabilityStatus{State: Available} }

// Changed returns a nil channel: it never closes.
func (alwaysAvailable) Changed() <-chan struct{} { return nil }

// AlwaysAvailable is the source of a backend that cannot fail, such as the
// in-process memory store: Available with a zero Since, and Changed never
// closes.
func AlwaysAvailable() AvailabilitySource { return alwaysAvailable{} }

// WaitAvailable blocks until src is Available and returns nil, or returns
// ctx.Err() when ctx ends first. An Available source returns at once.
func WaitAvailable(ctx context.Context, src AvailabilitySource) error {
	for {
		changed := src.Changed()
		if src.Status().State == Available {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// AvailabilityCell is a settable AvailabilitySource for implementations.
type AvailabilityCell struct {
	mu      sync.Mutex
	status  AvailabilityStatus
	changed chan struct{}
}

// NewAvailabilityCell returns a cell holding initial.
func NewAvailabilityCell(initial AvailabilityStatus) *AvailabilityCell {
	return &AvailabilityCell{status: initial, changed: make(chan struct{})}
}

// Status returns the current status.
func (c *AvailabilityCell) Status() AvailabilityStatus {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.status
}

// Changed returns a channel closed by the next State change. A channel taken
// before a change is closed by it; one taken after it is a new channel.
func (c *AvailabilityCell) Changed() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.changed
}

// Set changes the status when s.State differs from the current State (a
// same-State Set keeps the original Since) and reports the previous status and
// whether it changed.
func (c *AvailabilityCell) Set(s AvailabilityStatus) (prev AvailabilityStatus, changed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	prev = c.status
	if s.State == prev.State {
		return prev, false
	}
	c.status = s
	close(c.changed)
	c.changed = make(chan struct{})

	return prev, true
}
