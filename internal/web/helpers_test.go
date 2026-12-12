package web

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testPublicURL = "https://admin.example.test"
	testAdminID   = int64(1001)
)

// fakeAuth is an Authenticator that signs in whoever it is told to.
type fakeAuth struct {
	mu     sync.Mutex
	userID int64
	err    error
	starts int
	finish int
	// startErr, when set, is what Start refuses with.
	startErr error
	// origin is what RedirectOrigin reports.
	origin string
	// gate, when set, holds every Finish until it is closed; entered gets
	// one value per Finish that is waiting on it.
	gate    chan struct{}
	entered chan struct{}
}

func (f *fakeAuth) Start(w http.ResponseWriter, r *http.Request) error {
	f.mu.Lock()
	f.starts++
	err := f.startErr
	f.mu.Unlock()

	if err != nil {
		return err
	}

	http.Redirect(w, r, "https://oauth.example.test/auth", http.StatusSeeOther)

	return nil
}

func (f *fakeAuth) RedirectOrigin() string { return f.origin }

func (f *fakeAuth) startCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.starts
}

func (f *fakeAuth) Finish(*http.Request) (int64, error) {
	if f.gate != nil {
		f.entered <- struct{}{}
		<-f.gate
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.finish++

	return f.userID, f.err
}

func (f *fakeAuth) finishCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.finish
}

// testClock is a settable clock.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type harness struct {
	t     *testing.T
	srv   *Server
	auth  *fakeAuth
	clock *testClock
}

func newHarness(t *testing.T) *harness {
	t.Helper()

	return newHarnessAuth(t, &fakeAuth{userID: testAdminID})
}

func newHarnessAuth(t *testing.T, auth *fakeAuth) *harness {
	t.Helper()

	return newHarnessOptions(t, auth, nil)
}

// newHarnessOptions is newHarnessAuth with the trusted reverse proxies set.
func newHarnessOptions(t *testing.T, auth *fakeAuth, trustedProxies []netip.Prefix) *harness {
	t.Helper()

	clock := &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}

	srv, err := newServer(Deps{
		AdminIDs:  []int64{testAdminID},
		BuildInfo: BuildInfo{AppName: "test-bot", Version: "v1.2.3"},
		Now:       clock.now,
	}, Options{PublicURL: testPublicURL, Auth: auth, TrustedProxies: trustedProxies})
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}

	return &harness{t: t, srv: srv, auth: auth, clock: clock}
}

type reqOpt func(*http.Request)

func withCookies(cs ...*http.Cookie) reqOpt {
	return func(r *http.Request) {
		for _, c := range cs {
			r.AddCookie(c)
		}
	}
}

func withHeader(k, v string) reqOpt { return func(r *http.Request) { r.Header.Set(k, v) } }

func withRemote(addr string) reqOpt { return func(r *http.Request) { r.RemoteAddr = addr } }

func (h *harness) get(path string, opts ...reqOpt) *httptest.ResponseRecorder {
	h.t.Helper()

	return h.do(http.MethodGet, path, nil, opts...)
}

// post sends a form POST with the same-origin Origin header unless an option
// overrides it.
func (h *harness) post(path string, form url.Values, opts ...reqOpt) *httptest.ResponseRecorder {
	h.t.Helper()

	all := append([]reqOpt{withHeader("Origin", testPublicURL)}, opts...)

	return h.do(http.MethodPost, path, form, all...)
}

func (h *harness) do(method, path string, form url.Values, opts ...reqOpt) *httptest.ResponseRecorder {
	h.t.Helper()

	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}

	req := httptest.NewRequest(method, testPublicURL+path, body)
	req.RemoteAddr = "192.0.2.10:4321"

	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	for _, o := range opts {
		o(req)
	}

	rec := httptest.NewRecorder()
	h.srv.ServeHTTP(rec, req)

	return rec
}

func cookieNamed(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}

	return nil
}

// signIn completes a sign-in for the current fakeAuth user and returns the
// session cookie.
func (h *harness) signIn() *http.Cookie {
	h.t.Helper()

	rec := h.get("/auth/callback?code=c&state=s")
	if rec.Code != http.StatusSeeOther {
		h.t.Fatalf("sign-in status = %d, body %q", rec.Code, rec.Body.String())
	}

	c := cookieNamed(rec, sessionCookieName)
	if c == nil || c.Value == "" {
		h.t.Fatalf("sign-in did not set %s", sessionCookieName)
	}

	return c
}

var csrfInput = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// csrfFor reads the session's CSRF token from the sign-out form of a page.
func (h *harness) csrfFor(session *http.Cookie) string {
	h.t.Helper()

	rec := h.get("/status", withCookies(session))
	if rec.Code != http.StatusOK {
		h.t.Fatalf("GET /status = %d", rec.Code)
	}

	m := csrfInput.FindStringSubmatch(rec.Body.String())
	if m == nil {
		h.t.Fatalf("no csrf input in page: %s", rec.Body.String())
	}

	return m[1]
}

type httpRecorder = httptest.ResponseRecorder

var errTest = errors.New("test failure")

// newOIDCHarness serves the real OIDC authenticator over a fake provider
// client; the harness's fakeAuth is unused.
func newOIDCHarness(t *testing.T, client OIDCClient) *harness {
	t.Helper()

	clock := &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}

	srv, err := newServer(Deps{
		AdminIDs:  []int64{testAdminID},
		BuildInfo: BuildInfo{AppName: "test-bot", Version: "v1.2.3"},
		Now:       clock.now,
	}, Options{PublicURL: testPublicURL, Auth: NewOIDCAuthenticator(client, clock.now)})
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}

	return &harness{t: t, srv: srv, auth: &fakeAuth{}, clock: clock}
}
