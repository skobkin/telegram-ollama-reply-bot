// Package web is the bot's web admin UI: sign-in, sessions, and the pages
// that edit the same settings the Telegram admin menu edits. It never shows
// chat content, and it does not depend on the Telegram front-ends.
package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/audit"
	"telegram-ollama-reply-bot/internal/interactivity"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/web/ui"
)

// contentSecurityPolicy is sent with every response: nothing but the
// bot's own origin, and no framing. When the sign-in method redirects to a
// provider, that provider's origin is added to form-action (see
// Server.csp): browsers check a form's redirect chain against it.
const contentSecurityPolicy = "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

// ModelLister lists the models the backend offers for a model setting, for the
// settings pages' pickers.
type ModelLister interface {
	ListModels(ctx context.Context, field string) ([]string, error)
}

// StatsResetter acknowledges a statistics reset durably. It is the same
// contract the Telegram menu uses (statistics.Persister).
type StatsResetter interface {
	EnsureDurable(ctx context.Context, dataset string, generation uint64) statistics.DurableOutcome
}

// ScheduleAdmin is what the schedule pages need from the reminder service.
// The actor ID is the signed-in administrator, for the audit trail.
type ScheduleAdmin interface {
	// ListAll returns the items of every chat that match the filter.
	ListAll(ctx context.Context, filter reminders.ListFilter) ([]reminders.Reminder, error)
	// AdminGet returns one item of any state, or reminders.ErrReminderNotFound.
	AdminGet(ctx context.Context, id string) (reminders.Reminder, error)
	AdminRemove(ctx context.Context, id string, actorID int64) (reminders.ActionResult, error)
	// OneShotInFlight reports whether the item is a one-shot task that is
	// running: stored as done already, but still removable.
	OneShotInFlight(id string) bool
	// RunNow runs a task once outside its schedule and waits for the result;
	// it records schedule.run for the actor.
	RunNow(ctx context.Context, id string, actorID int64) (reminders.RunResult, error)
	Pause(ctx context.Context, id string, actorID int64) (reminders.ActionResult, error)
	Resume(ctx context.Context, id string, actorID int64, now time.Time) (reminders.ActionResult, error)
}

// ProfileCatalog is the read side of the interaction profile catalog
// (*interactivity.Catalog).
type ProfileCatalog interface {
	// Lookup resolves a built-in or custom profile.
	Lookup(id adminconfig.InteractionProfile) (interactivity.Profile, bool)
	// List returns the built-in profiles, then the custom ones by name.
	List() []interactivity.Profile
}

// BuildInfo identifies the running build.
type BuildInfo struct {
	AppName string
	Version string
}

// Deps is what the pages need from the rest of the bot. It is a plain
// struct: later pages add fields as they need them.
type Deps struct {
	Admin      *adminconfig.Service
	AdminIDs   []int64
	Deployment adminconfig.Deployment
	Stats      *statistics.Collector
	// Profiles is the interaction profile catalog: it resolves built-in and
	// custom profiles for the statistics threshold markers and lists them on
	// the profile pages. Nil resolves the built-ins only for statistics,
	// leaves the navigation entry out and answers every profile page with the
	// not-found page (the routes stay registered; each handler checks).
	Profiles ProfileCatalog
	// StatsPersistence acknowledges statistics resets; nil keeps them
	// in-memory notices.
	StatsPersistence StatsResetter
	// Models feeds the model pickers; nil offers free text.
	Models    ModelLister
	BuildInfo BuildInfo
	StartedAt time.Time
	// UnreadEnv names environment variables that are set but not read.
	UnreadEnv []string
	// Schedule manages the scheduled items of every chat. Nil leaves the
	// schedule pages out.
	Schedule ScheduleAdmin
	// Stickers is the sticker catalog. Nil leaves the sticker pages'
	// navigation entry out and answers each of them with the not-found page.
	Stickers StickerCatalog
	// LiveStatus computes the status page's live history and alerts
	// blocks, once per request. Nil leaves them out.
	LiveStatus func(context.Context) statistics.LiveStatus
	// Audit receives the administrative actions the web layer performs itself
	// (statistics resets, backup exports; #117). Configuration and schedule
	// changes are recorded by their services. Nil turns it off.
	Audit audit.Recorder
	// AuditLog is the read side of the audit log, for the audit log page.
	// Nil leaves the page and its navigation entry out.
	AuditLog AuditReader
	Logger   *slog.Logger
	// Now is the clock; default time.Now.
	Now func() time.Time
}

// Options configures the web layer itself.
type Options struct {
	// PublicURL is the origin the admin's browser reaches the UI at, without
	// a path. It is the only Origin a state-changing request may carry.
	PublicURL string
	// Auth is the sign-in method.
	Auth Authenticator
	// TrustedProxies are the reverse proxies whose X-Forwarded-For header
	// identifies the client for the sign-in failure limit. Empty: the
	// connecting peer is the client.
	TrustedProxies []netip.Prefix
}

