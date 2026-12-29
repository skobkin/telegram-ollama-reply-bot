// Package fetch provides the shared, SSRF-hardened HTTP fetcher used to
// download web content for article extraction and the feed tools. It is the single place where
// user-supplied URLs are turned into fetched pages: URL validation, network
// policy (deny-by-default IP ranges and operator deny lists), redirect
// handling, response size limits, and character-set decoding all live here so
// extraction backends never perform their own HTTP requests.
//
// Security model:
//
//   - Direct connections validate the destination at the dial level: every IP
//     the host resolves to is checked against the policy before connecting,
//     which closes DNS-rebinding windows (a resolution that later flips, or a
//     record set mixing public and private addresses, is rejected).
//   - Every URL and redirect hop is checked by name, without any lookup:
//     local-only and numeric host forms and denied domains are refused.
//   - When an operator configures HTTP_PROXY/HTTPS_PROXY (NO_PROXY honored),
//     the connection to the proxy itself is exempt from the IP policy — proxy
//     endpoints are operator infrastructure and frequently live on private
//     networks. Before a hop goes to the proxy, its host is resolved here and
//     refused if any answer is denied (switchable, on by default). A lookup
//     that fails does not refuse the hop, as some setups can resolve public
//     names only on the proxy.
//   - Residual risk behind a proxy: the proxy resolves the name again and may
//     get another answer (split DNS, DNS rebinding). Hosts this side cannot
//     resolve in time are passed on unchecked, including a name whose server
//     stalls on purpose; after such a timeout the later hops of that fetch get
//     only a short lookup, so a slow answer passes there too. Only the proxy's
//     own egress rules are a hard guarantee.
//   - Redirects are re-validated per hop, and the hop budget fails the fetch
//     with an error instead of returning the last response.
package fetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/net/html/charset"
	"golang.org/x/net/http/httpproxy"
)

// Defaults applied when a Limits field is left at its zero value. They match
// the runtime settings' defaults and keep direct use (tests, embedders) safe.
const (
	DefaultTimeout      = 10 * time.Second
	DefaultMaxBodyBytes = int64(2 << 20) // 2 MiB
	DefaultMaxRedirects = 5
	DefaultUserAgent    = "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0"
)

// The lookup made before a hop is handed to a proxy is bounded, as it spends
// the fetch's own budget. After one has timed out, the remaining hops of that
// fetch get the short limit.
const (
	defaultProxyLookupTimeout      = 2 * time.Second
	defaultProxyShortLookupTimeout = 200 * time.Millisecond
)

// Sentinel errors. Callers (and the LLM tool path) see only these wrapped,
// sanitized messages: the underlying causes — resolved addresses, redirect
// targets, response headers — stay in the logs.
var (
	// ErrBlocked is returned when the fetch policy refuses a URL, a resolved
	// address, or a redirect hop.
	ErrBlocked = errors.New("url blocked by fetch policy")
	// ErrBodyTooLarge is returned when the response body exceeds the
	// configured size limit.
	ErrBodyTooLarge = errors.New("response body exceeds size limit")
	// ErrUnsupported is returned for URLs the fetcher does not accept at all:
	// non-HTTP(S) schemes, missing hosts, or embedded credentials.
	ErrUnsupported = errors.New("unsupported url")
	// ErrRedirectLimit is returned when a fetch exceeds the configured
	// redirect budget; the fetch fails, the last response is not returned.
	ErrRedirectLimit = errors.New("too many redirects")
	// ErrNotFeed is returned by FetchFeed when the response is not a feed
	// document: an HTML page, another media type, or a plain-text or untyped
	// body that does not start like XML or JSON.
	ErrNotFeed = errors.New("response is not a feed")
)

// Options configures a Fetcher's fixed policy. DenyCIDRs entries must parse
// as CIDRs or New returns an error.
type Options struct {
	DenyDomains []string
	DenyCIDRs   []string
	// DisableProxyDNSCheck turns off the lookup that refuses proxied
	// destinations resolving to a denied address.
	DisableProxyDNSCheck bool
}

