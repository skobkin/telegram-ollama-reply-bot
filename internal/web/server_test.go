package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"telegram-ollama-reply-bot/internal/web/ui"
)

func TestUnauthenticatedStatusRedirectsToLogin(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	rec := h.get("/status")

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/auth/login" {
		t.Fatalf("got %d -> %q, want 303 -> /auth/login", rec.Code, rec.Header().Get("Location"))
	}
}

func TestRootRedirectsToStatus(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	session := h.signIn()
	rec := h.get("/", withCookies(session))

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/status" {
		t.Fatalf("got %d -> %q, want 303 -> /status", rec.Code, rec.Header().Get("Location"))
	}
}

func TestLoginPageOffersTelegramSignIn(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	rec := h.get("/auth/login")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	body := rec.Body.String()
	if !strings.Contains(body, "Sign in with Telegram") || !strings.Contains(body, `action="/auth/login"`) {
		t.Fatalf("login page lacks the sign-in form: %s", body)
	}

	if strings.Contains(body, "Sign out") {
		t.Fatalf("login page must not show the signed-in navigation")
	}
}

func TestLoginPageRedirectsSignedInAdmin(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	session := h.signIn()
	rec := h.get("/auth/login", withCookies(session))

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/status" {
		t.Fatalf("got %d -> %q, want 303 -> /status", rec.Code, rec.Header().Get("Location"))
	}
}

func TestLoginPostStartsFlowOnlyFromOwnOrigin(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	rec := h.post("/auth/login", url.Values{}, withHeader("Origin", "https://evil.test"))
	if rec.Code != http.StatusForbidden || h.auth.starts != 0 {
		t.Fatalf("foreign origin: status %d, starts %d; want 403 and no start", rec.Code, h.auth.starts)
	}

	rec = h.post("/auth/login", url.Values{})
	if rec.Code != http.StatusSeeOther || h.auth.starts != 1 {
		t.Fatalf("own origin: status %d, starts %d; want redirect and one start", rec.Code, h.auth.starts)
	}
}

func TestSuccessfulSignInSetsHardenedSessionCookie(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	rec := h.get("/auth/callback?code=c&state=s")

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/status" {
		t.Fatalf("got %d -> %q, want 303 -> /status", rec.Code, rec.Header().Get("Location"))
	}

	c := cookieNamed(rec, sessionCookieName)
	if c == nil {
		t.Fatal("no session cookie")
	}

	if c.Name != "__Host-session" || c.Path != "/" || c.Domain != "" || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie attributes wrong: %+v", c)
	}

	if len(c.Value) < 43 { // 32 random bytes, base64
		t.Fatalf("session id too short: %q", c.Value)
	}

	page := h.get("/status", withCookies(c))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "<h1>Status</h1>") {
		t.Fatalf("GET /status = %d: %s", page.Code, page.Body.String())
	}

	if strings.Contains(page.Body.String(), "1001") {
		t.Fatalf("page must not print the admin's ID")
	}
}

func TestNonAdminGetsRefusalAndNoSession(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.auth.userID = 42

	rec := h.get("/auth/callback?code=c&state=s")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Not allowed") {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}

	if cookieNamed(rec, sessionCookieName) != nil {
		t.Fatal("a non-admin must not get a session cookie")
	}

	if h.srv.sessions.count() != 0 {
		t.Fatal("a non-admin must not get a session")
	}
}

func TestFailedCallbackShowsErrorWithoutSession(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.auth.err = errTest

	rec := h.get("/auth/callback?code=c&state=s")
	if rec.Code != http.StatusBadRequest || cookieNamed(rec, sessionCookieName) != nil {
		t.Fatalf("got %d, cookie %v", rec.Code, cookieNamed(rec, sessionCookieName))
	}

	if login := cookieNamed(rec, loginCookieName); login == nil || login.MaxAge >= 0 {
		t.Fatalf("the login cookie must be cleared, got %+v", login)
	}
}

