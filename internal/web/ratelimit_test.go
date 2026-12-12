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
		if _, ok := l.reserve("a"); !ok {
			t.Fatal("blocked before the limit")
		}
	}

	if _, ok := l.reserve("a"); ok {
		t.Fatal("allowed past the limit")
	}

	if _, ok := l.reserve("b"); !ok {
		t.Fatal("limit leaked to another key")
	}

	clock.advance(time.Minute + time.Second)

	if _, ok := l.reserve("a"); !ok {
		t.Fatal("still blocked after the window")
	}
}

func TestFailureLimiterReleaseHandsBackAnAttempt(t *testing.T) {
	t.Parallel()

	clock := &testClock{t: time.Unix(1_000_000, 0)}
	l := newFailureLimiter(2, time.Hour, clock.now)

	first, _ := l.reserve("a")

	clock.advance(time.Second)

	if _, ok := l.reserve("a"); !ok {
		t.Fatal("second attempt blocked")
	}

	if _, ok := l.reserve("a"); ok {
		t.Fatal("allowed past the limit")
	}

	l.release("a", first)

	if _, ok := l.reserve("a"); !ok {
		t.Fatal("a released attempt still counts")
	}

	// Releasing an attempt that is no longer held changes nothing.
	l.release("a", first)
	l.release("missing", first)

	if _, ok := l.reserve("a"); ok {
		t.Fatal("a stale release freed a slot")
	}

	if n := l.size(); n != 1 {
		t.Fatalf("limiter holds %d keys, want 1", n)
	}
}

func TestFailureLimiterReleaseDropsAnEmptyKey(t *testing.T) {
	t.Parallel()

	clock := &testClock{t: time.Unix(1_000_000, 0)}
	l := newFailureLimiter(2, time.Minute, clock.now)

	at, _ := l.reserve("a")
	l.release("a", at)

	if n := l.size(); n != 0 {
		t.Fatalf("limiter holds %d keys after the only attempt was released", n)
	}
}

func TestFailureLimiterBoundsMemory(t *testing.T) {
	t.Parallel()

	clock := &testClock{t: time.Unix(1_000_000, 0)}
	l := newFailureLimiter(3, time.Minute, clock.now)

	for i := range maxLimiterKeys * 2 {
		clock.advance(time.Millisecond)
		l.reserve(string(rune('a'+i%26)) + time.Duration(i).String())
	}

	if n := l.size(); n > maxLimiterKeys {
		t.Fatalf("limiter holds %d keys, cap %d", n, maxLimiterKeys)
	}
}

func TestFailureLimiterReleaseOfTwinAttemptsFreesOne(t *testing.T) {
	t.Parallel()

	clock := &testClock{t: time.Unix(1_000_000, 0)}
	l := newFailureLimiter(2, time.Minute, clock.now)

	at, _ := l.reserve("a")
	l.reserve("a")
	l.release("a", at)

	if _, ok := l.reserve("a"); !ok {
		t.Fatal("releasing one of two attempts with the same time freed nothing")
	}

	if _, ok := l.reserve("a"); ok {
		t.Fatal("releasing one of two attempts with the same time freed both")
	}
}