// Limits bounds one fetch. They come from the caller's settings snapshot, so
// a change applies to the next fetch. Zero fields fall back to the package
// defaults.
type Limits struct {
	// Timeout is the whole-exchange budget (dial to last body byte).
	Timeout time.Duration
	// MaxBodyBytes caps the decoded response body.
	MaxBodyBytes int64
	// MaxRedirects caps redirect hops; exceeding it fails the fetch.
	MaxRedirects int
	// UserAgent is sent with the request and every redirect hop.
	UserAgent string
}

func (l Limits) withDefaults() Limits {
	return Limits{
		Timeout:      firstNonZero(l.Timeout, DefaultTimeout),
		MaxBodyBytes: firstNonZero(l.MaxBodyBytes, DefaultMaxBodyBytes),
		MaxRedirects: firstNonZero(l.MaxRedirects, DefaultMaxRedirects),
		UserAgent:    firstNonZero(l.UserAgent, DefaultUserAgent),
	}
}

// requestLimitsKey carries the fetch's limits on the request context, where
// checkRedirect reads them: the client is shared by every fetch, so the
// per-request redirect budget cannot live on it.
type requestLimitsKey struct{}

func limitsFromRequest(req *http.Request) Limits {
	if limits, ok := req.Context().Value(requestLimitsKey{}).(Limits); ok {
		return limits
	}

	return Limits{}.withDefaults()
}

// lookupTimedOutKey carries a per-fetch *atomic.Bool on the request context,
// shared by its redirect hops: once a proxy-side lookup has timed out, the
// remaining hops spend less of the fetch's time on theirs.
type lookupTimedOutKey struct{}

// Page is the result of a successful fetch: the document plus the context
// needed to interpret it.
type Page struct {
	// URL is the final URL after following redirects; relative links and
	// metadata on the page resolve against it.
	URL string
	// ContentType is the raw Content-Type header of the final response.
	ContentType string
	// Body is the (size-capped) document. An HTML page is decoded to UTF-8;
	// a feed (IsFeed) is returned as received so the feed parser can honor
	// the encoding declared in its own prolog.
	Body []byte
	// IsFeed reports that Body is a feed document. It is always false for
	// Fetch, always true for FetchFeed, and tells the two apart for
	// FetchPageOrFeed.
	IsFeed bool
}

// ipResolver is the DNS boundary the fetcher depends on; *net.Resolver
// satisfies it, tests can inject stubs.
type ipResolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// Fetcher downloads pages once per request for the extraction pipeline.
// Construct with New; the zero value is not usable.
type Fetcher struct {
	client     *http.Client
	policy     *policy
	resolver   ipResolver
	proxyAddrs map[string]struct{}

	proxyDNSCheck           bool
	proxyLookupTimeout      time.Duration
	proxyShortLookupTimeout time.Duration

	logger *slog.Logger
}

