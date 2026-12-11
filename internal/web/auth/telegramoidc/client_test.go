package telegramoidc

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewValidatesConfig(t *testing.T) {
	t.Parallel()

	base := Config{BotID: 1, ClientSecret: "s", RedirectURL: "https://x.test/cb"}

	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{"zero bot id", func(c *Config) { c.BotID = 0 }},
		{"negative bot id", func(c *Config) { c.BotID = -5 }},
		{"empty secret", func(c *Config) { c.ClientSecret = "" }},
		{"empty redirect", func(c *Config) { c.RedirectURL = "" }},
		{"relative redirect", func(c *Config) { c.RedirectURL = "/auth/callback" }},
		{"bad issuer", func(c *Config) { c.Issuer = "://nope" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := base
			tt.mutate(&cfg)

			if _, err := New(cfg); err == nil {
				t.Fatal("expected error")
			}
		})
	}

	if _, err := New(base); err != nil {
		t.Fatalf("valid config: %v", err)
	}
}

func TestNewDefaultsFromIssuer(t *testing.T) {
	t.Parallel()

	c, err := New(Config{BotID: 1, ClientSecret: "s", RedirectURL: "https://x.test/cb"})
	if err != nil {
		t.Fatal(err)
	}

	if c.cfg.Issuer != "https://oauth.telegram.org" {
		t.Errorf("issuer = %q", c.cfg.Issuer)
	}

	if c.cfg.AuthURL != "https://oauth.telegram.org/auth" ||
		c.cfg.TokenURL != "https://oauth.telegram.org/token" ||
		c.cfg.JWKSURL != "https://oauth.telegram.org/.well-known/jwks.json" {
		t.Errorf("endpoints = %q %q %q", c.cfg.AuthURL, c.cfg.TokenURL, c.cfg.JWKSURL)
	}

	if c.cfg.HTTPClient == nil || c.cfg.Now == nil {
		t.Error("expected default HTTP client and clock")
	}

	// A trailing slash on the issuer must not leak into the derived endpoints
	// (the issuer claim itself is compared as configured, minus the slash).
	c, err = New(Config{BotID: 1, ClientSecret: "s", RedirectURL: "https://x.test/cb", Issuer: "https://idp.test/"})
	if err != nil {
		t.Fatal(err)
	}

	if c.cfg.TokenURL != "https://idp.test/token" || c.cfg.Issuer != "https://idp.test" {
		t.Errorf("trailing slash: issuer=%q token=%q", c.cfg.Issuer, c.cfg.TokenURL)
	}
}

func TestNewRequestIsRandomAndURLSafe(t *testing.T) {
	t.Parallel()

	a, err := NewRequest()
	if err != nil {
		t.Fatal(err)
	}

	b, err := NewRequest()
	if err != nil {
		t.Fatal(err)
	}

	if a == b || a.State == a.Nonce || a.State == a.Verifier || a.Nonce == a.Verifier {
		t.Fatal("values must differ")
	}

	for name, v := range map[string]string{"state": a.State, "verifier": a.Verifier, "nonce": a.Nonce} {
		raw, err := base64.RawURLEncoding.DecodeString(v)
		if err != nil {
			t.Fatalf("%s not raw base64url: %v", name, err)
		}

		if len(raw) < 32 {
			t.Errorf("%s has %d bytes of entropy, want >= 32", name, len(raw))
		}
	}
}

