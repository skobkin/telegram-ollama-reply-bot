package web

import (
	"testing"
	"time"
)

func newTestSessions(t *testing.T) (*sessionStore, *testClock) {
	t.Helper()

	clock := &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}

	return newSessionStore(clock.now), clock
}

func TestSessionStoreCreateLookupDelete(t *testing.T) {
	t.Parallel()

	store, _ := newTestSessions(t)

	id, err := store.create(7)
	if err != nil {
		t.Fatal(err)
	}

	got, ok := store.lookup(id)
	if !ok || got.UserID != 7 || got.CSRF == "" || got.ID != id {
		t.Fatalf("lookup = %+v, %v", got, ok)
	}

	if _, ok := store.lookup("unknown"); ok {
		t.Fatal("unknown id found")
	}

	if _, ok := store.lookup(""); ok {
		t.Fatal("empty id found")
	}

	store.delete(id)

	if _, ok := store.lookup(id); ok {
		t.Fatal("deleted session found")
	}
}

func TestSessionStoreIDsAndTokensAreUnique(t *testing.T) {
	t.Parallel()

	store, _ := newTestSessions(t)
	ids, tokens := map[string]bool{}, map[string]bool{}

	for range 50 {
		id, err := store.create(1)
		if err != nil {
			t.Fatal(err)
		}

		s, _ := store.lookup(id)
		if ids[id] || tokens[s.CSRF] || id == s.CSRF {
			t.Fatal("duplicate id or token")
		}

		ids[id], tokens[s.CSRF] = true, true
	}
}

func TestSessionStoreCapEvictsOldest(t *testing.T) {
	t.Parallel()

	store, clock := newTestSessions(t)
	first, _ := store.create(1)

	var rest []string

	for range maxSessions - 1 {
		clock.advance(time.Second)

		id, _ := store.create(1)
		rest = append(rest, id)
	}

	if store.count() != maxSessions {
		t.Fatalf("count = %d, want %d", store.count(), maxSessions)
	}

	clock.advance(time.Second)

	newest, _ := store.create(1)

	if store.count() != maxSessions {
		t.Fatalf("count after overflow = %d, want %d", store.count(), maxSessions)
	}

	if _, ok := store.lookup(first); ok {
		t.Fatal("the oldest session must be evicted")
	}

	for _, id := range append(rest, newest) {
		if _, ok := store.lookup(id); !ok {
			t.Fatalf("session %q evicted, only the oldest should go", id)
		}
	}
}

func TestSessionStoreCapPrefersExpiredSessions(t *testing.T) {
	t.Parallel()

	store, clock := newTestSessions(t)
	oldest, _ := store.create(1)

	clock.advance(time.Hour)

	live := make([]string, 0, maxSessions-1)
	for range maxSessions - 1 {
		id, _ := store.create(1)
		live = append(live, id)
	}

	// Only the first session is past the idle limit.
	clock.advance(sessionIdleTimeout - time.Hour + time.Second)
	store.lookup(live[0]) // activity keeps one alive; the rest are within idle

	if _, err := store.create(1); err != nil {
		t.Fatal(err)
	}

	if _, ok := store.lookup(oldest); ok {
		t.Fatal("expired session must be gone")
	}

	if _, ok := store.lookup(live[1]); !ok {
		t.Fatal("a live session was evicted although an expired one was available")
	}
}

func TestSessionStoreExpiry(t *testing.T) {
	t.Parallel()

	store, clock := newTestSessions(t)
	id, _ := store.create(1)

	clock.advance(sessionIdleTimeout - time.Second)

	if _, ok := store.lookup(id); !ok {
		t.Fatal("expired too early")
	}

	clock.advance(sessionIdleTimeout - time.Second) // idle window restarted by the lookup

	if _, ok := store.lookup(id); !ok {
		t.Fatal("activity must extend the idle window")
	}

	clock.advance(sessionIdleTimeout + time.Second)

	if _, ok := store.lookup(id); ok {
		t.Fatal("idle session still valid")
	}

	if store.count() != 0 {
		t.Fatal("an expired session must be removed on lookup")
	}
}

func TestSessionStoreAbsoluteExpiry(t *testing.T) {
	t.Parallel()

	store, clock := newTestSessions(t)
	id, _ := store.create(1)

	for elapsed := time.Duration(0); elapsed+time.Hour <= sessionAbsoluteTimeout; elapsed += time.Hour {
		clock.advance(time.Hour)

		if elapsed+time.Hour < sessionAbsoluteTimeout {
			if _, ok := store.lookup(id); !ok {
				t.Fatalf("expired after %v", elapsed+time.Hour)
			}
		}
	}

	clock.advance(time.Second)

	if _, ok := store.lookup(id); ok {
		t.Fatal("session past the absolute limit still valid")
	}
}

func TestSessionStoreFlash(t *testing.T) {
	t.Parallel()

	store, _ := newTestSessions(t)
	id, _ := store.create(1)

	if f := store.popFlash(id); f != nil {
		t.Fatalf("flash = %+v, want none", f)
	}

	store.setFlash(id, Flash{Kind: "ok", Text: "hi"})

	if f := store.popFlash(id); f == nil || f.Text != "hi" {
		t.Fatalf("flash = %+v", f)
	}

	if f := store.popFlash(id); f != nil {
		t.Fatal("flash must be consumed")
	}

	store.setFlash("unknown", Flash{Text: "x"}) // must not panic
}
