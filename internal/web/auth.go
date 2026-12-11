package web

import (
	"errors"
	"net"
	"net/http"
)

// ErrNoPendingSignIn is what Authenticator.Finish returns when the callback
// matches no sign-in this server started: no login cookie, or one that is
// malformed, altered, sealed under another key or expired. Anyone can send
// such a request, so it is rejected cheaply and never counted by the failure
// limiter; only failures of a sign-in that did start are.
var ErrNoPendingSignIn = errors.New("web: no pending sign-in")

// Authenticator is a sign-in method. It produces a verified Telegram user ID;
// whether that user may sign in is decided by the session layer, the same for
// every method. OIDC is the first; the one-time link (#241) is the next.
type Authenticator interface {
	// Start begins a sign-in: it normally redirects the browser to the
	// provider. It writes nothing and returns an error when it cannot start
	// one.
	Start(w http.ResponseWriter, r *http.Request) error
	// Finish completes the sign-in the browser returns with and returns the
	// verified user ID. Any error means the sign-in failed; an error that
	// wraps ErrNoPendingSignIn means there was no sign-in to complete.
	Finish(r *http.Request) (userID int64, err error)
}

func (s *Server) registerAuthRoutes() {
	s.public("GET /auth/login", s.handleLoginPage)
	s.public("POST /auth/login", s.handleLoginStart)
	s.public("GET /auth/callback", s.handleCallback)
	s.handle("POST /auth/logout", s.handleLogout)
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.currentSession(r); ok {
		http.Redirect(w, r, "/status", http.StatusSeeOther)

		return
	}

	s.page(w, r, "login", nil)
}

// handleLoginStart has no session to hold a CSRF token yet; the Origin check
// keeps other sites from starting a sign-in in the admin's browser. The
// sealed login cookie is what ties the callback to this browser.
func (s *Server) handleLoginStart(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		s.errorPage(w, r, http.StatusForbidden, "Request refused", "The request did not come from this site.")

		return
	}

	if err := s.opts.Auth.Start(w, r); err != nil {
		s.logger.Error("web sign-in could not be started", "error", err)
		s.errorPage(w, r, http.StatusInternalServerError, "Something went wrong", "The sign-in could not be started. Try again.")
	}
}

func (s *Server) handleCallback(w http.ResponseWriter, r *http.Request) {
	ip := remoteIP(r)

	if !s.failures.allow(ip) {
		s.logger.Warn("web sign-in rate limited")
		w.Header().Set("Retry-After", "60")
		s.errorPage(w, r, http.StatusTooManyRequests, "Too many attempts", "Wait a minute, then try signing in again.")

		return
	}

	userID, err := s.opts.Auth.Finish(r)

	// Once Finish has run, the login cookie is expired whatever the outcome.
	// The rate-limited refusal above returns before it and keeps the cookie,
	// so that the administrator can retry when the window has passed.
	http.SetCookie(w, expiredCookie(loginCookieName))

	if errors.Is(err, ErrNoPendingSignIn) {
		s.logger.Debug("web sign-in callback without a pending sign-in")
		s.errorPage(w, r, http.StatusBadRequest, "Sign-in failed", "The sign-in could not be completed. Start again from the sign-in page.")

		return
	}

	if err != nil {
		s.failures.fail(ip)
		s.logger.Warn("web sign-in failed", "error", err)
		s.errorPage(w, r, http.StatusBadRequest, "Sign-in failed", "The sign-in could not be completed. Start again from the sign-in page.")

		return
	}

	// A verified non-admin is a refusal, not an attack: it needs a real
	// Telegram sign-in, so it is not counted.
	if !s.isAdmin(userID) {
		s.logger.Warn("web sign-in refused: not an administrator")
		s.pageStatus(w, r, http.StatusForbidden, "refused", nil)

		return
	}

	// A new session ID on every sign-in; any session the browser still holds
	// is ended.
	if old, err := r.Cookie(sessionCookieName); err == nil {
		s.sessions.delete(old.Value)
	}

	id, err := s.sessions.create(userID)
	if err != nil {
		s.logger.Error("web session could not be created", "error", err)
		s.errorPage(w, r, http.StatusInternalServerError, "Something went wrong", "The session could not be created. Try again.")

		return
	}

	http.SetCookie(w, sessionCookie(id))
	s.logger.Info("web sign-in succeeded")
	http.Redirect(w, r, "/status", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if sess, ok := sessionOf(r); ok {
		s.sessions.delete(sess.ID)
	}

	http.SetCookie(w, expiredCookie(sessionCookieName))
	http.Redirect(w, r, "/auth/login", http.StatusSeeOther)
}

// remoteIP is the peer address. Forwarding headers are not trusted: a client
// could set them to dodge the limit. Behind a reverse proxy this is the
// proxy's address, so the limit is then shared by every client. Only
// failures of sign-ins that were really started count (see
// ErrNoPendingSignIn), so anonymous requests cannot use up the limit.
func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}

	return host
}
