package state

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestAvailabilityString(t *testing.T) {
	t.Parallel()

	for a, want := range map[Availability]string{
		Available: "available", Unavailable: "unavailable", Incompatible: "incompatible", 0: "unknown",
	} {
		if got := a.String(); got != want {
			t.Errorf("Availability(%d).String() = %q, want %q", int(a), got, want)
		}
	}
}

func TestAvailabilityCellSetKeepsSinceForSameState(t *testing.T) {
	t.Parallel()

	t0 := time.Unix(100, 0)
	c := NewAvailabilityCell(AvailabilityStatus{State: Available, Since: t0})

	prev, changed := c.Set(AvailabilityStatus{State: Available, Since: t0.Add(time.Hour)})
	if changed || prev.Since != t0 || c.Status().Since != t0 {
		t.Fatalf("same-state Set = %+v, %v; status %+v; want unchanged with Since %v", prev, changed, c.Status(), t0)
	}

	t1 := t0.Add(time.Minute)
	prev, changed = c.Set(AvailabilityStatus{State: Unavailable, Since: t1})
	if !changed || prev != (AvailabilityStatus{State: Available, Since: t0}) {
		t.Fatalf("Set(Unavailable) = %+v, %v; want the Available status and a change", prev, changed)
	}
	if got := c.Status(); got != (AvailabilityStatus{State: Unavailable, Since: t1}) {
		t.Fatalf("Status() = %+v", got)
	}
}

func TestAvailabilityCellChangedClosesOnce(t *testing.T) {
	t.Parallel()

	c := NewAvailabilityCell(AvailabilityStatus{State: Available})
	before := c.Changed()
	if c.Changed() != before {
		t.Fatal("Changed() returned another channel without a change")
	}

	c.Set(AvailabilityStatus{State: Available, Since: time.Unix(1, 0)})
	select {
	case <-before:
		t.Fatal("a same-state Set closed the channel")
	default:
	}

	c.Set(AvailabilityStatus{State: Unavailable})
	select {
	case <-before:
	default:
		t.Fatal("the channel taken before the change is not closed")
	}

	after := c.Changed()
	select {
	case <-after:
		t.Fatal("the channel taken after the change is already closed")
	default:
	}
	c.Set(AvailabilityStatus{State: Unavailable})
	select {
	case <-after:
		t.Fatal("a same-state Set closed the new channel")
	default:
	}
}

func TestAlwaysAvailable(t *testing.T) {
	t.Parallel()

	src := AlwaysAvailable()
	if got := src.Status(); got != (AvailabilityStatus{State: Available}) {
		t.Fatalf("Status() = %+v", got)
	}
	select {
	case <-src.Changed():
		t.Fatal("Changed() closed")
	default:
	}
	if err := WaitAvailable(t.Context(), src); err != nil {
		t.Fatalf("WaitAvailable: %v", err)
	}
}

func TestWaitAvailable(t *testing.T) {
	t.Parallel()

	t.Run("available returns at once", func(t *testing.T) {
		t.Parallel()
		c := NewAvailabilityCell(AvailabilityStatus{State: Available})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := WaitAvailable(ctx, c); err != nil {
			t.Fatalf("WaitAvailable: %v", err)
		}
	})

	t.Run("returns when set available", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			c := NewAvailabilityCell(AvailabilityStatus{State: Unavailable})
			done := make(chan error, 1)
			go func() { done <- WaitAvailable(t.Context(), c) }()
			synctest.Wait()
			select {
			case err := <-done:
				t.Fatalf("WaitAvailable returned early: %v", err)
			default:
			}

			c.Set(AvailabilityStatus{State: Incompatible})
			synctest.Wait()
			select {
			case err := <-done:
				t.Fatalf("WaitAvailable returned on an incompatible change: %v", err)
			default:
			}

			c.Set(AvailabilityStatus{State: Available})
			synctest.Wait()
			if err := <-done; err != nil {
				t.Fatalf("WaitAvailable: %v", err)
			}
		})
	})

	t.Run("returns ctx error on cancel", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			c := NewAvailabilityCell(AvailabilityStatus{State: Unavailable})
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- WaitAvailable(ctx, c) }()
			synctest.Wait()
			cancel()
			synctest.Wait()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("WaitAvailable = %v, want context.Canceled", err)
			}
		})
	})
}
