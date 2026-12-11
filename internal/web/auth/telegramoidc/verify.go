package telegramoidc

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	// clockLeeway tolerates clock skew between the bot and the issuer.
	clockLeeway = 60 * time.Second

	maxNameRunes = 128
)

// lenientString decodes a JSON string and silently becomes empty for any
// other type, so a mistyped optional claim cannot fail the whole token.
type lenientString string

func (s *lenientString) UnmarshalJSON(b []byte) error {
	var v string
	if json.Unmarshal(b, &v) == nil {
		*s = lenientString(v)
	}

	return nil
}

type jwtHeader struct {
	Alg lenientString `json:"alg"`
	Kid lenientString `json:"kid"`
}

type idClaims struct {
	Iss               lenientString   `json:"iss"`
	Aud               json.RawMessage `json:"aud"`
	ID                json.RawMessage `json:"id"`
	Exp               json.RawMessage `json:"exp"`
	Iat               json.RawMessage `json:"iat"`
	Nonce             json.RawMessage `json:"nonce"`
	Name              lenientString   `json:"name"`
	PreferredUsername lenientString   `json:"preferred_username"`
}

// verify checks a compact RS256 JWS ID token and extracts the identity. Error
// messages describe which check failed but never include token content.
func (c *Client) verify(ctx context.Context, token, wantNonce string) (Identity, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Identity{}, errors.New("telegram oidc: malformed ID token")
	}

	var header jwtHeader
	if err := decodeSegment(parts[0], &header); err != nil {
		return Identity{}, errors.New("telegram oidc: malformed ID token header")
	}

	// The algorithm is pinned; "none", HS* and every other value are refused
	// before any key lookup, so the header cannot pick the verification path.
	if header.Alg != "RS256" {
		return Identity{}, errors.New("telegram oidc: unsupported ID token algorithm")
	}

	if header.Kid == "" {
		return Identity{}, errors.New("telegram oidc: ID token header has no key id")
	}

	key, err := c.signingKey(ctx, string(header.Kid))
	if err != nil {
		return Identity{}, err
	}

	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return Identity{}, errors.New("telegram oidc: invalid ID token signature")
	}

	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig) != nil {
		return Identity{}, errors.New("telegram oidc: invalid ID token signature")
	}

	var claims idClaims
	if err := decodeSegment(parts[1], &claims); err != nil {
		return Identity{}, errors.New("telegram oidc: malformed ID token claims")
	}

	if err := c.checkClaims(claims, wantNonce); err != nil {
		return Identity{}, err
	}

	return identityFromClaims(claims)
}

func (c *Client) checkClaims(claims idClaims, wantNonce string) error {
	if string(claims.Iss) != c.cfg.Issuer {
		return errors.New("telegram oidc: ID token issuer mismatch")
	}

	if !audienceContains(claims.Aud, strconv.FormatInt(c.cfg.BotID, 10)) {
		return errors.New("telegram oidc: ID token audience mismatch")
	}

	now := c.cfg.Now()

	exp, ok := numericDate(claims.Exp)
	if !ok {
		return errors.New("telegram oidc: ID token has no expiry")
	}

	if !now.Before(exp.Add(clockLeeway)) {
		return errors.New("telegram oidc: ID token expired")
	}

	if len(claims.Iat) > 0 {
		iat, ok := numericDate(claims.Iat)
		if !ok {
			return errors.New("telegram oidc: ID token has an invalid issue time")
		}

		if iat.After(now.Add(clockLeeway)) {
			return errors.New("telegram oidc: ID token issued in the future")
		}
	}

	// Whether Telegram echoes the nonce is unverified (spec: "Verify with a
	// real token"); a token that carries one must match, one that does not is
	// accepted because PKCE and state already bind the flow to this browser.
	if claims.Nonce != nil {
		var got string
		if json.Unmarshal(claims.Nonce, &got) != nil || got == "" || got != wantNonce {
			return errors.New("telegram oidc: ID token nonce mismatch")
		}
	}

	return nil
}

// identityFromClaims takes the numeric Telegram user ID from the "id" claim
// only. There is deliberately no fallback to "sub": a numeric "sub" from some
// other namespace could collide with an admin's Telegram ID, so a token
// without a usable "id" fails closed.
//
// UNVERIFIED against a real Telegram token (spec: "Verify with a real
// token"): Telegram's documentation shows a numeric "id" claim from the
// profile scope and a different-looking "sub". If a real token carries the ID
// only in "sub", switching to it is a one-line change here.
func identityFromClaims(claims idClaims) (Identity, error) {
	userID, ok := parseUserID(claims.ID)
	if !ok {
		return Identity{}, errors.New("telegram oidc: ID token carries no numeric user id")
	}

	name := string(claims.Name)
	if name == "" {
		name = string(claims.PreferredUsername)
	}

	return Identity{UserID: userID, Name: cleanName(name)}, nil
}

// parseUserID accepts a JSON integer or a string holding a decimal integer.
func parseUserID(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 {
		return 0, false
	}

	text := string(raw)

	var s string
	if json.Unmarshal(raw, &s) == nil {
		text = s
	}

	id, err := strconv.ParseInt(text, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}

	return id, true
}

// audienceContains handles "aud" as a string or an array of strings.
func audienceContains(raw json.RawMessage, want string) bool {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return one == want
	}

	var many []string
	if json.Unmarshal(raw, &many) == nil {
		for _, a := range many {
			if a == want {
				return true
			}
		}
	}

	return false
}

// numericDate parses a NumericDate (seconds since the epoch, possibly
// fractional).
func numericDate(raw json.RawMessage) (time.Time, bool) {
	if len(raw) == 0 {
		return time.Time{}, false
	}

	var secs float64
	if json.Unmarshal(raw, &secs) != nil || secs <= 0 {
		return time.Time{}, false
	}

	whole := int64(secs)

	return time.Unix(whole, int64((secs-float64(whole))*1e9)), true
}

func decodeSegment(seg string, v any) error {
	raw, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		return err
	}

	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("decode segment: %w", err)
	}

	return nil
}

// cleanName drops control characters and bounds the length of a
// provider-supplied display name.
func cleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}

		return r
	}, name)

	name = strings.TrimSpace(name)
	if r := []rune(name); len(r) > maxNameRunes {
		name = string(r[:maxNameRunes])
	}

	return name
}