// Server is the web UI's handler.
type Server struct {
	deps   Deps
	opts   Options
	origin string
	// csp is the Content-Security-Policy header value.
	csp    string
	logger *slog.Logger
	now    func() time.Time
	// runWait is how long the schedule page waits for a manual task run before
	// it answers "started" (see scheduleRunWait).
	runWait time.Duration

	admins   map[int64]struct{}
	isAdmin  func(int64) bool
	sessions *sessionStore
	// pending holds the reviewed backup imports, one per session; they end
	// with their session.
	pending  *pendingImports
	failures *failureLimiter
	assets   *ui.Assets
	renderer *renderer
	mux      *http.ServeMux
}

// New builds the web UI handler. Templates are parsed here, so a broken one
// fails the start, not a request.
func New(deps Deps, opts Options) (http.Handler, error) {
	s, err := newServer(deps, opts)
	if err != nil {
		return nil, err
	}

	return s, nil
}

func newServer(deps Deps, opts Options) (*Server, error) {
	if opts.Auth == nil {
		return nil, errors.New("web: an authenticator is required")
	}

	origin, err := publicOrigin(opts.PublicURL)
	if err != nil {
		return nil, err
	}

	assets, err := ui.NewAssets()
	if err != nil {
		return nil, fmt.Errorf("web: %w", err)
	}

	rend, err := newRenderer(ui.Templates(), assets)
	if err != nil {
		return nil, fmt.Errorf("web: %w", err)
	}

	if deps.Now == nil {
		deps.Now = time.Now
	}

	if deps.Logger == nil {
		deps.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	s := &Server{
		deps:     deps,
		opts:     opts,
		origin:   origin,
		logger:   deps.Logger,
		now:      deps.Now,
		runWait:  scheduleRunWait,
		admins:   make(map[int64]struct{}, len(deps.AdminIDs)),
		sessions: newSessionStore(deps.Now),
		failures: newFailureLimiter(callbackFailureLimit, callbackFailureWindow, deps.Now),
		csp:      policyFor(opts.Auth),
		assets:   assets,
		renderer: rend,
		mux:      http.NewServeMux(),
	}

	s.pending = newPendingImports(deps.Now)
	s.sessions.onEnd = s.pending.drop

	for _, id := range deps.AdminIDs {
		s.admins[id] = struct{}{}
	}

	s.isAdmin = func(id int64) bool {
		_, ok := s.admins[id]

		return ok
	}

	if len(s.admins) == 0 {
		s.logger.Warn("web admin UI is enabled but no administrator IDs are configured; nobody can sign in")
	}

	s.routes()

	return s, nil
}

// redirectOrigined is implemented by sign-in methods that send the browser to
// another origin.
type redirectOrigined interface {
	// RedirectOrigin is that origin, or "" when there is none.
	RedirectOrigin() string
}

// policyFor is the Content-Security-Policy for a sign-in method: the fixed
// policy, plus the method's redirect origin in form-action. The login form's
// POST is answered by a redirect to that origin, which Chromium and WebKit
// check against form-action.
func policyFor(auth Authenticator) string {
	ro, ok := auth.(redirectOrigined)
	if !ok {
		return contentSecurityPolicy
	}

	origin := ro.RedirectOrigin()
	if origin == "" {
		return contentSecurityPolicy
	}

	return strings.Replace(contentSecurityPolicy, "form-action 'self'", "form-action 'self' "+origin, 1)
}

// publicOrigin validates the configured public URL: an absolute http(s)
// origin without path, query or user info.
func publicOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", fmt.Errorf("web: public URL %q must be an absolute http(s) URL", raw)
	}

	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", fmt.Errorf("web: public URL %q must be an origin without path, query or credentials", raw)
	}

	return originOf(raw), nil
}

// routes registers every route. Each page adds one register<Page>Routes
// method and one line here.
func (s *Server) routes() {
	s.registerAuthRoutes()
	s.registerStatusRoutes()
	s.registerGlobalRoutes()
	s.registerPromptRoutes()
	s.registerProfileRoutes()
	s.registerChatRoutes()
	s.registerAccessRoutes()
	s.registerBackupRoutes()
	s.registerStatsRoutes()
	s.registerScheduleRoutes()
	s.registerStickerRoutes()
	s.registerAuditRoutes()
	s.registerStaticRoutes()

	// Everything else: the not-found page for a signed-in admin, the sign-in
	// redirect for anyone else (so that paths cannot be probed anonymously).
	s.handle("/", func(w http.ResponseWriter, r *http.Request) {
		s.errorPage(w, r, http.StatusNotFound, "Page not found", "There is nothing at this address.")
	})
}