func TestAdminRemovedFromListLosesSession(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	session := h.signIn()

	if rec := h.get("/status", withCookies(session)); rec.Code != http.StatusOK {
		t.Fatalf("signed-in admin got %d", rec.Code)
	}

	h.srv.isAdmin = func(int64) bool { return false }

	rec := h.get("/status", withCookies(session))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/auth/login" {
		t.Fatalf("removed admin got %d -> %q, want the sign-in page", rec.Code, rec.Header().Get("Location"))
	}

	if h.srv.sessions.count() != 0 {
		t.Fatal("the session of a removed admin must be dropped")
	}

	h.srv.isAdmin = func(int64) bool { return true }

	if rec := h.get("/status", withCookies(session)); rec.Code != http.StatusSeeOther {
		t.Fatalf("a dropped session must not come back, got %d", rec.Code)
	}
}

func TestSessionExpiry(t *testing.T) {
	t.Parallel()

	t.Run("idle", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		session := h.signIn()
		h.clock.advance(2*time.Hour + time.Second)

		if rec := h.get("/status", withCookies(session)); rec.Code != http.StatusSeeOther {
			t.Fatalf("idle session got %d", rec.Code)
		}
	})

	t.Run("activity keeps it alive until the absolute limit", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		session := h.signIn()

		for range 6 { // 6 x 1h50m = 11h
			h.clock.advance(110 * time.Minute)

			if rec := h.get("/status", withCookies(session)); rec.Code != http.StatusOK {
				t.Fatalf("active session got %d at %v", rec.Code, h.clock.now())
			}
		}

		h.clock.advance(110 * time.Minute) // 12h50m after sign-in

		if rec := h.get("/status", withCookies(session)); rec.Code != http.StatusSeeOther {
			t.Fatalf("session past the absolute limit got %d", rec.Code)
		}
	})
}

func TestCSRFAndOriginGateEveryStateChange(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	ran := 0

	h.srv.handle("POST /test/mutate", func(w http.ResponseWriter, r *http.Request) {
		ran++

		if got := adminID(r); got != testAdminID {
			t.Errorf("adminID = %d, want %d", got, testAdminID)
		}

		w.WriteHeader(http.StatusNoContent)
	})

	session := h.signIn()
	token := h.csrfFor(session)

	tests := []struct {
		name string
		form url.Values
		opts []reqOpt
		want int
	}{
		{"no token", url.Values{}, nil, http.StatusForbidden},
		{"wrong token", url.Values{"csrf": {token + "x"}}, nil, http.StatusForbidden},
		{"empty token", url.Values{"csrf": {""}}, nil, http.StatusForbidden},
		{"foreign origin", url.Values{"csrf": {token}}, []reqOpt{withHeader("Origin", "https://evil.test")}, http.StatusForbidden},
		{"null origin", url.Values{"csrf": {token}}, []reqOpt{withHeader("Origin", "null")}, http.StatusForbidden},
		{"origin with other port", url.Values{"csrf": {token}}, []reqOpt{withHeader("Origin", testPublicURL+":8443")}, http.StatusForbidden},
		{"foreign referer, no origin", url.Values{"csrf": {token}}, []reqOpt{withHeader("Origin", ""), withHeader("Referer", "https://evil.test/x")}, http.StatusForbidden},
		{"neither origin nor referer", url.Values{"csrf": {token}}, []reqOpt{withHeader("Origin", "")}, http.StatusForbidden},
		{"token of nobody else's session", url.Values{"csrf": {"not-a-token"}}, nil, http.StatusForbidden},
	}

	for _, tc := range tests {
		rec := h.post("/test/mutate", tc.form, append([]reqOpt{withCookies(session)}, tc.opts...)...)
		if rec.Code != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, rec.Code, tc.want)
		}
	}

	if ran != 0 {
		t.Fatalf("the handler ran %d times for rejected requests", ran)
	}

	if rec := h.post("/test/mutate", url.Values{"csrf": {token}}, withCookies(session)); rec.Code != http.StatusNoContent {
		t.Fatalf("valid request got %d", rec.Code)
	}

	referer := h.post("/test/mutate", url.Values{"csrf": {token}},
		withCookies(session), withHeader("Origin", ""), withHeader("Referer", testPublicURL+"/status"))
	if referer.Code != http.StatusNoContent {
		t.Fatalf("same-origin referer got %d", referer.Code)
	}

	if ran != 2 {
		t.Fatalf("handler ran %d times, want 2", ran)
	}
}

