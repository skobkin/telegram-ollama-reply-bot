// Package telegramoidc is a minimal OpenID Connect client for Telegram's
// "Log in with Telegram" flow (https://core.telegram.org/bots/telegram-login):
// authorization code with PKCE (S256), HTTP Basic client authentication, and
// RS256 ID tokens verified against the issuer's JWKS. It uses only the
// standard library and knows nothing about sessions or admin membership; the
// caller decides what a verified Telegram user ID is allowed to do.
package telegramoidc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"telegram-ollama-reply-bot/internal/support/httpclient"
	"telegram-ollama-reply-bot/internal/support/safeerr"
)

const (
	// DefaultIssuer is Telegram's OpenID Connect issuer.
	DefaultIssuer = "https://oauth.telegram.org"

	// maxResponseBytes bounds every response body read from the provider.
	maxResponseBytes = 1 << 20

	// defaultHTTPTimeout applies to the default HTTP client only.
	defaultHTTPTimeout = 15 * time.Second

	entropyBytes = 32
)

var (
	errTokenRequest = errors.New("telegram oidc: token request failed")
	errTokenReply   = errors.New("telegram oidc: invalid token response")
)

// Config configures a Client. BotID, ClientSecret and RedirectURL are
// required; everything else has a default.
type Config struct {
	// BotID is the numeric Telegram bot ID, used as OAuth client ID and as the
	// expected ID token audience.
	BotID int64
	// ClientSecret is the Client Secret from BotFather's Login Widget section.
	ClientSecret string
	// RedirectURL is the callback registered in BotFather's Redirect URIs.
	RedirectURL string
	// HTTPClient performs token and JWKS requests. The default honours the
	// standard proxy environment variables and has a 15 s timeout.
	HTTPClient *http.Client
	// Issuer is the expected "iss" claim; default "https://oauth.telegram.org".
	Issuer string
	// AuthURL, TokenURL and JWKSURL default to "/auth", "/token" and
	// "/.well-known/jwks.json" under Issuer.
	AuthURL, TokenURL, JWKSURL string
	// Now is the clock; default time.Now.
	Now func() time.Time
}

// Client runs the authorization code flow against one issuer. It is safe for
// concurrent use.
type Client struct {
	cfg Config

	jwksMu        sync.Mutex
	jwksKeys      map[string]*rsa.PublicKey
	jwksFetchedAt time.Time
}

// Identity is the verified result of a successful exchange.
type Identity struct {
	// UserID is the numeric Telegram user ID.
	UserID int64
	// Name is the display name from the token, if any. It is informational
	// only and must not be used for authorization.
	Name string
}

// Request holds the per-sign-in secrets the caller stores (for example in a
// short-lived cookie) between the redirect and the callback.
type Request struct {
	State, Verifier, Nonce string
}

// New validates cfg, fills in defaults and returns a Client.
func New(cfg Config) (*Client, error) {
	if cfg.BotID <= 0 {
		return nil, errors.New("telegram oidc: bot ID must be positive")
	}

	if cfg.ClientSecret == "" {
		return nil, errors.New("telegram oidc: client secret is required")
	}

	if err := requireAbsoluteURL("redirect URL", cfg.RedirectURL); err != nil {
		return nil, err
	}

	if cfg.Issuer == "" {
		cfg.Issuer = DefaultIssuer
	}

	if err := requireAbsoluteURL("issuer", cfg.Issuer); err != nil {
		return nil, err
	}

	cfg.Issuer = strings.TrimRight(cfg.Issuer, "/")

	if cfg.AuthURL == "" {
		cfg.AuthURL = cfg.Issuer + "/auth"
	}

	if cfg.TokenURL == "" {
		cfg.TokenURL = cfg.Issuer + "/token"
	}

	if cfg.JWKSURL == "" {
		cfg.JWKSURL = cfg.Issuer + "/.well-known/jwks.json"
	}

	for name, raw := range map[string]string{"auth URL": cfg.AuthURL, "token URL": cfg.TokenURL, "JWKS URL": cfg.JWKSURL} {
		if err := requireAbsoluteURL(name, raw); err != nil {
			return nil, err
		}
	}

	if cfg.HTTPClient == nil {
		cfg.HTTPClient = httpclient.New()
		cfg.HTTPClient.Timeout = defaultHTTPTimeout
	}

	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	return &Client{cfg: cfg}, nil
}

