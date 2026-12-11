package telegramoidc

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testBotID  = int64(123456789)
	testSecret = "s3cr3t-client-secret"
	testRedir  = "https://bot.example.test/auth/callback"
	testCode   = "auth-code-1"

	// testVerifier is distinctive so leak checks can search for it.
	testVerifier = "pkce-verifier-distinctive-value"
)

var testNow = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

func newKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	return key
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func jsonB64(t *testing.T, v any) string {
	t.Helper()

	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	return b64(raw)
}

// signJWT builds a compact JWS; alg and kid go into the header, and the
// signature is RS256 over header.payload unless sig overrides it.
func signJWT(t *testing.T, key *rsa.PrivateKey, header map[string]any, claims map[string]any, sig []byte) string {
	t.Helper()

	signingInput := jsonB64(t, header) + "." + jsonB64(t, claims)
	if sig == nil {
		sum := sha256.Sum256([]byte(signingInput))

		var err error

		sig, err = rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
	}

	return signingInput + "." + b64(sig)
}

func validClaims() map[string]any {
	return map[string]any{
		"iss":   "ISSUER",
		"aud":   "123456789",
		"sub":   "opaque-sub",
		"id":    424242,
		"name":  "Ada Admin",
		"iat":   testNow.Add(-time.Minute).Unix(),
		"exp":   testNow.Add(10 * time.Minute).Unix(),
		"nonce": "NONCE",
	}
}

// fakeProvider is an httptest OIDC provider serving JWKS and token endpoints.
type fakeProvider struct {
	t      *testing.T
	server *httptest.Server

	mu         sync.Mutex
	keys       map[string]*rsa.PrivateKey // kid -> key published in JWKS
	idToken    string                     // id_token the token endpoint returns
	tokenCode  int                        // non-zero forces a status code
	tokenBody  string                     // body for forced status
	jwksCalls  int
	tokenCalls int
	lastForm   url.Values
	lastUser   string
	lastPass   string
	lastOK     bool
}

func newFakeProvider(t *testing.T) *fakeProvider {
	t.Helper()

	p := &fakeProvider{t: t, keys: map[string]*rsa.PrivateKey{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/jwks.json", p.serveJWKS)
	mux.HandleFunc("/token", p.serveToken)
	p.server = httptest.NewServer(mux)
	t.Cleanup(p.server.Close)

	return p
}

func (p *fakeProvider) issuer() string { return p.server.URL }

func (p *fakeProvider) setKeys(keys map[string]*rsa.PrivateKey) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.keys = keys
}

func (p *fakeProvider) setIDToken(tok string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.idToken = tok
}

func (p *fakeProvider) serveJWKS(w http.ResponseWriter, _ *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.jwksCalls++

	type jwk struct {
		Kty string `json:"kty"`
		Kid string `json:"kid"`
		Use string `json:"use"`
		Alg string `json:"alg"`
		N   string `json:"n"`
		E   string `json:"e"`
	}

	set := struct {
		Keys []jwk `json:"keys"`
	}{}

	for kid, key := range p.keys {
		set.Keys = append(set.Keys, jwk{
			Kty: "RSA", Kid: kid, Use: "sig", Alg: "RS256",
			N: b64(key.N.Bytes()),
			E: b64(big.NewInt(int64(key.E)).Bytes()),
		})
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(set)
}

func (p *fakeProvider) serveToken(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.tokenCalls++
	_ = r.ParseForm()
	p.lastForm = r.PostForm
	p.lastUser, p.lastPass, p.lastOK = r.BasicAuth()

	if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		http.Error(w, "bad request", http.StatusBadRequest)

		return
	}

	if p.tokenCode != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(p.tokenCode)
		_, _ = w.Write([]byte(p.tokenBody))

		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": "at", "token_type": "Bearer", "expires_in": 3600, "id_token": p.idToken,
	})
}

func (p *fakeProvider) client(t *testing.T) *Client {
	t.Helper()

	c, err := New(Config{
		BotID:        testBotID,
		ClientSecret: testSecret,
		RedirectURL:  testRedir,
		HTTPClient:   p.server.Client(),
		Issuer:       p.issuer(),
		Now:          func() time.Time { return testNow },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return c
}

// claimsFor returns validClaims with the issuer filled in.
func (p *fakeProvider) claimsFor() map[string]any {
	c := validClaims()
	c["iss"] = p.issuer()

	return c
}
