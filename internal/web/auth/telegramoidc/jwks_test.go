package telegramoidc

import (
	"bytes"
	"context"
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.t = c.t.Add(d)
}

func clockClient(t *testing.T, p *fakeProvider, clk *clock) *Client {
	t.Helper()

	c, err := New(Config{
		BotID: testBotID, ClientSecret: testSecret, RedirectURL: testRedir,
		HTTPClient: p.server.Client(), Issuer: p.issuer(), Now: clk.now,
	})
	if err != nil {
		t.Fatal(err)
	}

	return c
}

func tokenFor(t *testing.T, p *fakeProvider, clk *clock, key *rsa.PrivateKey, kid string) string {
	t.Helper()

	claims := p.claimsFor()
	now := clk.now()
	claims["iat"] = now.Add(-time.Minute).Unix()
	claims["exp"] = now.Add(10 * time.Minute).Unix()

	return signJWT(t, key, map[string]any{"alg": "RS256", "kid": kid}, claims, nil)
}

func TestJWKSCachedBetweenExchanges(t *testing.T) {
	t.Parallel()

	p := newFakeProvider(t)
	key := newKey(t)
	p.setKeys(map[string]*rsa.PrivateKey{"k1": key})

	clk := &clock{t: testNow}
	c := clockClient(t, p, clk)

	for range 3 {
		p.setIDToken(tokenFor(t, p, clk, key, "k1"))

		if _, err := exchange(t, p, c); err != nil {
			t.Fatal(err)
		}
	}

	if p.jwksCalls != 1 {
		t.Errorf("jwks fetched %d times, want 1", p.jwksCalls)
	}
}

func TestJWKSRefetchedAfterTTL(t *testing.T) {
	t.Parallel()

	p := newFakeProvider(t)
	key := newKey(t)
	p.setKeys(map[string]*rsa.PrivateKey{"k1": key})

	clk := &clock{t: testNow}
	c := clockClient(t, p, clk)

	p.setIDToken(tokenFor(t, p, clk, key, "k1"))

	if _, err := exchange(t, p, c); err != nil {
		t.Fatal(err)
	}

	clk.advance(59 * time.Minute)
	p.setIDToken(tokenFor(t, p, clk, key, "k1"))

	if _, err := exchange(t, p, c); err != nil {
		t.Fatal(err)
	}

	if p.jwksCalls != 1 {
		t.Fatalf("within TTL: jwks fetched %d times, want 1", p.jwksCalls)
	}

	clk.advance(2 * time.Minute) // past 1 h since the first fetch
	p.setIDToken(tokenFor(t, p, clk, key, "k1"))

	if _, err := exchange(t, p, c); err != nil {
		t.Fatal(err)
	}

	if p.jwksCalls != 2 {
		t.Errorf("after TTL: jwks fetched %d times, want 2", p.jwksCalls)
	}
}

func TestJWKSRefetchOnUnknownKIDAfterRotation(t *testing.T) {
	t.Parallel()

	p := newFakeProvider(t)
	oldKey, newK := newKey(t), newKey(t)
	p.setKeys(map[string]*rsa.PrivateKey{"old": oldKey})

	clk := &clock{t: testNow}
	c := clockClient(t, p, clk)

	p.setIDToken(tokenFor(t, p, clk, oldKey, "old"))

	if _, err := exchange(t, p, c); err != nil {
		t.Fatal(err)
	}

	// The provider rotates; the new kid is unknown to the cached set.
	p.setKeys(map[string]*rsa.PrivateKey{"new": newK})
	p.setIDToken(tokenFor(t, p, clk, newK, "new"))

	if _, err := exchange(t, p, c); err != nil {
		t.Fatalf("rotated key rejected: %v", err)
	}

	if p.jwksCalls != 2 {
		t.Errorf("jwks fetched %d times, want 2", p.jwksCalls)
	}
}

func TestJWKSUnknownKIDRefetchesOnlyOnce(t *testing.T) {
	t.Parallel()

	p := newFakeProvider(t)
	key := newKey(t)
	p.setKeys(map[string]*rsa.PrivateKey{"k1": key})

	clk := &clock{t: testNow}
	c := clockClient(t, p, clk)

	p.setIDToken(tokenFor(t, p, clk, key, "ghost"))

	if _, err := exchange(t, p, c); err == nil {
		t.Fatal("expected error for unknown kid")
	}

	// First call: cold cache fetch only (that fetch is the refetch).
	if p.jwksCalls != 1 {
		t.Errorf("cold cache: jwks fetched %d times, want 1", p.jwksCalls)
	}

	// Warm cache, unknown kid: exactly one refetch per verification.
	if _, err := exchange(t, p, c); err == nil {
		t.Fatal("expected error for unknown kid")
	}

	if p.jwksCalls != 2 {
		t.Errorf("warm cache: jwks fetched %d times, want 2", p.jwksCalls)
	}
}

func TestJWKSFetchFailure(t *testing.T) {
	t.Parallel()

	p := newFakeProvider(t)
	key := newKey(t)

	clk := &clock{t: testNow}
	c := clockClient(t, p, clk)
	c.cfg.JWKSURL = p.issuer() + "/missing"

	p.setIDToken(tokenFor(t, p, clk, key, "k1"))

	if _, err := exchange(t, p, c); err == nil {
		t.Fatal("expected error when JWKS endpoint is not available")
	}
}

func TestJWKSIgnoresUnusableKeys(t *testing.T) {
	t.Parallel()

	keys, err := parseJWKS([]byte(`{"keys":[
		{"kty":"EC","kid":"ec","crv":"P-256","x":"AA","y":"AA"},
		{"kty":"RSA","kid":"enc","use":"enc","n":"AQAB","e":"AQAB"},
		{"kty":"RSA","n":"AQAB","e":"AQAB"},
		{"kty":"RSA","kid":"bad","n":"!!","e":"AQAB"},
		{"kty":"RSA","kid":"zero","n":"AQAB","e":"AA"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}

	if len(keys) != 0 {
		t.Errorf("parsed %d keys, want 0", len(keys))
	}

	if _, err := parseJWKS([]byte(`not json`)); err == nil {
		t.Error("expected error for invalid JSON")
	}
}

func TestJWKSOversizedResponseRejected(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"keys":[],"pad":"`))
		_, _ = w.Write(bytes.Repeat([]byte("a"), maxResponseBytes))
		_, _ = w.Write([]byte(`"}`))
	}))
	t.Cleanup(srv.Close)

	c, err := New(Config{
		BotID: testBotID, ClientSecret: testSecret, RedirectURL: testRedir,
		HTTPClient: srv.Client(), Issuer: srv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := c.fetchJWKS(context.Background()); err == nil {
		t.Fatal("expected error for oversized JWKS")
	}
}
