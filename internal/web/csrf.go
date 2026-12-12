package web

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

const csrfField = "csrf"

// maxFormMemory bounds what a multipart form keeps in memory; the listener
// already caps the whole body.
const maxFormMemory = 1 << 20

// originOf returns the normalised scheme://host[:port] of a URL, or "" when
// it has none (the "null" origin, for one). Case is folded and the scheme's
// default port is dropped, so https://host:443 and https://host are one
// origin, as browsers treat them.
func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return ""
	}

	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())

	if strings.Contains(host, ":") { // IPv6 literal
		host = "[" + host + "]"
	}

	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}

	if port != "" {
		host += ":" + port
	}

	return scheme + "://" + host
}

// sameOrigin reports whether the request names the UI's own origin: by the
// Origin header or, when the browser sent none, by the Referer. A request
// with neither is refused.
func (s *Server) sameOrigin(r *http.Request) bool {
	if origin := r.Header.Get("Origin"); origin != "" {
		got := originOf(origin)

		return got != "" && got == s.origin
	}

	if referer := r.Header.Get("Referer"); referer != "" {
		got := originOf(referer)

		return got != "" && got == s.origin
	}

	return false
}

func isSafeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

// csrfValid compares the submitted token with the session's, in constant time.
func csrfValid(want, got string) bool {
	if want == "" || got == "" {
		return false
	}

	return subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1
}

// parseForm reads the submitted form, multipart or not. It returns an error
// only for a body that cannot be read, such as one over the listener's cap.
func parseForm(r *http.Request) error {
	if err := r.ParseMultipartForm(maxFormMemory); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		return err
	}

	return nil
}

// formCSRF reads the token from the submitted form; it is "" when the form
// cannot be read.
func formCSRF(r *http.Request) string {
	if err := parseForm(r); err != nil {
		return ""
	}

	return r.PostFormValue(csrfField)
}
