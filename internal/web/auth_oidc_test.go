package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/web/auth/telegramoidc"
)

type fakeOIDC struct {
	identity telegramoidc.Identity
	err      error
	got      []telegramoidc.Request
	codes    []string
}

func (f *fakeOIDC) AuthCodeURL(r telegramoidc.Request) string {
	return "https://oauth.example.test/auth?state=" + url.QueryEscape(r.State) + "&nonce=" + url.QueryEscape(r.Nonce)
}

func (f *fakeOIDC) Exchange(_ context.Context, code string, r telegramoidc.Request) (telegramoidc.Identity, error) {
	f.codes = append(f.codes, code)
	f.got = append(f.got, r)

	return f.identity, f.err
}

// startLogin runs Start and returns the login cookie and the state sent to
// the provider.
func startLogin(t *testing.T, a *OIDCAuthenticator) (*http.Cookie, string) {
	t.Helper()

	rec := httptest.NewRecorder()
	if err := a.Start(rec, httptest.NewRequest(http.MethodPost, testPublicURL+"/auth/login", nil)); err != nil {
		t.Fatalf("Start: %v", err)
	}

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("Start status = %d", rec.Code)
	}

	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}

	var login *http.Cookie

	for _, c := range rec.Result().Cookies() {
		if c.Name == loginCookieName {
			login = c
		}
	}

	if login == nil {
		t.Fatal("Start set no login cookie")
	}

	return login, loc.Query().Get("state")
}

func callbackRequest(login *http.Cookie, query string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, testPublicURL+"/auth/callback?"+query, nil)
	if login != nil {
		req.AddCookie(login)
	}

	return req
}

func TestOIDCStartSetsHardenedLoginCookieAndRedirects(t *testing.T) {
	t.Parallel()

	a := NewOIDCAuthenticator(&fakeOIDC{}, time.Now)
	login, state := startLogin(t, a)

	if login.Name != "__Host-login" || login.Path != "/" || login.Domain != "" || !login.HttpOnly || !login.Secure || login.SameSite != http.SameSiteLaxMode {
		t.Fatalf("login cookie attributes wrong: %+v", login)
	}

	if login.MaxAge != int(loginLifetime.Seconds()) {
		t.Fatalf("MaxAge = %d, want %d", login.MaxAge, int(loginLifetime.Seconds()))
	}

	if state == "" {
		t.Fatal("no state sent to the provider")
	}

	// The value is sealed: none of the secrets is readable in it.
	_, state2 := startLogin(t, a)
	if strings.Contains(login.Value, state) || strings.Contains(login.Value, state2) {
		t.Fatalf("the login cookie carries the state in the clear: %q", login.Value)
	}
}

func TestOIDCFinishReturnsUserIDAfterStateMatch(t *testing.T) {
	t.Parallel()

	client := &fakeOIDC{identity: telegramoidc.Identity{UserID: 555, Name: "Someone"}}
	a := NewOIDCAuthenticator(client, time.Now)
	login, state := startLogin(t, a)

	id, err := a.Finish(callbackRequest(login, "code=abc&state="+url.QueryEscape(state)))
	if err != nil || id != 555 {
		t.Fatalf("Finish = %d, %v", id, err)
	}

	if len(client.codes) != 1 || client.codes[0] != "abc" || client.got[0].State != state || client.got[0].Verifier == "" || client.got[0].Nonce == "" {
		t.Fatalf("Exchange got %v %+v", client.codes, client.got)
	}
}

func TestOIDCFinishRejectsBadCallbacksWithoutExchange(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		query func(state string) string
		login bool
	}{
		{"wrong state", func(string) string { return "code=abc&state=forged" }, true},
		{"empty state", func(string) string { return "code=abc&state=" }, true},
		{"missing state", func(string) string { return "code=abc" }, true},
		{"missing code", func(s string) string { return "state=" + s }, true},
		{"provider error", func(s string) string { return "error=access_denied&state=" + s }, true},
		{"no login cookie", func(s string) string { return "code=abc&state=" + s }, false},
	}

	for _, tc := range tests {
		client := &fakeOIDC{identity: telegramoidc.Identity{UserID: 1}}
		a := NewOIDCAuthenticator(client, time.Now)
		login, state := startLogin(t, a)

		if !tc.login {
			login = nil
		}

		id, err := a.Finish(callbackRequest(login, tc.query(url.QueryEscape(state))))
		if err == nil || id != 0 {
			t.Errorf("%s: Finish = %d, %v; want an error", tc.name, id, err)
		}

		// Only a callback that held no valid login cookie is "no pending
		// sign-in"; one that did is a real failure and is rate limited.
		if noCookie := errors.Is(err, ErrNoPendingSignIn); noCookie == tc.login {
			t.Errorf("%s: errors.Is(err, ErrNoPendingSignIn) = %v, want %v", tc.name, noCookie, !tc.login)
		}

		if len(client.codes) != 0 {
			t.Errorf("%s: Exchange was called", tc.name)
		}
	}
}

