package telegramoidc

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"time"

	"telegram-ollama-reply-bot/internal/support/safeerr"
)

// jwksTTL is how long a fetched key set is trusted before refetching.
const jwksTTL = time.Hour

var errJWKS = errors.New("telegram oidc: fetch signing keys failed")

// signingKey returns the issuer's RSA key for kid. A fresh cached set that
// lacks kid triggers exactly one refetch (key rotation); a stale set is
// refetched before lookup.
func (c *Client) signingKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	c.jwksMu.Lock()
	defer c.jwksMu.Unlock()

	if c.jwksKeys != nil && c.cfg.Now().Sub(c.jwksFetchedAt) < jwksTTL {
		if key, ok := c.jwksKeys[kid]; ok {
			return key, nil
		}
	}

	keys, err := c.fetchJWKS(ctx)
	if err != nil {
		return nil, err
	}

	c.jwksKeys = keys
	c.jwksFetchedAt = c.cfg.Now()

	key, ok := keys[kid]
	if !ok {
		return nil, errors.New("telegram oidc: no signing key matches the token's key id")
	}

	return key, nil
}

func (c *Client) fetchJWKS(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.JWKSURL, nil)
	if err != nil {
		return nil, safeerr.WrapTransport(errJWKS, err)
	}

	req.Header.Set("Accept", "application/json")

	body, status, err := c.do(req, true)
	if err != nil {
		return nil, safeerr.WrapTransport(errJWKS, err)
	}

	if status != http.StatusOK {
		return nil, fmt.Errorf("%w: status %d", errJWKS, status)
	}

	keys, err := parseJWKS(body)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errJWKS, err)
	}

	return keys, nil
}

// parseJWKS reads a JWK Set and returns its usable RSA signature keys by kid.
// Keys of other types, keys without a kid, encryption-only keys and malformed
// keys are skipped rather than failing the whole set.
func parseJWKS(raw []byte) (map[string]*rsa.PublicKey, error) {
	var set struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			Use string `json:"use"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}

	if err := json.Unmarshal(raw, &set); err != nil {
		return nil, errors.New("invalid JWKS document")
	}

	keys := make(map[string]*rsa.PublicKey, len(set.Keys))

	for _, k := range set.Keys {
		if k.Kty != "RSA" || k.Kid == "" || (k.Use != "" && k.Use != "sig") {
			continue
		}

		n, errN := base64.RawURLEncoding.DecodeString(k.N)
		e, errE := base64.RawURLEncoding.DecodeString(k.E)

		if errN != nil || errE != nil || len(n) == 0 {
			continue
		}

		exp := new(big.Int).SetBytes(e)
		if !exp.IsInt64() || exp.Int64() < 3 || exp.Int64() > 1<<31-1 {
			continue
		}

		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(exp.Int64())}
	}

	return keys, nil
}
