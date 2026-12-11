package web

import (
	"testing"
	"time"
)

func TestFailureLimiter(t *testing.T) {
	t.Parallel()

	clock := &testClock{t: time.Unix(1_000_000, 0)}
	l := newFailureLimiter(3, time.Minute, clock.now)

	for range 3 {
		if !l.allow("a") {
			t.Fatal("blocked before the limit")
		}

		l.fail("a")
	}

	if l.allow("a") {
		t.Fatal("allowed past the limit")
	}

	if !l.allow("b") {
		t.Fatal("limit leaked to another key")
	}

	clock.advance(time.Minute + time.Second)

	if !l.allow("a") {
		t.Fatal("still blocked after the window")
	}
}

func TestFailureLimiterBoundsMemory(t *testing.T) {
	t.Parallel()

	clock := &testClock{t: time.Unix(1_000_000, 0)}
	l := newFailureLimiter(3, time.Minute, clock.now)

	for i := range maxLimiterKeys * 2 {
		clock.advance(time.Millisecond)
		l.fail(string(rune('a'+i%26)) + time.Duration(i).String())
	}

	if n := l.size(); n > maxLimiterKeys {
		t.Fatalf("limiter holds %d keys, cap %d", n, maxLimiterKeys)
	}
}