func TestOIDCLoginCookieExpires(t *testing.T) {
	t.Parallel()

	clock := &testClock{t: time.Unix(2_000_000, 0)}
	client := &fakeOIDC{identity: telegramoidc.Identity{UserID: 9}}
	a := NewOIDCAuthenticator(client, clock.now)
	login, state := startLogin(t, a)

	clock.advance(loginLifetime + time.Second)

	if _, err := a.Finish(callbackRequest(login, "code=abc&state="+url.QueryEscape(state))); !errors.Is(err, ErrNoPendingSignIn) {
		t.Fatalf("expired cookie: got %v, want ErrNoPendingSignIn", err)
	}

	if len(client.codes) != 0 {
		t.Fatal("Exchange called for an expired cookie")
	}
}

func TestOIDCExchangeFailureIsReturned(t *testing.T) {
	t.Parallel()

	client := &fakeOIDC{err: errors.New("boom")}
	a := NewOIDCAuthenticator(client, time.Now)
	login, state := startLogin(t, a)

	if id, err := a.Finish(callbackRequest(login, "code=abc&state="+url.QueryEscape(state))); err == nil || id != 0 {
		t.Fatalf("Finish = %d, %v", id, err)
	}
}

func TestOIDCNonPositiveUserIDIsRejected(t *testing.T) {
	t.Parallel()

	client := &fakeOIDC{identity: telegramoidc.Identity{UserID: 0}}
	a := NewOIDCAuthenticator(client, time.Now)
	login, state := startLogin(t, a)

	if id, err := a.Finish(callbackRequest(login, "code=abc&state="+url.QueryEscape(state))); err == nil || id != 0 {
		t.Fatalf("Finish = %d, %v; a zero user ID is not an identity", id, err)
	}
}

func TestOIDCRedirectOriginIsTheAuthEndpointOrigin(t *testing.T) {
	t.Parallel()

	a := NewOIDCAuthenticator(&fakeOIDC{}, time.Now)
	if got := a.RedirectOrigin(); got != "https://oauth.example.test" {
		t.Fatalf("RedirectOrigin = %q", got)
	}

	// The real client's default auth endpoint, not a second hard-coded copy.
	client, err := telegramoidc.New(telegramoidc.Config{BotID: 1, ClientSecret: "s", RedirectURL: testPublicURL + "/auth/callback"})
	if err != nil {
		t.Fatal(err)
	}

	if got := NewOIDCAuthenticator(client, time.Now).RedirectOrigin(); got != "https://oauth.telegram.org" {
		t.Fatalf("RedirectOrigin with the default client = %q", got)
	}
}

func TestOIDCCookieIsSealedWithAKeyPerAuthenticator(t *testing.T) {
	t.Parallel()

	client := &fakeOIDC{identity: telegramoidc.Identity{UserID: 9}}
	a := NewOIDCAuthenticator(client, time.Now)
	other := NewOIDCAuthenticator(client, time.Now)
	login, state := startLogin(t, a)
	query := "code=abc&state=" + url.QueryEscape(state)

	// Another instance (a restart, or another bot) has another key.
	if _, err := other.Finish(callbackRequest(login, query)); !errors.Is(err, ErrNoPendingSignIn) {
		t.Fatalf("a cookie sealed under another key: got %v, want ErrNoPendingSignIn", err)
	}

	if len(client.codes) != 0 {
		t.Fatal("Exchange called for a cookie of another key")
	}
}