// New builds a Fetcher from options. It fails when operator-provided CIDRs
// cannot parse. A nil logger is replaced with a package-scoped default.
func New(opts Options, logger *slog.Logger) (*Fetcher, error) {
	if logger == nil {
		logger = slog.Default().With("pkg", "content/fetch")
	}

	deniedCIDRs, err := parseCIDRs(opts.DenyCIDRs)
	if err != nil {
		return nil, fmt.Errorf("content.fetch.deny_cidrs (CONTENT__FETCH__DENY_CIDRS): %w", err)
	}

	denyDomains := make([]string, 0, len(opts.DenyDomains))
	for _, d := range opts.DenyDomains {
		if d = strings.TrimSpace(d); d != "" {
			denyDomains = append(denyDomains, d)
		}
	}

	f := &Fetcher{
		policy: &policy{
			deniedRanges: append(defaultDeniedRanges(), deniedCIDRs...),
			denyDomains:  denyDomains,
		},
		resolver: net.DefaultResolver,
		logger:   logger,

		proxyDNSCheck:           !opts.DisableProxyDNSCheck,
		proxyLookupTimeout:      defaultProxyLookupTimeout,
		proxyShortLookupTimeout: defaultProxyShortLookupTimeout,
	}

	proxyConfig := httpproxy.FromEnvironment()
	proxyFunc := proxyConfig.ProxyFunc()

	// Proxy endpoints are exempt from the IP policy: the transport dials
	// them instead of the destination, and operators legitimately point
	// HTTP_PROXY at internal infrastructure. The set is exact (host:port of
	// the configured proxies); anything else dialed goes through the
	// validating path in dialContext.
	proxyAddrs := make(map[string]struct{}, 2)
	for _, raw := range []string{proxyConfig.HTTPProxy, proxyConfig.HTTPSProxy} {
		if strings.TrimSpace(raw) == "" {
			continue
		}

		proxyURL, parseErr := parseProxyURL(raw)
		if parseErr != nil || proxyURL.Host == "" {
			// The parse error quotes the value, credentials included, so it
			// stays out of the log.
			logger.Debug("skipping unparseable proxy configuration")

			continue
		}

		proxyAddrs[normalizeHostPort(proxyURL)] = struct{}{}

		// Startup diagnostics: scheme and address only. Credentials stay out,
		// also when a malformed value left them in the path.
		safe := url.URL{Scheme: proxyURL.Scheme, Host: proxyURL.Host}
		logger.Info("content fetch proxy configured", "proxy", safe.String())
	}
	if len(proxyAddrs) == 0 {
		logger.Info("content fetch proxy configured", "proxy", "none")
	}
	f.proxyAddrs = proxyAddrs

	transport := http.DefaultTransport.(*http.Transport).Clone()
	// The transport asks for the proxy of every request, redirect hops
	// included, and gets none for NO_PROXY destinations.
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		proxyURL, err := proxyFunc(req.URL)
		if err != nil || proxyURL == nil || !f.proxyDNSCheck {
			return proxyURL, err
		}
		if err := f.checkProxiedDestination(req.Context(), req.URL.Hostname()); err != nil {
			return nil, err
		}

		return proxyURL, nil
	}
	transport.DialContext = f.dialContext

	// No client-wide timeout: each fetch bounds itself with its own limits.
	f.client = &http.Client{
		Transport:     transport,
		CheckRedirect: f.checkRedirect,
	}

	return f, nil
}

// contentKind is what one fetch accepts as a response. It is a per-call
// argument, not Fetcher state: one Fetcher serves article extraction and the
// feed tools at the same time.
type contentKind int

const (
	// kindArticle accepts HTML only. It is the extraction path and must stay
	// that strict.
	kindArticle contentKind = iota
	// kindFeed accepts feed documents only.
	kindFeed
	// kindPageOrFeed accepts HTML (feed discovery) and feed documents.
	kindPageOrFeed
)

const (
	acceptArticle = "text/html, application/xhtml+xml"
	acceptFeed    = "application/rss+xml, application/atom+xml, application/feed+json, application/xml;q=0.9, text/xml;q=0.9, application/json;q=0.8, */*;q=0.1"
	// Pages come first: discovery wants the HTML, and a feed is the answer
	// only when the URL itself is one.
	acceptPageOrFeed = "text/html, application/xhtml+xml, application/rss+xml;q=0.9, application/atom+xml;q=0.9, application/feed+json;q=0.9, application/xml;q=0.8, text/xml;q=0.8, */*;q=0.1"
)

// Fetch downloads rawURL once within limits and returns the decoded HTML
// page. Anything but HTML is rejected with ErrUnsupported. Errors are
// sanitized sentinels (ErrUnsupported, ErrBlocked, ErrBodyTooLarge,
// ErrRedirectLimit) or context errors; network detail stays in the logs.
func (f *Fetcher) Fetch(ctx context.Context, rawURL string, limits Limits) (*Page, error) {
	return f.fetch(ctx, rawURL, limits, kindArticle)
}