func TestPostWithoutSessionChangesNothing(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	ran := false

	h.srv.handle("POST /test/mutate", func(http.ResponseWriter, *http.Request) { ran = true })

	rec := h.post("/test/mutate", url.Values{"csrf": {"anything"}})
	if rec.Code != http.StatusSeeOther || ran {
		t.Fatalf("got %d, ran=%v", rec.Code, ran)
	}
}

func TestSessionsHaveSeparateCSRFTokens(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	a, b := h.signIn(), h.signIn()

	tokenA, tokenB := h.csrfFor(a), h.csrfFor(b)
	if tokenA == tokenB {
		t.Fatal("two sessions share one CSRF token")
	}

	rec := h.post("/auth/logout", url.Values{"csrf": {tokenA}}, withCookies(b))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a token of another session was accepted: %d", rec.Code)
	}
}

func TestLogoutDeletesSession(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	session := h.signIn()
	token := h.csrfFor(session)

	if rec := h.post("/auth/logout", url.Values{}, withCookies(session)); rec.Code != http.StatusForbidden {
		t.Fatalf("logout without token got %d", rec.Code)
	}

	rec := h.post("/auth/logout", url.Values{"csrf": {token}}, withCookies(session))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/auth/login" {
		t.Fatalf("logout got %d -> %q", rec.Code, rec.Header().Get("Location"))
	}

	if c := cookieNamed(rec, sessionCookieName); c == nil || c.MaxAge >= 0 {
		t.Fatalf("logout must clear the cookie, got %+v", c)
	}

	if rec := h.get("/status", withCookies(session)); rec.Code != http.StatusSeeOther {
		t.Fatalf("session survived logout: %d", rec.Code)
	}
}

func TestSignInReplacesExistingSession(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	old := h.signIn()

	rec := h.get("/auth/callback?code=c&state=s", withCookies(old))
	fresh := cookieNamed(rec, sessionCookieName)

	if fresh == nil || fresh.Value == old.Value {
		t.Fatalf("a new sign-in must issue a new session ID, got %+v", fresh)
	}

	if got := h.get("/status", withCookies(old)); got.Code != http.StatusSeeOther {
		t.Fatalf("the replaced session still works: %d", got.Code)
	}
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	session := h.signIn()

	assetURL, err := h.srv.assets.URL("app.css")
	if err != nil {
		t.Fatal(err)
	}

	responses := map[string]func() *httpRecorder{
		"page":       func() *httpRecorder { return h.get("/status", withCookies(session)) },
		"login page": func() *httpRecorder { return h.get("/auth/login") },
		"redirect":   func() *httpRecorder { return h.get("/status") },
		"static":     func() *httpRecorder { return h.get(assetURL) },
		"static 404": func() *httpRecorder { return h.get("/static/app.deadbeef.css") },
		"error page": func() *httpRecorder { return h.get("/nope", withCookies(session)) },
		"forbidden":  func() *httpRecorder { return h.post("/auth/logout", url.Values{}, withCookies(session)) },
		"refusal": func() *httpRecorder {
			h.auth.userID = 7
			defer func() { h.auth.userID = testAdminID }()

			return h.get("/auth/callback")
		},
		"method mistake": func() *httpRecorder {
			return h.do(http.MethodDelete, "/status", nil, withCookies(session), withHeader("Origin", testPublicURL))
		},
	}

	for name, fn := range responses {
		hdr := fn().Header()
		want := map[string]string{
			"Content-Security-Policy": "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'",
			"X-Content-Type-Options":  "nosniff",
			"Referrer-Policy":         "same-origin",
		}

		for k, v := range want {
			if got := hdr.Get(k); got != v {
				t.Errorf("%s: %s = %q, want %q", name, k, got, v)
			}
		}
	}

	if got := responses["page"]().Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("page Cache-Control = %q, want no-store", got)
	}

	if got := responses["error page"]().Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("error page Cache-Control = %q, want no-store", got)
	}
}