func TestAuthCodeURL(t *testing.T) {
	t.Parallel()

	c, err := New(Config{BotID: testBotID, ClientSecret: testSecret, RedirectURL: testRedir})
	if err != nil {
		t.Fatal(err)
	}

	req := Request{State: "st", Verifier: "ver", Nonce: "no"}

	u, err := url.Parse(c.AuthCodeURL(req))
	if err != nil {
		t.Fatal(err)
	}

	if u.Scheme+"://"+u.Host+u.Path != "https://oauth.telegram.org/auth" {
		t.Errorf("base = %s", u)
	}

	sum := sha256.Sum256([]byte("ver"))
	want := map[string]string{
		"response_type":         "code",
		"client_id":             "123456789",
		"redirect_uri":          testRedir,
		"scope":                 "openid profile",
		"state":                 "st",
		"nonce":                 "no",
		"code_challenge":        base64.RawURLEncoding.EncodeToString(sum[:]),
		"code_challenge_method": "S256",
	}

	q := u.Query()
	for k, v := range want {
		if got := q.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}

	if strings.Contains(u.String(), testSecret) {
		t.Error("authorization URL leaks the client secret")
	}
}

func TestAuthCodeURLKeepsExistingQuery(t *testing.T) {
	t.Parallel()

	c, err := New(Config{BotID: 1, ClientSecret: "s", RedirectURL: "https://x.test/cb", AuthURL: "https://idp.test/auth?tenant=a"})
	if err != nil {
		t.Fatal(err)
	}

	u, err := url.Parse(c.AuthCodeURL(Request{State: "s", Verifier: "v", Nonce: "n"}))
	if err != nil {
		t.Fatal(err)
	}

	if u.Query().Get("tenant") != "a" || u.Query().Get("state") != "s" {
		t.Errorf("query = %v", u.Query())
	}
}

func TestExchangeSuccessAndTokenRequest(t *testing.T) {
	t.Parallel()

	p := newFakeProvider(t)
	key := newKey(t)
	p.setKeys(map[string]*rsa.PrivateKey{"k1": key})
	p.setIDToken(signJWT(t, key, map[string]any{"alg": "RS256", "kid": "k1"}, p.claimsFor(), nil))

	c := p.client(t)
	req := Request{State: "st", Verifier: "the-verifier", Nonce: "NONCE"}

	id, err := c.Exchange(context.Background(), testCode, req)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}

	if id.UserID != 424242 || id.Name != "Ada Admin" {
		t.Errorf("identity = %+v", id)
	}

	if !p.lastOK || p.lastUser != "123456789" || p.lastPass != testSecret {
		t.Errorf("basic auth = %q:%q ok=%v", p.lastUser, p.lastPass, p.lastOK)
	}

	form := p.lastForm
	for k, v := range map[string]string{
		"grant_type":    "authorization_code",
		"code":          testCode,
		"redirect_uri":  testRedir,
		"code_verifier": "the-verifier",
	} {
		if form.Get(k) != v {
			t.Errorf("form %s = %q, want %q", k, form.Get(k), v)
		}
	}

	// The verifier must be the one whose S256 challenge AuthCodeURL sent.
	u, _ := url.Parse(c.AuthCodeURL(req))
	sum := sha256.Sum256([]byte(form.Get("code_verifier")))

	if u.Query().Get("code_challenge") != base64.RawURLEncoding.EncodeToString(sum[:]) {
		t.Error("code_verifier does not match the code_challenge from AuthCodeURL")
	}

	if form.Get("client_secret") != "" {
		t.Error("secret must travel only in the Basic header")
	}
}

func TestExchangeRejectsEmptyInputs(t *testing.T) {
	t.Parallel()

	p := newFakeProvider(t)
	c := p.client(t)

	if _, err := c.Exchange(context.Background(), "", Request{Verifier: "v", Nonce: "n"}); err == nil {
		t.Error("empty code accepted")
	}

	if _, err := c.Exchange(context.Background(), "c", Request{Nonce: "n"}); err == nil {
		t.Error("empty verifier accepted")
	}

	if p.tokenCalls != 0 {
		t.Error("token endpoint must not be called for invalid input")
	}
}