// FetchFeed downloads rawURL once and returns it as a feed document: the
// capped bytes as received, not transcoded. Feed media types are accepted
// (RSS, Atom, RDF, JSON Feed, generic XML and JSON). Servers often mislabel
// feeds as text/plain or application/octet-stream, so those and a missing
// type are accepted when the body starts like XML or JSON rather than HTML.
// Any other response, HTML included, fails with ErrNotFeed. The network
// policy, redirect checks, timeout and body limit are those of Fetch.
func (f *Fetcher) FetchFeed(ctx context.Context, rawURL string, limits Limits) (*Page, error) {
	return f.fetch(ctx, rawURL, limits, kindFeed)
}

// FetchPageOrFeed is FetchFeed's counterpart for feed discovery: an HTML
// page comes back decoded to UTF-8 (IsFeed false) and a feed document as
// received (IsFeed true). A mislabeled or untyped body is sniffed: one that
// starts like an HTML page is read as a page, one that starts like XML or JSON
// as a feed. Other responses fail with ErrUnsupported.
func (f *Fetcher) FetchPageOrFeed(ctx context.Context, rawURL string, limits Limits) (*Page, error) {
	return f.fetch(ctx, rawURL, limits, kindPageOrFeed)
}

func (f *Fetcher) fetch(ctx context.Context, rawURL string, limits Limits, kind contentKind) (*Page, error) {
	limits = limits.withDefaults()

	parsed, err := validateURLShape(rawURL)
	if err != nil {
		f.logger.DebugContext(ctx, "url rejected", "error", err)

		return nil, err
	}
	if err := f.checkHopURL(parsed); err != nil {
		return nil, err
	}
	host := parsed.Hostname()

	f.logger.InfoContext(ctx, "fetching page", "host", host)

	// The deadline spans the whole exchange: the body is read below, inside
	// it. Redirect hops inherit the request context and with it the limits.
	ctx, cancel := context.WithTimeout(ctx, limits.Timeout)
	defer cancel()
	ctx = context.WithValue(ctx, requestLimitsKey{}, limits)
	ctx = context.WithValue(ctx, lookupTimedOutKey{}, new(atomic.Bool))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		f.logger.Debug("request construction failed", "host", host, "error", err)

		return nil, fmt.Errorf("%w: malformed request url", ErrUnsupported)
	}
	req.Header.Set("User-Agent", limits.UserAgent)
	req.Header.Set("Accept", acceptHeader(kind))

	resp, err := f.client.Do(req)
	if err != nil {
		f.logger.Debug("http request failed", "host", host, "error", err)

		return nil, sanitizeTransportError(err)
	}
	defer func() { _ = resp.Body.Close() }()

	// resp.Request.URL is the destination of the last hop (post-redirect);
	// it is what relative links and metadata on the page resolve against.
	finalURL := ""
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		f.logger.Debug("unexpected status", "host", host, "status", resp.Status)

		return nil, fmt.Errorf("fetch failed: unexpected status %s", http.StatusText(resp.StatusCode))
	}

	contentType := resp.Header.Get("Content-Type")
	class := classifyContentType(contentType)
	asFeed, err := f.acceptResponse(kind, class, host, contentType)
	if err != nil {
		return nil, err
	}

	var body []byte
	if asFeed {
		body, err = readLimited(resp.Body, limits.MaxBodyBytes)
		switch {
		case err != nil || class != classAmbiguous || looksLikeFeed(body):
		case kind == kindPageOrFeed && looksLikeHTML(body):
			// An HTML page served as text/plain, octet-stream or without a
			// type: discovery still reads it as a page, decoded like one.
			asFeed = false
			var decoded io.Reader
			decoded, err = charset.NewReader(bytes.NewReader(body), contentType)
			if err != nil {
				f.logger.Debug("charset detection failed", "host", host, "error", err)

				return nil, fmt.Errorf("fetch failed: charset decoding error")
			}
			body, err = readLimited(decoded, limits.MaxBodyBytes)
		default:
			f.logger.Debug("untyped body is not a feed", "host", host, "content_type", contentType)

			err = rejectResponse(kind)
		}
	} else {
		// Decode to UTF-8 first (label from headers or document sniffing),
		// then cap the decoded size. The +1 probe distinguishes "exactly at
		// the cap" from "over it".
		var decoded io.Reader
		decoded, err = charset.NewReader(resp.Body, contentType)
		if err != nil {
			f.logger.Debug("charset detection failed", "host", host, "error", err)

			return nil, fmt.Errorf("fetch failed: charset decoding error")
		}
		body, err = readLimited(decoded, limits.MaxBodyBytes)
	}
	if err != nil {
		f.logger.Debug("body read failed", "host", host, "error", err)

		return nil, err
	}

	f.logger.InfoContext(ctx, "page fetched", "host", host, "bytes", len(body))

	return &Page{
		URL:         finalURL,
		ContentType: contentType,
		Body:        body,
		IsFeed:      asFeed,
	}, nil
}

