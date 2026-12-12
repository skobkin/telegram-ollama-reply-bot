package adminalert

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Key identifies one alert source. Sources declare typed constants.
type Key string

// Kind says how a key is reported.
type Kind int

const (
	// KindIncident is a condition that starts and ends: Raise and Resolve.
	KindIncident Kind = iota + 1
	// KindEvent is a one-off occurrence: Notify.
	KindEvent
)

// DefaultResolveHold is the hold sources should use for incidents. Spec
// values are literal: a zero ResolveHold means no hold.
const DefaultResolveHold = 2 * time.Minute

// Spec is the constant description of one alert key.
type Spec struct {
	Key Key
	// Kind selects the incident or event behavior.
	Kind Kind
	// Title is a constant, required, single-line summary.
	Title string
	// Hint is a constant explanation; it may be empty.
	Hint string
	// Grace delays the first message after the first raise or notify.
	Grace time.Duration
	// ResolveHold delays the "resolved" message; incidents only.
	ResolveHold time.Duration
	// Cooldown combines repeated events into one later message; events only.
	Cooldown time.Duration
	// UpdateLossWarning adds the Telegram update-loss line; incidents only.
	UpdateLossWarning bool
}

// Fields are the typed values a source passes to Raise and Notify. Error
// text, chat content and prompts are deliberately not representable.
type Fields struct {
	// Since is when the condition started; the zero value means absent.
	Since time.Time
}

func (s Spec) validate() error {
	switch {
	case s.Key == "":
		return errors.New("empty key")
	case s.Title == "":
		return fmt.Errorf("key %q: empty title", s.Key)
	case strings.ContainsAny(s.Title, "\r\n"):
		return fmt.Errorf("key %q: newline in title", s.Key)
	case s.Kind != KindIncident && s.Kind != KindEvent:
		return fmt.Errorf("key %q: unknown kind %d", s.Key, s.Kind)
	case s.Grace < 0:
		return fmt.Errorf("key %q: negative grace", s.Key)
	case s.ResolveHold < 0:
		return fmt.Errorf("key %q: negative resolve hold", s.Key)
	case s.Cooldown < 0:
		return fmt.Errorf("key %q: negative cooldown", s.Key)
	}
	if s.Kind == KindEvent {
		if s.ResolveHold != 0 {
			return fmt.Errorf("key %q: resolve hold on an event", s.Key)
		}
		if s.UpdateLossWarning {
			return fmt.Errorf("key %q: update loss warning on an event", s.Key)
		}
	} else if s.Cooldown != 0 {
		return fmt.Errorf("key %q: cooldown on an incident", s.Key)
	}

	return nil
}
