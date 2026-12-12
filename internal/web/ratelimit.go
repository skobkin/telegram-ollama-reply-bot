package web

import (
	"sync"
	"time"
)

const (
	// callbackFailureLimit failed or still running callbacks from one
	// address within callbackFailureWindow end in 429 until the window passes.
	callbackFailureLimit  = 10
	callbackFailureWindow = time.Minute

	maxLimiterKeys = 1024
)

// failureLimiter counts attempts per key within a sliding window: an attempt
// is counted when it starts and handed back when it turns out not to be a
// failure. Keys are bounded: a flood from many addresses cannot grow it
// without limit.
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

// reserve counts one attempt for key before it runs, and reports false,
// counting nothing, when key is already at the limit. Checking and counting in
// one step keeps attempts made at the same time from all passing the check
// before any of them is counted. An attempt that turns out not to be a failure
// is handed back with release, passing the returned time.
func (l *failureLimiter) reserve(key string) (time.Time, bool) {
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	times := l.pruneLocked(l.m[key], now)
	if len(times) >= l.limit {
		l.m[key] = times

		return time.Time{}, false
	}

	if _, known := l.m[key]; !known && len(l.m) >= maxLimiterKeys {
		l.makeRoomLocked(now)
	}

	l.m[key] = append(times, now)

	return now, true
}

// release hands back an attempt reserved at the given time. It does nothing
// when the attempt is no longer held: expired, or its key was dropped to make
// room. A dropped key also loses an attempt that then fails; that takes more
// than maxLimiterKeys keys at once, where the cap matters more.
func (l *failureLimiter) release(key string, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()

	times, ok := l.m[key]
	if !ok {
		return
	}

	for i := len(times) - 1; i >= 0; i-- {
		if times[i].Equal(at) {
			times = append(times[:i], times[i+1:]...)

			break
		}
	}

	if len(times) == 0 {
		delete(l.m, key)
	} else {
		l.m[key] = times
	}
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

// makeRoomLocked drops expired keys, and the key whose latest attempt is the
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