func acceptHeader(kind contentKind) string {
	switch kind {
	case kindFeed:
		return acceptFeed
	case kindPageOrFeed:
		return acceptPageOrFeed
	default:
		return acceptArticle
	}
}

// rejectResponse is the error for a response the kind does not accept.
func rejectResponse(kind contentKind) error {
	if kind == kindFeed {
		return ErrNotFeed
	}

	if kind == kindPageOrFeed {
		return fmt.Errorf("%w: response is neither an html document nor a feed", ErrUnsupported)
	}

	return fmt.Errorf("%w: response is not an html document", ErrUnsupported)
}

// acceptResponse decides from the Content-Type whether the kind takes the
// response and whether it is read as a feed (raw) or a page (decoded). An
// ambiguous type is read as a feed candidate; the body is sniffed after the
// read.
func (f *Fetcher) acceptResponse(kind contentKind, class contentClass, host, contentType string) (asFeed bool, err error) {
	switch {
	case class == classHTML && kind != kindFeed:
		return false, nil
	case (class == classFeed || class == classAmbiguous) && kind != kindArticle:
		return true, nil
	}

	f.logger.Debug("unsupported content type", "host", host, "content_type", contentType)

	return false, rejectResponse(kind)
}

// validateURLShape is the pre-flight parse of the caller-supplied URL:
// requestable shape only (it parses, HTTP/HTTPS scheme, no credentials, a
// host present). Policy checks live in checkHopURL; resolved addresses are
// validated separately at dial time.
func validateURLShape(rawURL string) (*url.URL, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("%w: url does not parse", ErrUnsupported)
	}

	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		// Allowed.
	default:
		return nil, fmt.Errorf("%w: scheme %q is not supported", ErrUnsupported, parsed.Scheme)
	}

	if parsed.User != nil {
		return nil, fmt.Errorf("%w: embedded credentials are not allowed", ErrUnsupported)
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("%w: url has no host", ErrUnsupported)
	}

	return parsed, nil
}

// checkHopURL validates one request destination (initial URL or redirect
// hop) against the policy: shape rules plus the hostname deny list. It is
// the URL-level half of the policy; resolved IP addresses are gated in
// dialContext, or in checkProxiedDestination behind a proxy. Errors are
// sanitized sentinels — the reason for a refusal must not leak target details
// to callers.
func (f *Fetcher) checkHopURL(u *url.URL) error {
	if u == nil {
		return fmt.Errorf("%w: empty url", ErrUnsupported)
	}

	if _, err := validateURLShape(u.String()); err != nil {
		return err
	}

	if !f.policy.allowedHostname(u.Hostname()) {
		return ErrBlocked
	}

	return nil
}

