package web

import (
	"fmt"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

func newTestPending() (*pendingImports, *testClock) {
	clock := &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}

	return newPendingImports(clock.now), clock
}

func TestPendingImportsKeepOneSlotPerSession(t *testing.T) {
	t.Parallel()

	p, _ := newTestPending()

	first, err := p.put("s1", adminconfig.Snapshot{AppVersion: "one"}, "fp1", true)
	if err != nil {
		t.Fatal(err)
	}

	second, err := p.put("s1", adminconfig.Snapshot{AppVersion: "two"}, "fp2", false)
	if err != nil {
		t.Fatal(err)
	}

	other, err := p.put("s2", adminconfig.Snapshot{}, "fp3", false)
	if err != nil {
		t.Fatal(err)
	}

	if first == second || p.count() != 2 {
		t.Fatalf("tokens equal=%v, count=%d", first == second, p.count())
	}

	if _, ok := p.get("s1", first); ok {
		t.Error("the replaced import is still reachable")
	}

	got, ok := p.get("s1", second)
	if !ok || got.Snapshot.AppVersion != "two" || got.Fingerprint != "fp2" || got.Encrypted {
		t.Errorf("s1 holds %+v", got)
	}

	// A token belongs to its own session.
	if _, ok := p.get("s1", other); ok {
		t.Error("s1 accepted the token of s2")
	}

	if _, ok := p.get("s1", ""); ok {
		t.Error("an empty token was accepted")
	}

	p.drop("s1")

	if _, ok := p.get("s1", second); ok || p.count() != 1 {
		t.Errorf("drop left the slot: count=%d", p.count())
	}
}

func TestPendingImportsExpire(t *testing.T) {
	t.Parallel()

	p, clock := newTestPending()

	token, _ := p.put("s1", adminconfig.Snapshot{}, "fp", false)

	clock.advance(pendingImportTTL)

	if _, ok := p.get("s1", token); !ok {
		t.Fatal("expired at the TTL itself")
	}

	clock.advance(time.Second)

	if _, ok := p.get("s1", token); ok || p.count() != 0 {
		t.Errorf("an expired import survived: count=%d", p.count())
	}

	// Expired slots of other sessions are collected on the next put.
	_, _ = p.put("old", adminconfig.Snapshot{}, "fp", false)

	clock.advance(pendingImportTTL + time.Second)

	_, _ = p.put("new", adminconfig.Snapshot{}, "fp", false)

	if p.count() != 1 {
		t.Errorf("count = %d, want only the new import", p.count())
	}
}

func TestPendingImportsAreBounded(t *testing.T) {
	t.Parallel()

	p, clock := newTestPending()

	var firstToken string

	for i := range maxPendingImports + 5 {
		token, err := p.put(fmt.Sprintf("s%d", i), adminconfig.Snapshot{}, "fp", false)
		if err != nil {
			t.Fatal(err)
		}

		if i == 0 {
			firstToken = token
		}

		clock.advance(time.Second)
	}

	if p.count() != maxPendingImports {
		t.Errorf("count = %d, want %d", p.count(), maxPendingImports)
	}

	if _, ok := p.get("s0", firstToken); ok {
		t.Error("the oldest import was kept over newer ones")
	}
}

func TestPendingImportsRefreshIssuesANewTokenAndKeepsTheExpiry(t *testing.T) {
	t.Parallel()

	p, clock := newTestPending()

	token, _ := p.put("s1", adminconfig.Snapshot{}, "old", false)

	clock.advance(10 * time.Minute)

	if _, ok := p.refresh("s1", "wrong", "new"); ok {
		t.Fatal("refresh accepted the wrong token")
	}

	fresh, ok := p.refresh("s1", token, "new")
	if !ok || fresh == "" || fresh == token {
		t.Fatalf("refresh = %q, %v", fresh, ok)
	}

	if _, ok := p.get("s1", token); ok {
		t.Error("the old token still works after a refresh")
	}

	got, ok := p.get("s1", fresh)
	if !ok || got.Fingerprint != "new" {
		t.Fatalf("after refresh: %+v ok=%v", got, ok)
	}

	// The expiry still counts from the upload.
	clock.advance(6 * time.Minute)

	if _, ok := p.get("s1", fresh); ok {
		t.Error("a refresh extended the lifetime")
	}
}

func TestPendingImportsRefreshRefusesAnExpiredImport(t *testing.T) {
	t.Parallel()

	p, clock := newTestPending()

	token, _ := p.put("s1", adminconfig.Snapshot{}, "old", false)

	clock.advance(pendingImportTTL + time.Second)

	if fresh, ok := p.refresh("s1", token, "new"); ok || fresh != "" {
		t.Errorf("an expired import was refreshed: %q, %v", fresh, ok)
	}

	if p.count() != 0 {
		t.Error("the expired import is still held")
	}
}

func TestSessionEndTellsTheStore(t *testing.T) {
	t.Parallel()

	clock := &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	st := newSessionStore(clock.now)

	var ended []string

	st.onEnd = func(id string) { ended = append(ended, id) }

	a, _ := st.create(1)
	b, _ := st.create(1)

	st.delete(a)
	st.delete(a) // already gone: no second notice

	clock.advance(sessionIdleTimeout + time.Second)

	if _, ok := st.lookup(b); ok {
		t.Fatal("expired session found")
	}

	if len(ended) != 2 || ended[0] != a || ended[1] != b {
		t.Errorf("ended = %v, want [%s %s]", ended, a, b)
	}
}