func requireAbsoluteURL(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("telegram oidc: %s must be an absolute URL", name)
	}

	return nil
}

// NewRequest returns fresh random state, PKCE verifier and nonce values, each
// 32 random bytes encoded as unpadded base64url.
func NewRequest() (Request, error) {
	state, err := randomToken()
	if err != nil {
		return Request{}, err
	}

	verifier, err := randomToken()
	if err != nil {
		return Request{}, err
	}

	nonce, err := randomToken()
	if err != nil {
		return Request{}, err
	}

	return Request{State: state, Verifier: verifier, Nonce: nonce}, nil
}

func randomToken() (string, error) {
	buf := make([]byte, entropyBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("telegram oidc: read random bytes: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// AuthCodeURL returns the URL to send the browser to for sign-in.
func (c *Client) AuthCodeURL(r Request) string {
	sum := sha256.Sum256([]byte(r.Verifier))

	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {strconv.FormatInt(c.cfg.BotID, 10)},
		"redirect_uri":          {c.cfg.RedirectURL},
		"scope":                 {"openid profile"},
		"state":                 {r.State},
		"nonce":                 {r.Nonce},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
	}

	u, err := url.Parse(c.cfg.AuthURL)
	if err != nil { // New validated the URL, so this is unreachable.
		return c.cfg.AuthURL
	}

	existing := u.Query()
	for k, v := range q {
		existing[k] = v
	}

	u.RawQuery = existing.Encode()

	return u.String()
}

// Exchange redeems an authorization code and returns the verified identity.
// Errors never contain the code, the client secret or the ID token.
func (c *Client) Exchange(ctx context.Context, code string, r Request) (Identity, error) {
	if code == "" {
		return Identity{}, errors.New("telegram oidc: empty authorization code")
	}

	if r.Verifier == "" {
		return Identity{}, errors.New("telegram oidc: empty PKCE verifier")
	}

	idToken, err := c.redeem(ctx, code, r.Verifier)
	if err != nil {
		return Identity{}, err
	}

	return c.verify(ctx, idToken, r.Nonce)
}

func (c *Client) redeem(ctx context.Context, code, verifier string) (string, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {c.cfg.RedirectURL},
		"code_verifier": {verifier},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", safeerr.WrapTransport(errTokenRequest, err)
	}

	req.SetBasicAuth(strconv.FormatInt(c.cfg.BotID, 10), c.cfg.ClientSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	// Never follow redirects here: on a cross-host 307/308 Go would re-send
	// the form body with the code and the PKCE verifier.
	body, status, err := c.do(req, false)
	if err != nil {
		return "", safeerr.WrapTransport(errTokenRequest, err)
	}

	if status != http.StatusOK {
		return "", fmt.Errorf("%w: status %d%s", errTokenRequest, status, oauthErrorSuffix(body))
	}

	var reply struct {
		IDToken string `json:"id_token"`
	}

	if err := json.Unmarshal(body, &reply); err != nil || reply.IDToken == "" {
		return "", fmt.Errorf("%w: no id_token in reply", errTokenReply)
	}

	return reply.IDToken, nil
}

// do sends req and returns the size-limited body and status code. The body is
// read fully so the connection can be reused. With followRedirects false a
// 3xx response is returned as is, using a per-call copy of the client so the
// caller-supplied one is never mutated.
func (c *Client) do(req *http.Request, followRedirects bool) ([]byte, int, error) {
	hc := c.cfg.HTTPClient
	if !followRedirects {
		clone := *hc
		clone.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		hc = &clone
	}

	resp, err := hc.Do(req)
	if err != nil {
		return nil, 0, err
	}

	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, 0, err
	}

	if len(body) > maxResponseBytes {
		return nil, 0, errors.New("response too large")
	}

	return body, resp.StatusCode, nil
}

// oauthErrorSuffix extracts the short RFC 6749 "error" code (for example
// "invalid_grant") from an error body. Descriptions and anything else the
// server echoes are dropped.
func oauthErrorSuffix(body []byte) string {
	var reply struct {
		Error string `json:"error"`
	}

	if json.Unmarshal(body, &reply) != nil || reply.Error == "" || len(reply.Error) > 64 {
		return ""
	}

	for _, r := range reply.Error {
		if (r < 'a' || r > 'z') && r != '_' {
			return ""
		}
	}

	return " (" + reply.Error + ")"
}