func TestUnknownPathIsNotFoundPageForAdminAndLoginForOthers(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	if rec := h.get("/nope"); rec.Code != http.StatusSeeOther {
		t.Fatalf("anonymous got %d, want the sign-in redirect", rec.Code)
	}

	rec := h.get("/nope", withCookies(h.signIn()))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "Page not found") {
		t.Fatalf("admin got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPageRendersLayoutWithNavigationAndCSRF(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	session := h.signIn()
	body := h.get("/status", withCookies(session)).Body.String()

	for _, want := range []string{
		`href="/status" aria-current="page"`,
		// A section links to its first child; the secondary row is only
		// rendered for the active section (see nav_test.go).
		`href="/global/settings"`, `href="/chats"`,
		`href="/access"`, `href="/statistics"`,
		`action="/auth/logout"`, `name="csrf" value="`,
		`<title>Status · Bot admin</title>`,
		"/static/app.", "v1.2.3",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}

	if strings.Contains(body, "https://") || strings.Contains(body, "//cdn") {
		t.Errorf("page must not reference any external origin")
	}
}

func TestPageHelperUsesPageTitleAndNavFromPath(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	// A path under a nav entry that no page owns, so that real pages never
	// collide with this probe.
	h.srv.handle("GET /chats/overrides/probe", func(w http.ResponseWriter, r *http.Request) {
		h.srv.page(w, r, "status", statusView{AppName: "x", Version: "y"})
	})

	body := h.get("/chats/overrides/probe", withCookies(h.signIn())).Body.String()

	if !strings.Contains(body, `href="/chats/overrides" aria-current="page"`) || !strings.Contains(body, "<title>Overrides · Bot admin</title>") {
		t.Fatalf("nav/title not derived from the path: %s", body)
	}
}

func TestFlashShownOnceOnNextPage(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.srv.handle("POST /test/flash", func(w http.ResponseWriter, r *http.Request) {
		h.srv.flash(r, Flash{Kind: "ok", Text: "Saved <3"})
		http.Redirect(w, r, "/status", http.StatusSeeOther)
	})

	session := h.signIn()
	token := h.csrfFor(session)

	if rec := h.post("/test/flash", url.Values{"csrf": {token}}, withCookies(session)); rec.Code != http.StatusSeeOther {
		t.Fatalf("got %d", rec.Code)
	}

	first := h.get("/status", withCookies(session)).Body.String()
	if !strings.Contains(first, `flash-ok`) || !strings.Contains(first, "Saved &lt;3") {
		t.Fatalf("flash not shown escaped: %s", first)
	}

	if second := h.get("/status", withCookies(session)).Body.String(); strings.Contains(second, "flash-ok") {
		t.Fatal("flash shown twice")
	}
}

func TestStaticAssetsAreHashedAndImmutable(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	for _, name := range []string{"app.css", "app.js"} {
		u, err := h.srv.assets.URL(name)
		if err != nil {
			t.Fatal(err)
		}

		if !strings.HasPrefix(u, "/static/"+strings.TrimSuffix(name, name[strings.LastIndex(name, "."):])+".") || u == "/static/"+name {
			t.Fatalf("asset URL %q is not content-hashed", u)
		}

		rec := h.get(u)
		if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
			t.Fatalf("%s: %d, Cache-Control %q", u, rec.Code, rec.Header().Get("Cache-Control"))
		}

		if rec.Body.Len() == 0 {
			t.Fatalf("%s: empty body", u)
		}
	}

	for _, p := range []string{"/static/app.css", "/static/app.000000000000.css", "/static/nothing.js", "/static/", "/static/sub/app.js", "/static/a/b/c"} {
		if rec := h.get(p); rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", p, rec.Code)
		}
	}
}

