package web

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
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
	ip := clientKey(r, s.opts.TrustedProxies)

	// The attempt is counted before Finish runs, so that callbacks sent at
	// the same time cannot all reach the token endpoint before any failure is
	// recorded. It is handed back as soon as Finish returns, unless Finish
	// failed on a sign-in that really started.
	reservedAt, ok := s.failures.reserve(ip)
	if !ok {
		s.logger.Warn("web sign-in rate limited")
		w.Header().Set("Retry-After", "60")
		s.errorPage(w, r, http.StatusTooManyRequests, "Too many attempts", "Wait a minute, then try signing in again.")

		return
	}

	userID, err := s.opts.Auth.Finish(r)
	if err == nil || errors.Is(err, ErrNoPendingSignIn) {
		s.failures.release(ip, reservedAt)
	}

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

// clientKey identifies the client of r for the sign-in failure limit. It is
// the connecting peer, unless the peer is one of the trusted proxies: then it
// is the rightmost X-Forwarded-For entry that is not itself a trusted proxy.
// A client can write anything at the left of the header, but a trusted proxy
// appends the address it saw at the right, so walking from the right skips
// the proxy chain and stops at the first address nobody trusted vouches for.
// If every entry is a trusted proxy the leftmost one is used. A malformed
// entry on the way (empty, or with a port or brackets: entries must be bare
// addresses), or no usable header, falls back to the peer: with a
// misconfigured proxy the limit is shared by all clients rather than
// spoofable. With no trusted proxies configured the headers are ignored, and
// X-Real-IP and Forwarded are never read. Only failures of sign-ins that were
// really started count (see ErrNoPendingSignIn), so anonymous requests cannot
// use up the limit: each holds a slot only while Finish rejects it. The result
// is a normalized key (see limiterKey), not for logging.
func clientKey(r *http.Request, trusted []netip.Prefix) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}

	peer, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}

	peer = normalizeAddr(peer)
	if !isTrustedProxy(peer, trusted) {
		return limiterKey(peer)
	}

	var entries []string

	for _, line := range r.Header.Values("X-Forwarded-For") {
		for _, entry := range strings.Split(line, ",") {
			entries = append(entries, strings.TrimSpace(entry))
		}
	}

	for i := len(entries) - 1; i >= 0; i-- {
		addr, err := netip.ParseAddr(entries[i])
		if err != nil {
			return limiterKey(peer)
		}

		addr = normalizeAddr(addr)
		if !isTrustedProxy(addr, trusted) || i == 0 {
			return limiterKey(addr)
		}
	}

	return limiterKey(peer)
}

// limiterKey is the key of a normalized address: an IPv4 address as is, an
// IPv6 address as its /64. A single IPv6 subscriber usually holds a whole /64
// and could otherwise take a fresh key for every request.
func limiterKey(addr netip.Addr) string {
	if addr.Is6() {
		return netip.PrefixFrom(addr, 64).Masked().String()
	}

	return addr.String()
}

// normalizeAddr drops the zone and the IPv4-mapped form, so that one client
// has one key and matches the unmapped trusted prefixes.
func normalizeAddr(addr netip.Addr) netip.Addr {
	return addr.WithZone("").Unmap()
}

func isTrustedProxy(addr netip.Addr, trusted []netip.Prefix) bool {
	for _, prefix := range trusted {
		if prefix.Contains(addr) {
			return true
		}
	}

	return false
}