// checkRedirect is the http.Client redirect policy: re-validate every hop
// against the same rules as the initial URL, and fail the fetch once more
// than the request's MaxRedirects redirects would be followed — the last
// response is never quietly returned. via holds the already-followed
// requests, so len(via) == MaxRedirects is still the legitimate destination
// request after the final allowed redirect.
func (f *Fetcher) checkRedirect(req *http.Request, via []*http.Request) error {
	limits := limitsFromRequest(req)
	if len(via) > limits.MaxRedirects {
		return fmt.Errorf("%w (max %d)", ErrRedirectLimit, limits.MaxRedirects)
	}

	return f.checkHopURL(req.URL)
}

// checkProxiedDestination resolves a host that is about to be requested
// through a proxy and refuses it with ErrBlocked if any answer is denied, the
// rule dialContext applies to direct connections. A failed lookup allows the
// request (see the package docs); the end of the fetch's own context does not.
func (f *Fetcher) checkProxiedDestination(ctx context.Context, host string) error {
	host, ok := asciiHostname(host)
	// checkHopURL has already refused hosts that do not convert and judged
	// address literals: neither needs a lookup.
	if !ok || net.ParseIP(host) != nil {
		return nil
	}

	timedOut, _ := ctx.Value(lookupTimedOutKey{}).(*atomic.Bool)
	timeout := f.proxyLookupTimeout
	if timedOut != nil && timedOut.Load() {
		timeout = f.proxyShortLookupTimeout
	}

	lookupCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	addrs, err := f.resolver.LookupIPAddr(lookupCtx, host)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err != nil {
		var netErr net.Error
		if timedOut != nil && (lookupCtx.Err() != nil || errors.As(err, &netErr) && netErr.Timeout()) {
			timedOut.Store(true)
		}
		f.logger.DebugContext(ctx, "proxied destination not checked, lookup failed", "host", host, "error", err)

		return nil
	}

	for _, candidate := range addrs {
		if !f.policy.allowedIP(candidate.IP) {
			f.logger.DebugContext(ctx, "proxied destination resolves to a denied address", "host", host)

			return ErrBlocked
		}
	}

	return nil
}

// dialContext is the transport's DialContext. Addresses matching a configured
// proxy are dialed as-is (operator infrastructure, see package docs);
// everything else must resolve to — or literally be — an allowed IP before
// any connection is made.
//
// The happy-eyeballs race of net.Dialer is traded for sequential attempts
// through the resolved addresses: policy validation must gate every
// candidate, and first-success-wins keeps the decision point in one place.
func (f *Fetcher) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("fetch failed: malformed dial address")
	}

	if _, isProxy := f.proxyAddrs[addr]; isProxy {
		var d net.Dialer

		return d.DialContext(ctx, network, addr)
	}

	if ip := net.ParseIP(host); ip != nil {
		// Literal IP destination: validated here, at dial time, so an
		// embedded private address is stopped regardless of earlier checks.
		if !f.policy.allowedIP(ip) {
			return nil, ErrBlocked
		}

		var d net.Dialer

		return d.DialContext(ctx, network, addr)
	}

	// Hostname: resolve it here instead of letting the dialer do it, so
	// every returned address can be checked — fail closed on a record set
	// that mixes public and private addresses (the DNS-rebinding case).
	addrs, err := f.resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("fetch failed: dns resolution error")
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("fetch failed: dns resolution returned no addresses")
	}

	targets := make([]string, 0, len(addrs))
	for _, candidate := range addrs {
		if !f.policy.allowedIP(candidate.IP) {
			return nil, ErrBlocked
		}
		targets = append(targets, net.JoinHostPort(candidate.IP.String(), port))
	}

	var firstErr error
	for _, target := range targets {
		var d net.Dialer
		conn, dialErr := d.DialContext(ctx, network, target)
		if dialErr == nil {
			return conn, nil
		}
		if firstErr == nil {
			firstErr = dialErr
		}
		// A cancelled or expired context ends the loop: the request is
		// already gone.
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}

	return nil, firstErr
}

