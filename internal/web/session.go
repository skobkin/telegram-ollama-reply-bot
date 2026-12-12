package web

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"sync"
	"time"
)

const (
	sessionCookieName = "__Host-session"

	sessionIdleTimeout     = 2 * time.Hour
	sessionAbsoluteTimeout = 12 * time.Hour
	maxSessions            = 64

	randomBytes = 32
)

// Flash is a one-time message shown on the next page the admin opens. It is
// kept on the session, so it survives the redirect that follows a POST.
type Flash struct {
	// Kind is "ok", "warn" or "error"; it only selects the styling.
	Kind string
	Text string
}

// sessionInfo is a copy of a session as seen by one request.
type sessionInfo struct {
	ID     string
	UserID int64
	CSRF   string
}

type session struct {
	userID   int64
	csrf     string
	created  time.Time
	lastSeen time.Time
	flash    *Flash
}

// sessionStore keeps the signed-in sessions in memory: they end when the bot
// restarts, and nothing about them is persisted.
type sessionStore struct {
	now func() time.Time

	// onEnd, when set, is told of every session that ends (sign-out,
	// expiry, eviction) so that state kept per session can go with it. It
	// runs with the store locked and must not call back into the store.
	onEnd func(id string)

	mu sync.Mutex
	m  map[string]*session
}

// removeLocked ends a session; the caller holds mu.
func (st *sessionStore) removeLocked(id string) {
	if _, ok := st.m[id]; !ok {
		return
	}

	delete(st.m, id)

	if st.onEnd != nil {
		st.onEnd(id)
	}
}

func newSessionStore(now func() time.Time) *sessionStore {
	return &sessionStore{now: now, m: map[string]*session{}}
}

func randomToken() (string, error) {
	b := make([]byte, randomBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (s *session) expired(now time.Time) bool {
	return now.Sub(s.lastSeen) > sessionIdleTimeout || now.Sub(s.created) > sessionAbsoluteTimeout
}

// create starts a session for an already authorised user and returns its ID.
// At the cap, expired sessions go first, then the oldest one.
func (st *sessionStore) create(userID int64) (string, error) {
	id, err := randomToken()
	if err != nil {
		return "", err
	}

	csrf, err := randomToken()
	if err != nil {
		return "", err
	}

	now := st.now()

	st.mu.Lock()
	defer st.mu.Unlock()

	if len(st.m) >= maxSessions {
		st.purgeExpiredLocked(now)
	}

	for len(st.m) >= maxSessions {
		st.evictOldestLocked()
	}

	st.m[id] = &session{userID: userID, csrf: csrf, created: now, lastSeen: now}

	return id, nil
}

func (st *sessionStore) purgeExpiredLocked(now time.Time) {
	for id, s := range st.m {
		if s.expired(now) {
			st.removeLocked(id)
		}
	}
}

func (st *sessionStore) evictOldestLocked() {
	var (
		oldestID string
		oldest   time.Time
		found    bool
	)

	for id, s := range st.m {
		if !found || s.created.Before(oldest) {
			oldestID, oldest, found = id, s.created, true
		}
	}

	if found {
		st.removeLocked(oldestID)
	}
}

// lookup returns the live session for id and restarts its idle window. An
// expired session is removed.
func (st *sessionStore) lookup(id string) (sessionInfo, bool) {
	if id == "" {
		return sessionInfo{}, false
	}

	now := st.now()

	st.mu.Lock()
	defer st.mu.Unlock()

	s, ok := st.m[id]
	if !ok {
		return sessionInfo{}, false
	}

	if s.expired(now) {
		st.removeLocked(id)

		return sessionInfo{}, false
	}

	s.lastSeen = now

	return sessionInfo{ID: id, UserID: s.userID, CSRF: s.csrf}, true
}

func (st *sessionStore) delete(id string) {
	st.mu.Lock()
	st.removeLocked(id)
	st.mu.Unlock()
}

func (st *sessionStore) count() int {
	st.mu.Lock()
	defer st.mu.Unlock()

	return len(st.m)
}

func (st *sessionStore) setFlash(id string, f Flash) {
	st.mu.Lock()
	defer st.mu.Unlock()

	if s, ok := st.m[id]; ok {
		s.flash = &f
	}
}

// popFlash returns the pending flash message, if any, and clears it.
func (st *sessionStore) popFlash(id string) *Flash {
	st.mu.Lock()
	defer st.mu.Unlock()

	s, ok := st.m[id]
	if !ok {
		return nil
	}

	f := s.flash
	s.flash = nil

	return f
}

func sessionCookie(id string) *http.Cookie {
	return &http.Cookie{
		Name:     sessionCookieName,
		Value:    id,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		// A session cookie: it goes with the browser session, and the
		// server-side limits end the session regardless.
	}
}

func expiredCookie(name string) *http.Cookie {
	return &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	}
}
