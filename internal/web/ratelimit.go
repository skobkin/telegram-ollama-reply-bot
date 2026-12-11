package web

import (
	"sync"
	"time"
)

const (
	// callbackFailureLimit failed callbacks from one address within
	// callbackFailureWindow end in 429 until the window passes.
	callbackFailureLimit  = 10
	callbackFailureWindow = time.Minute

	maxLimiterKeys = 1024
)

// failureLimiter counts failures per key within a sliding window. Keys are
// bounded: a flood from many addresses cannot grow it without limit.
type failureLimiter struct {
	limit  int
	window time.Duration
	now    func() time.Time

	mu sync.Mutex
	m  map[string][]time.Time
}

func newFailureLimiter(limit int, window time.Duration, now func() time.Time) *failureLimiter {
	return &failureLimiter{limit: limit, window: window, now: now, m: map[string][]time.Time{}}
}

// allow reports whether key is still under the limit.
func (l *failureLimiter) allow(key string) bool {
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	l.m[key] = l.pruneLocked(l.m[key], now)
	if len(l.m[key]) == 0 {
		delete(l.m, key)

		return true
	}

	return len(l.m[key]) < l.limit
}

// fail records one failure for key.
func (l *failureLimiter) fail(key string) {
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	if _, known := l.m[key]; !known && len(l.m) >= maxLimiterKeys {
		l.makeRoomLocked(now)
	}

	l.m[key] = append(l.pruneLocked(l.m[key], now), now)
}

func (l *failureLimiter) pruneLocked(times []time.Time, now time.Time) []time.Time {
	kept := times[:0]

	for _, t := range times {
		if now.Sub(t) < l.window {
			kept = append(kept, t)
		}
	}

	return kept
}

// makeRoomLocked drops expired keys, and the key whose latest failure is the
// oldest when that is not enough.
func (l *failureLimiter) makeRoomLocked(now time.Time) {
	for k, times := range l.m {
		if kept := l.pruneLocked(times, now); len(kept) == 0 {
			delete(l.m, k)
		} else {
			l.m[k] = kept
		}
	}

	if len(l.m) < maxLimiterKeys {
		return
	}

	var (
		oldestKey string
		oldest    time.Time
		found     bool
	)

	for k, times := range l.m {
		last := times[len(times)-1]
		if !found || last.Before(oldest) {
			oldestKey, oldest, found = k, last, true
		}
	}

	delete(l.m, oldestKey)
}

func (l *failureLimiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()

	return len(l.m)
}
