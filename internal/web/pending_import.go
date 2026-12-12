package web

import (
	"crypto/subtle"
	"sync"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

const (
	// pendingImportTTL is how long a reviewed import waits for its
	// confirmation.
	pendingImportTTL = 15 * time.Minute
	// maxPendingImports bounds the memory the slots hold: each one is a
	// parsed snapshot (at most a few MiB of settings and prompts). Session
	// count is capped too, so this only matters if many admins review at once.
	maxPendingImports = 16
)

// pendingImport is an uploaded backup that was decoded and validated and now
// waits for the admin to confirm the review. It holds the parsed snapshot
// only: never the uploaded file and never the passphrase.
type pendingImport struct {
	// Token proves the confirmation comes from the review page of this
	// import (and session); it is random and never reused.
	Token    string
	Snapshot adminconfig.Snapshot
	// Fingerprint identifies the configuration the review was computed
	// against; applying fails when it no longer matches.
	Fingerprint string
	// Encrypted says whether the file was encrypted, for the review page.
	Encrypted bool
	created   time.Time
}

// pendingImports keeps at most one pending import per web session, in memory
// only. A slot ends on apply, cancel, expiry, or when its session ends.
type pendingImports struct {
	now func() time.Time

	mu sync.Mutex
	m  map[string]*pendingImport
}

func newPendingImports(now func() time.Time) *pendingImports {
	return &pendingImports{now: now, m: map[string]*pendingImport{}}
}

func (p *pendingImports) expired(item *pendingImport, now time.Time) bool {
	return now.Sub(item.created) > pendingImportTTL
}

// put stores the session's pending import, replacing an earlier one, and
// returns the token that confirms it.
func (p *pendingImports) put(sessionID string, snap adminconfig.Snapshot, fingerprint string, encrypted bool) (string, error) {
	token, err := randomToken()
	if err != nil {
		return "", err
	}

	now := p.now()

	p.mu.Lock()
	defer p.mu.Unlock()

	delete(p.m, sessionID)

	for id, item := range p.m {
		if p.expired(item, now) {
			delete(p.m, id)
		}
	}

	for len(p.m) >= maxPendingImports {
		p.evictOldestLocked()
	}

	p.m[sessionID] = &pendingImport{Token: token, Snapshot: snap, Fingerprint: fingerprint, Encrypted: encrypted, created: now}

	return token, nil
}

func (p *pendingImports) evictOldestLocked() {
	var (
		oldestID string
		oldest   time.Time
		found    bool
	)

	for id, item := range p.m {
		if !found || item.created.Before(oldest) {
			oldestID, oldest, found = id, item.created, true
		}
	}

	if found {
		delete(p.m, oldestID)
	}
}

// get returns the session's pending import when token is its token and it has
// not expired; an expired one is dropped. The token is compared in constant
// time.
func (p *pendingImports) get(sessionID, token string) (pendingImport, bool) {
	now := p.now()

	p.mu.Lock()
	defer p.mu.Unlock()

	item, ok := p.m[sessionID]
	if !ok {
		return pendingImport{}, false
	}

	if p.expired(item, now) {
		delete(p.m, sessionID)

		return pendingImport{}, false
	}

	if token == "" || subtle.ConstantTimeCompare([]byte(item.Token), []byte(token)) != 1 {
		return pendingImport{}, false
	}

	return *item, true
}

// refresh records the fingerprint of a new review of the same snapshot, after
// the configuration changed under it, and issues a new token for that review:
// the token of the review that went stale is spent, so a repeated submit of
// the old confirmation cannot apply what the admin has not seen. The expiry
// still counts from the upload. It fails for a wrong token or an expired
// import (which is dropped).
func (p *pendingImports) refresh(sessionID, token, fingerprint string) (string, bool) {
	next, err := randomToken()
	if err != nil {
		return "", false
	}

	now := p.now()

	p.mu.Lock()
	defer p.mu.Unlock()

	item, ok := p.m[sessionID]
	if !ok {
		return "", false
	}

	if p.expired(item, now) {
		delete(p.m, sessionID)

		return "", false
	}

	if subtle.ConstantTimeCompare([]byte(item.Token), []byte(token)) != 1 {
		return "", false
	}

	item.Token, item.Fingerprint = next, fingerprint

	return next, true
}

// drop ends the session's pending import, if any.
func (p *pendingImports) drop(sessionID string) {
	p.mu.Lock()
	delete(p.m, sessionID)
	p.mu.Unlock()
}

func (p *pendingImports) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	return len(p.m)
}