func TestCallbackFailuresAreRateLimitedPerRemoteAddress(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.auth.err = errTest

	for i := range callbackFailureLimit {
		if rec := h.get("/auth/callback?code=c&state=s"); rec.Code != http.StatusBadRequest {
			t.Fatalf("failure %d got %d", i+1, rec.Code)
		}
	}

	calls := h.auth.finishCalls()
	h.auth.err = nil

	rec := h.get("/auth/callback?code=c&state=s")
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("got %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}

	if h.auth.finishCalls() != calls {
		t.Fatal("a rate-limited callback must not reach the authenticator")
	}

	if rec := h.get("/auth/callback?code=c&state=s", withRemote("198.51.100.7:1")); rec.Code != http.StatusSeeOther {
		t.Fatalf("another address got %d", rec.Code)
	}

	h.clock.advance(callbackFailureWindow + time.Second)

	if rec := h.get("/auth/callback?code=c&state=s"); rec.Code != http.StatusSeeOther {
		t.Fatalf("after the window got %d", rec.Code)
	}
}

func TestConcurrentCallbacksCannotOutrunTheFailureLimit(t *testing.T) {
	t.Parallel()

	const n = 3 * callbackFailureLimit

	auth := &fakeAuth{
		userID:  testAdminID,
		err:     errTest,
		gate:    make(chan struct{}),
		entered: make(chan struct{}, n),
	}
	h := newHarnessAuth(t, auth)

	// A failed run must not leave the held callbacks blocked.
	release := sync.OnceFunc(func() { close(auth.gate) })
	t.Cleanup(release)

	codes := make(chan int, n)

	for range n {
		go func() { codes <- h.get("/auth/callback?code=c&state=s").Code }()
	}

	// The callbacks past the limit are refused while the first ones are still
	// running, before any failure has been recorded.
	timeout := time.After(10 * time.Second)

	for i := range n - callbackFailureLimit {
		select {
		case code := <-codes:
			if code != http.StatusTooManyRequests {
				t.Fatalf("callback %d past the limit got %d, want 429", i+1, code)
			}
		case <-timeout:
			t.Fatalf("only %d of %d callbacks were refused while %d were running", i, n-callbackFailureLimit, callbackFailureLimit)
		}
	}

	for i := range callbackFailureLimit {
		select {
		case <-auth.entered:
		case <-timeout:
			t.Fatalf("only %d of %d callbacks reached the authenticator", i, callbackFailureLimit)
		}
	}

	release()

	for range callbackFailureLimit {
		if code := <-codes; code != http.StatusBadRequest {
			t.Fatalf("a running callback got %d, want 400", code)
		}
	}

	if got := auth.finishCalls(); got != callbackFailureLimit {
		t.Fatalf("%d callbacks reached the authenticator, want %d", got, callbackFailureLimit)
	}

	if rec := h.get("/auth/callback?code=c&state=s"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("after the failures got %d, want 429", rec.Code)
	}
}

func TestSuccessfulCallbacksDoNotUseUpTheFailureLimit(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	for i := range 2 * callbackFailureLimit {
		if rec := h.get("/auth/callback?code=c&state=s"); rec.Code != http.StatusSeeOther {
			t.Fatalf("sign-in %d got %d, want 303", i+1, rec.Code)
		}
	}

	h.auth.err = errTest

	for i := range callbackFailureLimit {
		if rec := h.get("/auth/callback?code=c&state=s"); rec.Code != http.StatusBadRequest {
			t.Fatalf("failure %d got %d, want 400", i+1, rec.Code)
		}
	}

	if rec := h.get("/auth/callback?code=c&state=s"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("after the failures got %d, want 429", rec.Code)
	}
}

// behindProxy is a callback request as the trusted reverse proxy at
// 10.0.0.1 forwards it for the client, with extra left of the entry the proxy
// appended.
func behindProxy(client, spoofedLeft string) reqOpt {
	xff := client
	if spoofedLeft != "" {
		xff = spoofedLeft + ", " + client
	}

	return func(r *http.Request) {
		r.RemoteAddr = "10.0.0.1:4321"
		r.Header.Set("X-Forwarded-For", xff)
	}
}

func TestCallbackFailuresAreRateLimitedPerClientBehindATrustedProxy(t *testing.T) {
	t.Parallel()

	h := newHarnessOptions(t, &fakeAuth{userID: testAdminID, err: errTest}, []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})

	const callback = "/auth/callback?code=c&state=s"

	for i := range callbackFailureLimit {
		if rec := h.get(callback, behindProxy("203.0.113.7", "")); rec.Code != http.StatusBadRequest {
			t.Fatalf("failure %d got %d", i+1, rec.Code)
		}
	}

	calls := h.auth.finishCalls()

	if rec := h.get(callback, behindProxy("203.0.113.7", "")); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("client A got %d, want 429", rec.Code)
	}

	if h.auth.finishCalls() != calls {
		t.Fatal("a rate-limited callback must not reach the authenticator")
	}

	// Client B comes through the same proxy and is not affected.
	h.auth.err = nil

	if rec := h.get(callback, behindProxy("198.51.100.9", "")); rec.Code != http.StatusSeeOther {
		t.Fatalf("client B got %d, want sign-in", rec.Code)
	}

	if h.auth.finishCalls() != calls+1 {
		t.Fatal("client B must reach the authenticator")
	}
}