func TestOIDCTamperedAndMalformedCookiesAreRefused(t *testing.T) {
	t.Parallel()

	client := &fakeOIDC{identity: telegramoidc.Identity{UserID: 9}}
	a := NewOIDCAuthenticator(client, time.Now)
	login, state := startLogin(t, a)
	query := "code=abc&state=" + url.QueryEscape(state)

	flip := func(v string, at int) string {
		b := []byte(v)
		if b[at] == 'A' {
			b[at] = 'B'
		} else {
			b[at] = 'A'
		}

		return string(b)
	}

	for name, value := range map[string]string{
		"flipped first byte":  flip(login.Value, 0),
		"flipped middle byte": flip(login.Value, len(login.Value)/2),
		"flipped last byte":   flip(login.Value, len(login.Value)-1),
		"truncated":           login.Value[:len(login.Value)-4],
		"extended":            login.Value + "AAAA",
		"empty":               "",
		"too short":           "AAAA",
		"not base64":          "!!!!not base64 at all!!!!",
		"the state itself":    state,
	} {
		c := &http.Cookie{Name: loginCookieName, Value: value, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
		if _, err := a.Finish(callbackRequest(c, query)); !errors.Is(err, ErrNoPendingSignIn) {
			t.Errorf("%s: got %v, want ErrNoPendingSignIn", name, err)
		}
	}

	if len(client.codes) != 0 {
		t.Fatal("Exchange called for a bad cookie")
	}

	// The untouched cookie still works: nothing above spent it.
	if _, err := a.Finish(callbackRequest(login, query)); err != nil {
		t.Fatalf("untouched cookie: %v", err)
	}
}

func TestOIDCStateMismatchWithAValidCookieIsARealFailure(t *testing.T) {
	t.Parallel()

	client := &fakeOIDC{identity: telegramoidc.Identity{UserID: 9}}
	a := NewOIDCAuthenticator(client, time.Now)
	login, _ := startLogin(t, a)

	_, err := a.Finish(callbackRequest(login, "code=abc&state=forged"))
	if err == nil || errors.Is(err, ErrNoPendingSignIn) {
		t.Fatalf("got %v, want a failure that counts toward the limiter", err)
	}
}

// Nothing is kept on the server, so any number of starts leaves another
// browser's pending sign-in alone.
func TestOIDCManyStartsDoNotAffectAnotherPendingSignIn(t *testing.T) {
	t.Parallel()

	client := &fakeOIDC{identity: telegramoidc.Identity{UserID: 5}}
	a := NewOIDCAuthenticator(client, time.Now)
	login, state := startLogin(t, a)

	for range 2000 {
		startLogin(t, a)
	}

	if id, err := a.Finish(callbackRequest(login, "code=abc&state="+url.QueryEscape(state))); err != nil || id != 5 {
		t.Fatalf("Finish = %d, %v after many other starts", id, err)
	}
}

// The authenticator clears nothing itself (Finish has no response); the
// callback handler always expires the cookie, on success and on every failure.
func TestCallbackAlwaysClearsTheLoginCookie(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		query    string
		identity telegramoidc.Identity
		status   int
	}{
		"success":        {"code=c&state=%s", telegramoidc.Identity{UserID: testAdminID}, http.StatusSeeOther},
		"state mismatch": {"code=c&state=forged", telegramoidc.Identity{UserID: testAdminID}, http.StatusBadRequest},
		"not an admin":   {"code=c&state=%s", telegramoidc.Identity{UserID: 7}, http.StatusForbidden},
	} {
		h := newOIDCHarness(t, &fakeOIDC{identity: tc.identity})

		rec := h.post("/auth/login", url.Values{})
		login := cookieNamed(rec, loginCookieName)

		if rec.Code != http.StatusSeeOther || login == nil {
			t.Fatalf("%s: start = %d, cookie %v", name, rec.Code, login)
		}

		loc, _ := url.Parse(rec.Header().Get("Location"))
		query := strings.Replace(tc.query, "%s", url.QueryEscape(loc.Query().Get("state")), 1)

		rec = h.get("/auth/callback?"+query, withCookies(login))
		if rec.Code != tc.status {
			t.Errorf("%s: callback = %d, want %d", name, rec.Code, tc.status)
		}

		if c := cookieNamed(rec, loginCookieName); c == nil || c.MaxAge >= 0 || c.Value != "" {
			t.Errorf("%s: login cookie not cleared: %+v", name, c)
		}
	}
}

func TestSignInStartsAreNotLimited(t *testing.T) {
	t.Parallel()

	h := newOIDCHarness(t, &fakeOIDC{identity: telegramoidc.Identity{UserID: testAdminID}})

	// An administrator starts first; then one address (the reverse proxy,
	// for every client) floods the start route.
	rec := h.post("/auth/login", url.Values{}, withRemote("203.0.113.9:1"))
	admin := cookieNamed(rec, loginCookieName)
	loc, _ := url.Parse(rec.Header().Get("Location"))

	for range 500 {
		if rec := h.post("/auth/login", url.Values{}, withRemote("198.51.100.1:2")); rec.Code != http.StatusSeeOther {
			t.Fatalf("a start was refused: %d", rec.Code)
		}
	}

	rec = h.get("/auth/callback?code=c&state="+url.QueryEscape(loc.Query().Get("state")), withCookies(admin))
	if rec.Code != http.StatusSeeOther || cookieNamed(rec, sessionCookieName) == nil {
		t.Fatalf("the administrator's sign-in was disturbed: %d", rec.Code)
	}
}

func TestSignInStartFailureIsAnErrorPage(t *testing.T) {
	t.Parallel()

	h := newHarnessAuth(t, &fakeAuth{userID: testAdminID, startErr: errTest})

	rec := h.post("/auth/login", url.Values{})
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "Something went wrong") {
		t.Fatalf("got %d %q, want the 500 error page", rec.Code, rec.Body.String())
	}
}