// readLimited reads at most maxBodyBytes from r, failing with
// ErrBodyTooLarge when the stream is longer. Context cancellation and
// deadline errors pass through unchanged so callers can react to them.
func readLimited(r io.Reader, maxBodyBytes int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxBodyBytes+1))
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}

		return nil, fmt.Errorf("fetch failed: body read error")
	}
	if int64(len(body)) > maxBodyBytes {
		return nil, ErrBodyTooLarge
	}

	return body, nil
}

// sanitizeTransportError folds transport-layer failures into caller-safe
// errors: policy sentinels and context errors pass through unchanged, and
// everything else loses its wrapped detail (which can contain resolved
// addresses and header material) — the cause stays in the debug log.
func sanitizeTransportError(err error) error {
	switch {
	case errors.Is(err, ErrBlocked),
		errors.Is(err, ErrRedirectLimit),
		errors.Is(err, context.Canceled),
		errors.Is(err, context.DeadlineExceeded):
		return err
	}

	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		err = urlErr.Err
	}

	return fmt.Errorf("fetch failed: %w", err)
}

// contentClass sorts a response's media type for the content kinds.
type contentClass int

const (
	classOther contentClass = iota
	classHTML
	classFeed
	// classAmbiguous covers the types servers commonly mislabel feeds with
	// (text/plain, application/octet-stream) and a missing or malformed
	// header: usable only after the body is sniffed.
	classAmbiguous
)

// mediaType returns the lowercased media type of a Content-Type header value,
// or "" when it is missing or malformed.
func mediaType(contentType string) string {
	parsed, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	}

	return parsed
}

func classifyContentType(contentType string) contentClass {
	switch mediaType(contentType) {
	case "text/html", "application/xhtml+xml":
		return classHTML
	case "application/rss+xml", "application/atom+xml", "application/rdf+xml",
		"application/feed+json", "application/json", "application/xml", "text/xml":
		return classFeed
	case "text/plain", "application/octet-stream", "binary/octet-stream", "":
		return classAmbiguous
	default:
		return classOther
	}
}

// looksLikeFeed reports whether an untyped body starts like an XML or JSON
// document and not like an HTML page. It gates only the mislabeled-type
// case; the feed parser makes the real decision.
func looksLikeFeed(body []byte) bool {
	head := bodyHead(body)
	if len(head) == 0 || (head[0] != '<' && head[0] != '{') {
		return false
	}

	return !startsLikeHTML(head)
}

// looksLikeHTML reports whether an untyped body starts like an HTML page.
func looksLikeHTML(body []byte) bool {
	return startsLikeHTML(bodyHead(body))
}

// bodyHead is the start of a body without a UTF-8 byte order mark and
// leading whitespace.
func bodyHead(body []byte) []byte {
	return bytes.TrimLeft(bytes.TrimPrefix(body, []byte("\xef\xbb\xbf")), " \t\r\n")
}

func startsLikeHTML(head []byte) bool {
	if len(head) > 15 {
		head = head[:15]
	}
	lower := bytes.ToLower(head)

	return bytes.HasPrefix(lower, []byte("<!doctype html")) || bytes.HasPrefix(lower, []byte("<html"))
}

// parseProxyURL reads a proxy setting the way httpproxy does for the
// transport: a value that is not a full URL, such as "proxy:3128", is taken as
// an http:// one.
func parseProxyURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		if withScheme, schemeErr := url.Parse("http://" + raw); schemeErr == nil {
			return withScheme, nil
		}
	}

	return parsed, err
}

// normalizeHostPort renders a proxy URL as the host:port the transport will
// actually dial, filling in the scheme's default port when unset.
func normalizeHostPort(u *url.URL) string {
	if _, _, err := net.SplitHostPort(u.Host); err == nil {
		return u.Host
	}

	port := "80"
	switch strings.ToLower(u.Scheme) {
	case "https":
		port = "443"
	case "socks5", "socks5h":
		port = "1080"
	}

	return net.JoinHostPort(u.Hostname(), port)
}

func firstNonZero[T ~int | ~int64 | string](value, fallback T) T {
	var zero T
	if value == zero {
		return fallback
	}

	return value
}