// handle registers an authenticated route. pattern uses the net/http method
// and path syntax, for example "GET /global/settings". The handler runs only
// for a signed-in administrator; a state-changing request also needs a valid
// CSRF token and a same-origin Origin or Referer. Inside, adminID(r) is the
// actor for settings writes and csrfToken(r) the session's token.
func (s *Server) handle(pattern string, h http.HandlerFunc) {
	s.mux.HandleFunc(pattern, s.authenticated(h))
}

// public registers a route that needs no session.
func (s *Server) public(pattern string, h http.HandlerFunc) {
	s.mux.HandleFunc(pattern, h)
}

type ctxKey struct{}

// sessionOf returns the session the request was authenticated with.
func sessionOf(r *http.Request) (sessionInfo, bool) {
	sess, ok := r.Context().Value(ctxKey{}).(sessionInfo)

	return sess, ok
}

// adminID is the Telegram user ID of the signed-in administrator, 0 outside
// an authenticated handler.
func adminID(r *http.Request) int64 {
	sess, _ := sessionOf(r)

	return sess.UserID
}

// csrfToken is the signed-in session's CSRF token, for pages a handler renders
// itself.
func csrfToken(r *http.Request) string {
	sess, _ := sessionOf(r)

	return sess.CSRF
}

// flash queues a message for the next page this session opens.
func (s *Server) flash(r *http.Request, f Flash) {
	if sess, ok := sessionOf(r); ok {
		s.sessions.setFlash(sess.ID, f)
	}
}

// currentSession finds the live session of a request, if any. A session
// whose user is no longer an administrator is dropped here.
func (s *Server) currentSession(r *http.Request) (sessionInfo, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return sessionInfo{}, false
	}

	sess, ok := s.sessions.lookup(c.Value)
	if !ok {
		return sessionInfo{}, false
	}

	if !s.isAdmin(sess.UserID) {
		s.sessions.delete(sess.ID)
		s.logger.Info("web session dropped: user is no longer an administrator")

		return sessionInfo{}, false
	}

	return sess, true
}

func (s *Server) authenticated(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		unsafe := !isSafeMethod(r.Method)

		// The origin check needs no session, so a cross-site request is
		// refused before anything is looked up.
		if unsafe && !s.sameOrigin(r) {
			s.errorPage(w, r, http.StatusForbidden, "Request refused", "The request did not come from this site.")

			return
		}

		sess, ok := s.currentSession(r)
		if !ok {
			if _, err := r.Cookie(sessionCookieName); err == nil {
				http.SetCookie(w, expiredCookie(sessionCookieName))
			}

			http.Redirect(w, r, "/auth/login", http.StatusSeeOther)

			return
		}

		// A body over the listener's cap that did not declare its length
		// (chunked) fails here, while the form is read: say so, instead of
		// calling the form out of date.
		if unsafe {
			var tooBig *http.MaxBytesError
			if err := parseForm(r); errors.As(err, &tooBig) {
				s.errorPage(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, sess)),
					http.StatusRequestEntityTooLarge, "Request too large", "The request is larger than the server accepts.")

				return
			}
		}

		if unsafe && !csrfValid(sess.CSRF, formCSRF(r)) {
			s.errorPage(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, sess)),
				http.StatusForbidden, "Request refused", "The form is out of date. Go back, reload the page and try again.")

			return
		}

		// Every configuration write below is audited as made from the web UI.
		ctx := audit.WithSource(context.WithValue(r.Context(), ctxKey{}, sess), audit.SourceWeb)
		next(w, r.WithContext(ctx))
	}
}

// ServeHTTP adds the security headers to every response, then routes.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", s.csp)
	h.Set("X-Content-Type-Options", "nosniff")
	// same-origin, not no-referrer: under no-referrer browsers send
	// "Origin: null" on form posts, which the origin check (rightly) refuses.
	h.Set("Referrer-Policy", "same-origin")

	// Pages are never cached; hashed assets set their own header.
	if !hasStaticPrefix(r.URL.Path) {
		h.Set("Cache-Control", "no-store")
	}

	s.mux.ServeHTTP(w, r)
}

func hasStaticPrefix(path string) bool {
	return len(path) >= len(ui.StaticPrefix) && path[:len(ui.StaticPrefix)] == ui.StaticPrefix
}

func (s *Server) registerStaticRoutes() {
	s.public("GET "+ui.StaticPrefix+"{file}", func(w http.ResponseWriter, r *http.Request) {
		s.assets.ServeFile(w, r, r.PathValue("file"))
	})
	// Anything else under the prefix is a plain 404, not a sign-in redirect.
	s.public(ui.StaticPrefix, http.NotFound)
}
