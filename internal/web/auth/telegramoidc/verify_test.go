package telegramoidc

import (
	"context"
	"crypto/rsa"
	"strings"
	"testing"
	"time"
)

func exchange(t *testing.T, _ *fakeProvider, c *Client) (Identity, error) {
	t.Helper()

	return c.Exchange(context.Background(), testCode, Request{State: "s", Verifier: "v", Nonce: "NONCE"})
}

func TestVerifyTable(t *testing.T) {
	t.Parallel()

	key := newKey(t)
	other := newKey(t)

	rs := map[string]any{"alg": "RS256", "kid": "k1"}

	tests := []struct {
		name    string
		header  map[string]any
		mutate  func(p *fakeProvider, c map[string]any)
		signer  *rsa.PrivateKey
		sig     []byte
		want    Identity
		wantErr string
	}{
		{
			name: "valid id claim", header: rs,
			want: Identity{UserID: 424242, Name: "Ada Admin"},
		},
		{
			name: "valid aud array", header: rs,
			mutate: func(_ *fakeProvider, c map[string]any) { c["aud"] = []string{"other", "123456789"} },
			want:   Identity{UserID: 424242, Name: "Ada Admin"},
		},
		{
			name: "id as numeric string", header: rs,
			mutate: func(_ *fakeProvider, c map[string]any) { c["id"] = "555" },
			want:   Identity{UserID: 555, Name: "Ada Admin"},
		},
		{
			name: "id wins over sub", header: rs,
			mutate: func(_ *fakeProvider, c map[string]any) { c["sub"] = "999" },
			want:   Identity{UserID: 424242, Name: "Ada Admin"},
		},
		{
			name: "token without nonce is accepted", header: rs,
			mutate: func(_ *fakeProvider, c map[string]any) { delete(c, "nonce") },
			want:   Identity{UserID: 424242, Name: "Ada Admin"},
		},
		{
			name: "missing iat is accepted", header: rs,
			mutate: func(_ *fakeProvider, c map[string]any) { delete(c, "iat") },
			want:   Identity{UserID: 424242, Name: "Ada Admin"},
		},
		{
			name: "name falls back to preferred_username", header: rs,
			mutate: func(_ *fakeProvider, c map[string]any) { delete(c, "name"); c["preferred_username"] = "ada" },
			want:   Identity{UserID: 424242, Name: "ada"},
		},
		{
			name: "iat within leeway", header: rs,
			mutate: func(_ *fakeProvider, c map[string]any) { c["iat"] = testNow.Add(30 * time.Second).Unix() },
			want:   Identity{UserID: 424242, Name: "Ada Admin"},
		},
		{
			name: "exp within leeway", header: rs,
			mutate: func(_ *fakeProvider, c map[string]any) { c["exp"] = testNow.Add(-30 * time.Second).Unix() },
			want:   Identity{UserID: 424242, Name: "Ada Admin"},
		},
		{
			name: "wrong aud", header: rs, wantErr: "audience",
			mutate: func(_ *fakeProvider, c map[string]any) { c["aud"] = "42" },
		},
		{
			name: "aud array without bot", header: rs, wantErr: "audience",
			mutate: func(_ *fakeProvider, c map[string]any) { c["aud"] = []string{"1", "2"} },
		},
		{
			name: "missing aud", header: rs, wantErr: "audience",
			mutate: func(_ *fakeProvider, c map[string]any) { delete(c, "aud") },
		},
		{
			name: "wrong iss", header: rs, wantErr: "issuer",
			mutate: func(_ *fakeProvider, c map[string]any) { c["iss"] = "https://evil.test" },
		},
		{
			name: "missing iss", header: rs, wantErr: "issuer",
			mutate: func(_ *fakeProvider, c map[string]any) { delete(c, "iss") },
		},
		{
			name: "expired", header: rs, wantErr: "expired",
			mutate: func(_ *fakeProvider, c map[string]any) { c["exp"] = testNow.Add(-time.Hour).Unix() },
		},
		{
			name: "missing exp", header: rs, wantErr: "expir",
			mutate: func(_ *fakeProvider, c map[string]any) { delete(c, "exp") },
		},
		{
			name: "iat in the future", header: rs, wantErr: "issued",
			mutate: func(_ *fakeProvider, c map[string]any) { c["iat"] = testNow.Add(time.Hour).Unix() },
		},
		{
			name: "alg none", header: map[string]any{"alg": "none", "kid": "k1"}, wantErr: "algorithm",
			sig: []byte{},
		},
		{
			name: "alg HS256", header: map[string]any{"alg": "HS256", "kid": "k1"}, wantErr: "algorithm",
			sig: []byte("anything"),
		},
		{
			name: "alg RS384", header: map[string]any{"alg": "RS384", "kid": "k1"}, wantErr: "algorithm",
		},
		{
			name: "missing alg", header: map[string]any{"kid": "k1"}, wantErr: "algorithm",
		},
		{
			name: "bad signature", header: rs, wantErr: "signature",
			sig: []byte("not a real signature"),
		},
		{
			name: "signed by another key", header: rs, wantErr: "signature", signer: other,
		},
		{
			name: "missing kid", header: map[string]any{"alg": "RS256"}, wantErr: "key",
		},
		{
			name: "unknown kid", header: map[string]any{"alg": "RS256", "kid": "nope"}, wantErr: "key",
		},
		{
			name: "nonce mismatch", header: rs, wantErr: "nonce",
			mutate: func(_ *fakeProvider, c map[string]any) { c["nonce"] = "OTHER" },
		},
		{
			name: "numeric sub alone is rejected", header: rs, wantErr: "user id",
			mutate: func(_ *fakeProvider, c map[string]any) { delete(c, "id"); c["sub"] = "777" },
		},
		{
			name: "numeric sub as number alone is rejected", header: rs, wantErr: "user id",
			mutate: func(_ *fakeProvider, c map[string]any) { delete(c, "id"); c["sub"] = 777 },
		},
		{
			name: "non-numeric id is not rescued by numeric sub", header: rs, wantErr: "user id",
			mutate: func(_ *fakeProvider, c map[string]any) { c["id"] = "abc"; c["sub"] = "777" },
		},
		{
			name: "numeric nonce", header: rs, wantErr: "nonce",
			mutate: func(_ *fakeProvider, c map[string]any) { c["nonce"] = 12345 },
		},
		{
			name: "empty nonce", header: rs, wantErr: "nonce",
			mutate: func(_ *fakeProvider, c map[string]any) { c["nonce"] = "" },
		},
		{
			name: "null nonce", header: rs, wantErr: "nonce",
			mutate: func(_ *fakeProvider, c map[string]any) { c["nonce"] = nil },
		},
		{
			name: "no id and non numeric sub", header: rs, wantErr: "user id",
			mutate: func(_ *fakeProvider, c map[string]any) { delete(c, "id"); c["sub"] = "not-a-number" },
		},
		{
			name: "no id and no sub", header: rs, wantErr: "user id",
			mutate: func(_ *fakeProvider, c map[string]any) { delete(c, "id"); delete(c, "sub") },
		},
		{
			name: "non-positive id", header: rs, wantErr: "user id",
			mutate: func(_ *fakeProvider, c map[string]any) { delete(c, "sub"); c["id"] = 0 },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p := newFakeProvider(t)
			p.setKeys(map[string]*rsa.PrivateKey{"k1": key})

			claims := p.claimsFor()
			if tt.mutate != nil {
				tt.mutate(p, claims)
			}

			signer := key
			if tt.signer != nil {
				signer = tt.signer
			}

			p.setIDToken(signJWT(t, signer, tt.header, claims, tt.sig))

			id, err := exchange(t, p, p.client(t))
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got identity %+v", tt.wantErr, id)
				}

				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error %q lacks %q", err, tt.wantErr)
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if id != tt.want {
				t.Errorf("identity = %+v, want %+v", id, tt.want)
			}
		})
	}
}