func TestCallbackFailureLimitCannotBeDodgedByRotatingTheLeftOfTheHeader(t *testing.T) {
	t.Parallel()

	h := newHarnessOptions(t, &fakeAuth{userID: testAdminID, err: errTest}, []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})

	const callback = "/auth/callback?code=c&state=s"

	for i := range callbackFailureLimit {
		spoof := fmt.Sprintf("6.6.6.%d", i+1)

		if rec := h.get(callback, behindProxy("203.0.113.7", spoof)); rec.Code != http.StatusBadRequest {
			t.Fatalf("failure %d got %d", i+1, rec.Code)
		}
	}

	if rec := h.get(callback, behindProxy("203.0.113.7", "6.6.6.250")); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("a fresh spoofed entry got %d, want 429", rec.Code)
	}
}

func TestForwardedForIsIgnoredWithoutTrustedProxies(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.auth.err = errTest

	for i := range callbackFailureLimit {
		spoof := fmt.Sprintf("6.6.6.%d", i+1)

		if rec := h.get("/auth/callback?code=c&state=s", withHeader("X-Forwarded-For", spoof)); rec.Code != http.StatusBadRequest {
			t.Fatalf("failure %d got %d", i+1, rec.Code)
		}
	}

	if rec := h.get("/auth/callback?code=c&state=s", withHeader("X-Forwarded-For", "6.6.6.250")); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("a spoofed header must not buy a fresh limit, got %d", rec.Code)
	}
}

func TestCallbacksWithoutLiveLoginRecordNeverCountAsFailures(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.auth.err = ErrNoPendingSignIn

	for i := range 3 * callbackFailureLimit {
		if rec := h.get("/auth/callback?code=c&state=s"); rec.Code != http.StatusBadRequest {
			t.Fatalf("record-less callback %d got %d, want 400 (never 429)", i+1, rec.Code)
		}
	}

	h.auth.err = nil

	if rec := h.get("/auth/callback?code=c&state=s"); rec.Code != http.StatusSeeOther {
		t.Fatalf("a valid callback after record-less ones got %d, want sign-in", rec.Code)
	}
}

