package state

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestEpochPinFirstBindWins(t *testing.T) {
	t.Parallel()

	var p EpochPin
	if got := p.Epoch(); got != "" {
		t.Fatalf("Epoch() of a new pin = %q, want empty", got)
	}
	if !p.Bind("") {
		t.Fatal("Bind(\"\") on an unbound pin = false, want true")
	}
	if got := p.Epoch(); got != "" {
		t.Fatalf("Bind(\"\") bound the pin to %q", got)
	}
	if !p.Bind("a") {
		t.Fatal("first Bind(a) = false, want true")
	}
	if !p.Bind("a") {
		t.Fatal("Bind(a) again = false, want true")
	}
	if p.Bind("b") {
		t.Fatal("Bind(b) on a pin bound to a = true, want false")
	}
	if !p.Bind("") {
		t.Fatal("Bind(\"\") on a bound pin = false, want true")
	}
	if got := p.Epoch(); got != "a" {
		t.Fatalf("Epoch() = %q, want a", got)
	}
}

func TestEpochPinFailKeepsFirstError(t *testing.T) {
	t.Parallel()

	var p EpochPin
	if err := p.Err(); err != nil {
		t.Fatalf("Err() of a new pin = %v", err)
	}
	p.Fail(nil)
	if err := p.Err(); err != nil {
		t.Fatalf("Fail(nil) set %v", err)
	}
	p.Fail(ErrEpochChanged)
	p.Fail(ErrIncompatible)
	if err := p.Err(); !errors.Is(err, ErrEpochChanged) {
		t.Fatalf("Err() = %v, want %v", err, ErrEpochChanged)
	}
}

func TestWithEpochPinReusesThePin(t *testing.T) {
	t.Parallel()

	if p := EpochPinFrom(t.Context()); p != nil {
		t.Fatalf("EpochPinFrom(no pin) = %p, want nil", p)
	}
	ctx, p := WithEpochPin(t.Context())
	if p == nil {
		t.Fatal("WithEpochPin returned a nil pin")
	}
	if got := EpochPinFrom(ctx); got != p {
		t.Fatalf("EpochPinFrom = %p, want %p", got, p)
	}
	ctx2, p2 := WithEpochPin(ctx)
	if p2 != p || ctx2 != ctx {
		t.Fatal("WithEpochPin on a pinned context made a new pin")
	}
}

func TestCarryEpochPin(t *testing.T) {
	t.Parallel()

	type key struct{}
	dst := context.WithValue(context.Background(), key{}, "dst")
	if got := CarryEpochPin(dst, t.Context()); got != dst {
		t.Fatal("CarryEpochPin without a pin changed dst")
	}
	src, p := WithEpochPin(t.Context())
	carried := CarryEpochPin(dst, src)
	if got := EpochPinFrom(carried); got != p {
		t.Fatalf("carried pin = %p, want %p", got, p)
	}
	if carried.Value(key{}) != "dst" {
		t.Fatal("CarryEpochPin lost dst's values")
	}
}

func TestNilEpochPinIsSafe(t *testing.T) {
	t.Parallel()

	var p *EpochPin
	if !p.Bind("a") {
		t.Fatal("nil Bind = false, want true")
	}
	if got := p.Epoch(); got != "" {
		t.Fatalf("nil Epoch() = %q", got)
	}
	p.Fail(ErrEpochChanged)
	if err := p.Err(); err != nil {
		t.Fatalf("nil Err() = %v", err)
	}
}

func TestEpochPinConcurrentBind(t *testing.T) {
	t.Parallel()

	var p EpochPin
	var wg sync.WaitGroup
	won := make(chan string, 8)
	for i := range 8 {
		epoch := string(rune('a' + i))
		wg.Go(func() {
			if p.Bind(epoch) {
				won <- epoch
			}
			p.Fail(ErrEpochChanged)
		})
	}
	wg.Wait()
	close(won)
	var winners []string
	for e := range won {
		winners = append(winners, e)
	}
	if len(winners) != 1 || winners[0] != p.Epoch() {
		t.Fatalf("winners %v, epoch %q: want exactly the bound one", winners, p.Epoch())
	}
	if !errors.Is(p.Err(), ErrEpochChanged) {
		t.Fatalf("Err() = %v", p.Err())
	}
}
