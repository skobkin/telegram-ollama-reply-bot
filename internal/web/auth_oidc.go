package web

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"sync"
	"time"

	"telegram-ollama-reply-bot/internal/web/auth/telegramoidc"
)

const (
	loginCookieName = "__Host-login"
	loginLifetime   = 10 * time.Minute
	// maxPendingLogins bounds the sign-ins in flight; the oldest is dropped.
	maxPendingLogins = 256
)

var errLoginFailed = errors.New("web: sign-in callback rejected")

// OIDCClient is the part of telegramoidc.Client the authenticator uses.
type OIDCClient interface {
	AuthCodeURL(r telegramoidc.Request) string
	Exchange(ctx context.Context, code string, r telegramoidc.Request) (telegramoidc.Identity, error)
}

type pendingLogin struct {
	req     telegramoidc.Request
	created time.Time
}

// OIDCAuthenticator signs administrators in through Telegram's OpenID
// Connect flow. The per-sign-in secrets (state, nonce, PKCE verifier) stay on
// the server, in memory, under a random ID carried by the __Host-login
// cookie: single use, ten minutes, bounded in number.
type OIDCAuthenticator struct {
	client OIDCClient
	now    func() time.Time

	mu sync.Mutex
	m  map[string]pendingLogin
}

// NewOIDCAuthenticator wraps an OIDC client. A nil now means time.Now.
func NewOIDCAuthenticator(client OIDCClient, now func() time.Time) *OIDCAuthenticator {
	if now == nil {
		now = time.Now
	}

	return &OIDCAuthenticator{client: client, now: now, m: map[string]pendingLogin{}}
}

// Start records a login and sends the browser to Telegram.
func (a *OIDCAuthenticator) Start(w http.ResponseWriter, r *http.Request) {
	req, err := telegramoidc.NewRequest()
	if err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)

		return
	}

	id, err := randomToken()
	if err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)

		return
	}

	a.store(id, req)

	http.SetCookie(w, &http.Cookie{
		Name:     loginCookieName,
		Value:    id,
		Path:     "/",
		MaxAge:   int(loginLifetime.Seconds()),
		HttpOnly: true,
		Secure:   true,
		// Lax: the callback is a top-level navigation back from Telegram.
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, a.client.AuthCodeURL(req), http.StatusSeeOther)
}

// Finish checks the callback against the login record and redeems the code.
func (a *OIDCAuthenticator) Finish(r *http.Request) (int64, error) {
	c, err := r.Cookie(loginCookieName)
	if err != nil {
		return 0, ErrNoPendingSignIn
	}

	// Taken first: whatever follows, the record cannot be used again.
	req, ok := a.take(c.Value)
	if !ok {
		return 0, ErrNoPendingSignIn
	}

	q := r.URL.Query()
	state, code := q.Get("state"), q.Get("code")

	if q.Get("error") != "" || code == "" || state == "" ||
		subtle.ConstantTimeCompare([]byte(state), []byte(req.State)) != 1 {
		return 0, errLoginFailed
	}

	identity, err := a.client.Exchange(r.Context(), code, req)
	if err != nil {
		return 0, err
	}

	if identity.UserID <= 0 {
		return 0, errLoginFailed
	}

	return identity.UserID, nil
}

func (a *OIDCAuthenticator) store(id string, req telegramoidc.Request) {
	now := a.now()

	a.mu.Lock()
	defer a.mu.Unlock()

	for k, p := range a.m {
		if now.Sub(p.created) > loginLifetime {
			delete(a.m, k)
		}
	}

	for len(a.m) >= maxPendingLogins {
		var (
			oldestID string
			oldest   time.Time
			found    bool
		)

		for k, p := range a.m {
			if !found || p.created.Before(oldest) {
				oldestID, oldest, found = k, p.created, true
			}
		}

		delete(a.m, oldestID)
	}

	a.m[id] = pendingLogin{req: req, created: now}
}

// take removes and returns a live login record.
func (a *OIDCAuthenticator) take(id string) (telegramoidc.Request, bool) {
	now := a.now()

	a.mu.Lock()
	defer a.mu.Unlock()

	p, ok := a.m[id]
	if !ok {
		return telegramoidc.Request{}, false
	}

	delete(a.m, id)

	if now.Sub(p.created) > loginLifetime {
		return telegramoidc.Request{}, false
	}

	return p.req, true
}

func (a *OIDCAuthenticator) pending() int {
	a.mu.Lock()
	defer a.mu.Unlock()

	return len(a.m)
}