func TestNonAdminRefusalsAreNotFailures(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.auth.userID = 42

	for range 3 * callbackFailureLimit {
		if rec := h.get("/auth/callback?code=c&state=s"); rec.Code != http.StatusForbidden {
			t.Fatalf("got %d, want 403", rec.Code)
		}
	}

	h.auth.userID = testAdminID

	if rec := h.get("/auth/callback?code=c&state=s"); rec.Code != http.StatusSeeOther {
		t.Fatalf("an admin after refusals got %d", rec.Code)
	}
}

func TestSameOriginIgnoresDefaultPorts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		public, origin string
		want           bool
	}{
		{"https://host.test:443", "https://host.test", true},
		{"https://host.test", "https://host.test:443", true},
		{"https://host.test:443", "https://host.test:443", true},
		{"http://localhost:80", "http://localhost", true},
		{"https://host.test:8443", "https://host.test:8443", true},
		{"https://host.test:8443", "https://host.test", false},
		{"https://host.test", "https://host.test:8443", false},
		{"https://host.test:443", "http://host.test", false},
		{"http://localhost:80", "https://localhost", false},
		{"https://HOST.test", "https://host.test", true},
		{"https://host.test", "null", false},
		{"https://[::1]:443", "https://[::1]", true},
	}

	for _, tc := range tests {
		srv, err := newServer(Deps{}, Options{PublicURL: tc.public, Auth: &fakeAuth{}})
		if err != nil {
			t.Fatalf("%s: %v", tc.public, err)
		}

		req := httptest.NewRequest(http.MethodPost, tc.public+"/x", nil)
		req.Header.Set("Origin", tc.origin)

		if got := srv.sameOrigin(req); got != tc.want {
			t.Errorf("public %q, Origin %q: sameOrigin = %v, want %v", tc.public, tc.origin, got, tc.want)
		}

		req = httptest.NewRequest(http.MethodPost, tc.public+"/x", nil)
		req.Header.Set("Referer", tc.origin+"/page")

		if tc.origin != "null" {
			if got := srv.sameOrigin(req); got != tc.want {
				t.Errorf("public %q, Referer %q: sameOrigin = %v, want %v", tc.public, tc.origin, got, tc.want)
			}
		}
	}
}

func TestTemplatesParseAtConstruction(t *testing.T) {
	t.Parallel()

	assets, err := ui.NewAssets()
	if err != nil {
		t.Fatal(err)
	}

	layout := `{{define "layout"}}<html>{{block "content" .}}{{end}}</html>{{end}}`

	if _, err := newRenderer(fstest.MapFS{
		"layout.html": {Data: []byte(layout)},
		"ok.html":     {Data: []byte(`{{define "content"}}fine{{end}}`)},
	}, assets); err != nil {
		t.Fatalf("valid templates rejected: %v", err)
	}

	for name, fsys := range map[string]fstest.MapFS{
		"broken page":   {"layout.html": {Data: []byte(layout)}, "bad.html": {Data: []byte(`{{define "content"}}{{if}}{{end}}`)}},
		"broken layout": {"layout.html": {Data: []byte(`{{define "layout"}}{{end`)}, "ok.html": {Data: []byte(`x`)}},
		"unknown func":  {"layout.html": {Data: []byte(layout)}, "bad.html": {Data: []byte(`{{nosuch 1}}`)}},
		"no layout":     {"ok.html": {Data: []byte(`x`)}},
	} {
		if _, err := newRenderer(fsys, assets); err == nil {
			t.Errorf("%s: newRenderer succeeded, want an error", name)
		}
	}
}