func TestVerifyMalformedTokens(t *testing.T) {
	t.Parallel()

	key := newKey(t)
	good := func(p *fakeProvider) string {
		return signJWT(t, key, map[string]any{"alg": "RS256", "kid": "k1"}, p.claimsFor(), nil)
	}

	tests := []struct {
		name  string
		token func(p *fakeProvider) string
	}{
		{"two parts", func(p *fakeProvider) string {
			parts := strings.Split(good(p), ".")

			return parts[0] + "." + parts[1]
		}},
		{"four parts", func(p *fakeProvider) string { return good(p) + ".x" }},
		{"header not base64", func(p *fakeProvider) string { return "!!!." + strings.SplitN(good(p), ".", 2)[1] }},
		{"header not json", func(_ *fakeProvider) string { return b64([]byte("nope")) + ".e30.AAAA" }},
		{"payload not json", func(_ *fakeProvider) string {
			return jsonB64(t, map[string]any{"alg": "RS256", "kid": "k1"}) + "." + b64([]byte("nope")) + ".AAAA"
		}},
		{"empty", func(_ *fakeProvider) string { return "" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p := newFakeProvider(t)
			p.setKeys(map[string]*rsa.PrivateKey{"k1": key})
			p.setIDToken(tt.token(p))

			if _, err := exchange(t, p, p.client(t)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestVerifyErrorsNeverContainToken(t *testing.T) {
	t.Parallel()

	key := newKey(t)
	p := newFakeProvider(t)
	p.setKeys(map[string]*rsa.PrivateKey{"k1": key})

	claims := p.claimsFor()
	claims["aud"] = "999"
	tok := signJWT(t, key, map[string]any{"alg": "RS256", "kid": "k1"}, claims, nil)
	p.setIDToken(tok)

	_, err := exchange(t, p, p.client(t))
	if err == nil {
		t.Fatal("expected error")
	}

	for _, secret := range []string{tok, strings.Split(tok, ".")[1], testSecret, testCode} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error leaks sensitive value: %v", err)
		}
	}
}

func TestCleanName(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("é", maxNameRunes+20)

	tests := map[string]string{
		"  Ada \x00Admin\n": "Ada Admin",
		"":                  "",
		long:                strings.Repeat("é", maxNameRunes),
	}
	for in, want := range tests {
		if got := cleanName(in); got != want {
			t.Errorf("cleanName(%q) = %q, want %q", in, got, want)
		}
	}
}
