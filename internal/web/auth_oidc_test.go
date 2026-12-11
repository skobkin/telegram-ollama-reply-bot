package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	a.Start(rec, httptest.NewRequest(http.MethodPost, testPublicURL+"/auth/login", nil))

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

	if len(login.Value) < 43 {
		t.Fatalf("login id too short: %q", login.Value)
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

		// Only a callback that held no live login record is "no pending
		// sign-in"; one that did is a real failure and is rate limited.
		if noRecord := errors.Is(err, ErrNoPendingSignIn); noRecord == tc.login {
			t.Errorf("%s: errors.Is(err, ErrNoPendingSignIn) = %v, want %v", tc.name, noRecord, !tc.login)
		}

		if len(client.codes) != 0 {
			t.Errorf("%s: Exchange was called", tc.name)
		}
	}
}

func TestOIDCLoginRecordIsSingleUse(t *testing.T) {
	t.Parallel()

	client := &fakeOIDC{identity: telegramoidc.Identity{UserID: 9}}
	a := NewOIDCAuthenticator(client, time.Now)
	login, state := startLogin(t, a)
	query := "code=abc&state=" + url.QueryEscape(state)

	if _, err := a.Finish(callbackRequest(login, query)); err != nil {
		t.Fatal(err)
	}

	if _, err := a.Finish(callbackRequest(login, query)); !errors.Is(err, ErrNoPendingSignIn) {
		t.Fatalf("a login record must not be reusable, got %v", err)
	}

	if len(client.codes) != 1 {
		t.Fatalf("Exchange called %d times", len(client.codes))
	}
}

func TestOIDCBadStateBurnsTheRecord(t *testing.T) {
	t.Parallel()

	client := &fakeOIDC{identity: telegramoidc.Identity{UserID: 9}}
	a := NewOIDCAuthenticator(client, time.Now)
	login, state := startLogin(t, a)

	if _, err := a.Finish(callbackRequest(login, "code=abc&state=forged")); err == nil {
		t.Fatal("forged state accepted")
	}

	if _, err := a.Finish(callbackRequest(login, "code=abc&state="+url.QueryEscape(state))); err == nil {
		t.Fatal("record survived a failed attempt")
	}
}

func TestOIDCLoginRecordExpires(t *testing.T) {
	t.Parallel()

	clock := &testClock{t: time.Unix(2_000_000, 0)}
	client := &fakeOIDC{identity: telegramoidc.Identity{UserID: 9}}
	a := NewOIDCAuthenticator(client, clock.now)
	login, state := startLogin(t, a)

	clock.advance(loginLifetime + time.Second)

	if _, err := a.Finish(callbackRequest(login, "code=abc&state="+url.QueryEscape(state))); !errors.Is(err, ErrNoPendingSignIn) {
		t.Fatalf("expired record: got %v, want ErrNoPendingSignIn", err)
	}

	if len(client.codes) != 0 {
		t.Fatal("Exchange called for an expired record")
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

func TestOIDCLoginRecordsAreBounded(t *testing.T) {
	t.Parallel()

	clock := &testClock{t: time.Unix(2_000_000, 0)}
	a := NewOIDCAuthenticator(&fakeOIDC{identity: telegramoidc.Identity{UserID: 1}}, clock.now)
	first, firstState := startLogin(t, a)

	for range maxPendingLogins {
		clock.advance(time.Millisecond)
		startLogin(t, a)
	}

	if n := a.pending(); n > maxPendingLogins {
		t.Fatalf("pending = %d, cap %d", n, maxPendingLogins)
	}

	if _, err := a.Finish(callbackRequest(first, "code=abc&state="+url.QueryEscape(firstState))); err == nil {
		t.Fatal("the oldest record must be evicted at the cap")
	}
}