func TestNewValidatesOptions(t *testing.T) {
	t.Parallel()

	good := Options{PublicURL: testPublicURL, Auth: &fakeAuth{}}

	if _, err := New(Deps{AdminIDs: []int64{1}}, good); err != nil {
		t.Fatalf("valid options rejected: %v", err)
	}

	for name, opts := range map[string]Options{
		"no auth":        {PublicURL: testPublicURL},
		"no public url":  {Auth: good.Auth},
		"relative url":   {PublicURL: "admin.example.test", Auth: good.Auth},
		"url with path":  {PublicURL: testPublicURL + "/admin", Auth: good.Auth},
		"unsupported":    {PublicURL: "ftp://admin.example.test", Auth: good.Auth},
		"url with query": {PublicURL: testPublicURL + "?x=1", Auth: good.Auth},
	} {
		if _, err := New(Deps{AdminIDs: []int64{1}}, opts); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// Under "Referrer-Policy: no-referrer" browsers send "Origin: null" on every
// non-GET request, which the origin check must refuse; the policy is
// "same-origin" so that the real browser's form posts name the UI's origin.
func TestReferrerPolicyIsSameOriginAndNullOriginStaysRefused(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	if got := h.get("/auth/login").Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("Referrer-Policy = %q, want same-origin", got)
	}

	rec := h.post("/auth/login", url.Values{}, withHeader("Origin", "null"))
	if rec.Code != http.StatusForbidden || h.auth.startCalls() != 0 {
		t.Fatalf("login with a null origin: status %d, starts %d; want 403 and no start", rec.Code, h.auth.startCalls())
	}

	session := h.signIn()
	token := h.csrfFor(session)

	rec = h.post("/auth/logout", url.Values{"csrf": {token}}, withCookies(session), withHeader("Origin", "null"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("logout with a null origin = %d, want 403", rec.Code)
	}
}

func cspDirective(csp, name string) string {
	for _, d := range strings.Split(csp, ";") {
		d = strings.TrimSpace(d)
		if d == name || strings.HasPrefix(d, name+" ") {
			return d
		}
	}

	return ""
}

// The login form's POST is answered by a redirect to the sign-in provider,
// and browsers apply form-action to that redirect, so the provider's origin
// is allowed there and nothing else is.
func TestCSPFormActionAllowsTheSignInProviderOrigin(t *testing.T) {
	t.Parallel()

	const provider = "https://oauth.example.test"

	h := newHarnessAuth(t, &fakeAuth{userID: testAdminID, origin: provider})

	for name, rec := range map[string]*httpRecorder{
		"login page": h.get("/auth/login"),
		"not found":  h.get("/nope"),
		"static":     h.get("/static/app.deadbeef.css"),
	} {
		csp := rec.Header().Get("Content-Security-Policy")

		if got, want := cspDirective(csp, "form-action"), "form-action 'self' "+provider; got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}

		// Everything else is the fixed policy, unchanged.
		base := strings.Replace(csp, "form-action 'self' "+provider, "form-action 'self'", 1)
		if base != contentSecurityPolicy {
			t.Errorf("%s: policy %q differs from the base beyond form-action", name, csp)
		}
	}

	plain := newHarness(t).get("/auth/login").Header().Get("Content-Security-Policy")
	if plain != contentSecurityPolicy {
		t.Errorf("an authenticator without a redirect origin changed the policy: %q", plain)
	}
}

// An error page does not show the flash, so it must not consume it either:
// the message is still there on the next page.
func TestErrorPageKeepsThePendingFlash(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	session := h.signIn()
	h.srv.sessions.setFlash(session.Value, Flash{Kind: "ok", Text: "Saved earlier"})

	if rec := h.get("/nope", withCookies(session)); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "Saved earlier") {
		t.Fatalf("error page = %d, must not show or consume the flash", rec.Code)
	}

	if body := h.get("/status", withCookies(session)).Body.String(); !strings.Contains(body, "Saved earlier") {
		t.Fatal("the flash was lost on the error page")
	}

	if body := h.get("/status", withCookies(session)).Body.String(); strings.Contains(body, "Saved earlier") {
		t.Fatal("the flash must still be one-shot")
	}
}