func TestExchangeTokenEndpointErrorsDoNotLeak(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		status   int
		body     string
		wantText string
	}{
		{"400 oauth error", http.StatusBadRequest, `{"error":"invalid_grant","error_description":"code auth-code-1 verifier pkce-verifier-distinctive-value secret s3cr3t-client-secret"}`, "invalid_grant"},
		{"401", http.StatusUnauthorized, `{"error":"invalid_client"}`, "invalid_client"},
		{"500 html", http.StatusInternalServerError, `<html>boom s3cr3t-client-secret auth-code-1 pkce-verifier-distinctive-value</html>`, "500"},
		{"200 not json", http.StatusOK, `not json s3cr3t-client-secret`, ""},
		{"200 no id_token", http.StatusOK, `{"access_token":"x"}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p := newFakeProvider(t)
			p.tokenCode = tt.status
			p.tokenBody = tt.body

			_, err := p.client(t).Exchange(context.Background(), testCode, Request{State: "s", Verifier: testVerifier, Nonce: "NONCE"})
			if err == nil {
				t.Fatal("expected error")
			}

			msg := err.Error()
			for _, secret := range []string{testSecret, testCode, testVerifier, "boom"} {
				if strings.Contains(msg, secret) {
					t.Errorf("error leaks %q: %s", secret, msg)
				}
			}

			if !strings.Contains(msg, tt.wantText) {
				t.Errorf("error %q lacks %q", msg, tt.wantText)
			}
		})
	}
}

func TestExchangeTransportErrorDoesNotLeak(t *testing.T) {
	t.Parallel()

	p := newFakeProvider(t)
	c := p.client(t)
	p.server.Close() // connection refused

	_, err := c.Exchange(context.Background(), testCode, Request{State: "s", Verifier: testVerifier, Nonce: "NONCE"})
	if err == nil {
		t.Fatal("expected error")
	}

	if strings.Contains(err.Error(), testVerifier) || strings.Contains(err.Error(), testSecret) || strings.Contains(err.Error(), testCode) || strings.Contains(err.Error(), p.issuer()) {
		t.Errorf("transport error leaks request data: %v", err)
	}
}

func TestExchangeContextCancelled(t *testing.T) {
	t.Parallel()

	p := newFakeProvider(t)
	c := p.client(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := c.Exchange(ctx, testCode, Request{State: "s", Verifier: "v", Nonce: "NONCE"})
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestExchangeUsesConfiguredTimeoutClient(t *testing.T) {
	t.Parallel()

	c, err := New(Config{BotID: 1, ClientSecret: "s", RedirectURL: "https://x.test/cb"})
	if err != nil {
		t.Fatal(err)
	}

	if c.cfg.HTTPClient.Timeout <= 0 || c.cfg.HTTPClient.Timeout > time.Minute {
		t.Errorf("default client timeout = %v", c.cfg.HTTPClient.Timeout)
	}
}

func TestExchangeDoesNotFollowTokenRedirects(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()

			var hits atomic.Int32

			evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)

				body, _ := io.ReadAll(r.Body)
				if strings.Contains(string(body), testCode) {
					t.Error("authorization code reached the redirect target")
				}

				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(evil.Close)

			token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, evil.URL+"/steal", status)
			}))
			t.Cleanup(token.Close)

			hc := &http.Client{}
			c, err := New(Config{
				BotID: testBotID, ClientSecret: testSecret, RedirectURL: testRedir,
				HTTPClient: hc, Issuer: token.URL,
			})
			if err != nil {
				t.Fatal(err)
			}

			_, err = c.Exchange(context.Background(), testCode, Request{State: "s", Verifier: testVerifier, Nonce: "NONCE"})
			if err == nil {
				t.Fatal("expected error on redirect")
			}

			if hits.Load() != 0 {
				t.Error("redirect target was contacted")
			}

			for _, secret := range []string{testSecret, testCode, testVerifier} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("error leaks %q: %v", secret, err)
				}
			}

			if hc.CheckRedirect != nil {
				t.Error("caller-supplied client was mutated")
			}
		})
	}
}
