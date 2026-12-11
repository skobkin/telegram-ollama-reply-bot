package web

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"telegram-ollama-reply-bot/internal/web/auth/telegramoidc"
)

const (
	loginCookieName = "__Host-login"
	loginLifetime   = 10 * time.Minute
)

var errLoginFailed = errors.New("web: sign-in callback rejected")

// OIDCClient is the part of telegramoidc.Client the authenticator uses.
type OIDCClient interface {
	AuthCodeURL(r telegramoidc.Request) string
	Exchange(ctx context.Context, code string, r telegramoidc.Request) (telegramoidc.Identity, error)
}

// pendingLogin is what the login cookie carries: the per-sign-in secrets and
// when they stop being good.
type pendingLogin struct {
	State    string `json:"s"`
	Verifier string `json:"v"`
	Nonce    string `json:"n"`
	Expires  int64  `json:"e"`
}

// OIDCAuthenticator signs administrators in through Telegram's OpenID
// Connect flow. A pending sign-in is stateless on the server: its secrets
// (state, nonce, PKCE verifier) and expiry travel in the __Host-login cookie,
// sealed with AES-256-GCM under a random key made at construction. Nothing is
// stored per start, so no number of starts can crowd out another browser's
// sign-in. A restart changes the key and ends the sign-ins in flight.
type OIDCAuthenticator struct {
	client OIDCClient
	now    func() time.Time
	aead   cipher.AEAD
}

// NewOIDCAuthenticator wraps an OIDC client. A nil now means time.Now. It
// panics only if the system cannot supply random bytes.
func NewOIDCAuthenticator(client OIDCClient, now func() time.Time) *OIDCAuthenticator {
	if now == nil {
		now = time.Now
	}

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(fmt.Sprintf("web: read random bytes for the sign-in key: %v", err))
	}

	block, err := aes.NewCipher(key)
	if err != nil { // unreachable: the key is 32 bytes
		panic(fmt.Sprintf("web: sign-in cipher: %v", err))
	}

	aead, err := cipher.NewGCM(block)
	if err != nil { // unreachable: AES has a 16-byte block
		panic(fmt.Sprintf("web: sign-in cipher: %v", err))
	}

	return &OIDCAuthenticator{client: client, now: now, aead: aead}
}

// RedirectOrigin is the origin of the authorization endpoint the browser is
// sent to, derived from the client's own configured URL.
func (a *OIDCAuthenticator) RedirectOrigin() string {
	return originOf(a.client.AuthCodeURL(telegramoidc.Request{}))
}

// Start seals the sign-in's secrets into the login cookie and sends the
// browser to Telegram. It fails only when random bytes are unavailable.
func (a *OIDCAuthenticator) Start(w http.ResponseWriter, r *http.Request) error {
	req, err := telegramoidc.NewRequest()
	if err != nil {
		return fmt.Errorf("sign-in request: %w", err)
	}

	value, err := a.seal(pendingLogin{
		State: req.State, Verifier: req.Verifier, Nonce: req.Nonce,
		Expires: a.now().Add(loginLifetime).Unix(),
	})
	if err != nil {
		return err
	}

	http.SetCookie(w, &http.Cookie{
		Name:     loginCookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   int(loginLifetime.Seconds()),
		HttpOnly: true,
		Secure:   true,
		// Lax: the callback is a top-level navigation back from Telegram.
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, a.client.AuthCodeURL(req), http.StatusSeeOther)

	return nil
}

// Finish checks the callback against the login cookie and redeems the code.
// A cookie that is missing, malformed, altered, sealed under another key or
// expired is "no pending sign-in". The caller expires the cookie once Finish
// has run, whatever the outcome. The cookie itself can be replayed within its lifetime, but the
// authorization code it must accompany is single use at the provider.
func (a *OIDCAuthenticator) Finish(r *http.Request) (int64, error) {
	c, err := r.Cookie(loginCookieName)
	if err != nil {
		return 0, ErrNoPendingSignIn
	}

	p, ok := a.open(c.Value)
	if !ok || a.now().Unix() > p.Expires {
		return 0, ErrNoPendingSignIn
	}

	q := r.URL.Query()
	state, code := q.Get("state"), q.Get("code")

	if q.Get("error") != "" || code == "" || state == "" ||
		subtle.ConstantTimeCompare([]byte(state), []byte(p.State)) != 1 {
		return 0, errLoginFailed
	}

	req := telegramoidc.Request{State: p.State, Verifier: p.Verifier, Nonce: p.Nonce}

	identity, err := a.client.Exchange(r.Context(), code, req)
	if err != nil {
		return 0, err
	}

	if identity.UserID <= 0 {
		return 0, errLoginFailed
	}

	return identity.UserID, nil
}

// seal encrypts and authenticates p: a random nonce, then the ciphertext, as
// unpadded base64url. The cookie's name is bound in as associated data.
func (a *OIDCAuthenticator) seal(p pendingLogin) (string, error) {
	plain, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("encode sign-in cookie: %w", err)
	}

	nonce := make([]byte, a.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("sign-in cookie nonce: %w", err)
	}

	sealed := a.aead.Seal(nonce, nonce, plain, []byte(loginCookieName))

	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

// open reverses seal; false for anything that is not a cookie this
// authenticator sealed.
func (a *OIDCAuthenticator) open(value string) (pendingLogin, bool) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil || len(raw) < a.aead.NonceSize()+a.aead.Overhead() {
		return pendingLogin{}, false
	}

	nonce, sealed := raw[:a.aead.NonceSize()], raw[a.aead.NonceSize():]

	plain, err := a.aead.Open(nil, nonce, sealed, []byte(loginCookieName))
	if err != nil {
		return pendingLogin{}, false
	}

	var p pendingLogin
	if err := json.Unmarshal(plain, &p); err != nil || p.State == "" {
		return pendingLogin{}, false
	}

	return p, true
}
