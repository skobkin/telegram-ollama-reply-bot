package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"

	"telegram-ollama-reply-bot/internal/support/urlredact"
)

// HTTPConfig is the HTTP__* section: the bot's HTTP listener. It is off by
// default and, with the web UI off, serves only the health endpoint.
type HTTPConfig struct {
	// ListenAddr is the host:port the listener binds (":8080",
	// "0.0.0.0:8080", "[::]:8080"). Empty means no listener.
	ListenAddr string `koanf:"listen_addr"`
}

// WebConfig is the WEB__* section: the web admin UI. It needs the listener.
type WebConfig struct {
	Enabled bool `koanf:"enabled"`
	// PublicURL is the origin the admin's browser reaches the UI at. The UI
	// is served at the root of its own host name, so it has no path; a
	// trailing slash is stripped at load time so that paths can be appended.
	PublicURL string        `koanf:"public_url"`
	OIDC      WebOIDCConfig `koanf:"oidc"`
	// TrustedProxies lists the reverse proxies whose X-Forwarded-For header
	// the UI believes: IPv4/IPv6 addresses or CIDR ranges, a bare address
	// meaning that one host. Empty means no proxy is trusted and the
	// connecting peer is the client. Use TrustedProxyPrefixes for the parsed
	// form.
	TrustedProxies []string `koanf:"trusted_proxies"`
}

// WebOIDCConfig holds the sign-in client credentials.
type WebOIDCConfig struct {
	ClientSecret string `koanf:"client_secret"`
}

const envHTTPListenAddr = "HTTP__LISTEN_ADDR"

// validateListenAddr checks the host:port form of a listen address.
func validateListenAddr(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("http.listen_addr %q is not a host:port address, such as :8080 (env %s)", addr, envHTTPListenAddr)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("http.listen_addr %q has an invalid port (env %s)", addr, envHTTPListenAddr)
	}

	return nil
}

// Validate checks the listener address when set.
func (c HTTPConfig) Validate() error {
	if c.ListenAddr == "" {
		return nil
	}

	return validateListenAddr(c.ListenAddr)
}

// Validate checks the web UI settings. The settings are only checked when the
// UI is enabled: an operator who set some of them without WEB__ENABLED gets
// a booting bot instead of a refused one. The error texts never quote the
// client secret.
func (c WebConfig) Validate(httpCfg HTTPConfig) error {
	// The proxy list is checked whenever it is set, even with the UI off: a
	// mistyped entry would otherwise surface only on the day the UI is
	// turned on.
	if _, err := c.TrustedProxyPrefixes(); err != nil {
		return err
	}

	if !c.Enabled {
		return nil
	}

	if httpCfg.ListenAddr == "" {
		return fmt.Errorf("%s is required with WEB__ENABLED=true: the web UI needs the HTTP listener", envHTTPListenAddr)
	}

	if c.PublicURL == "" {
		return fmt.Errorf("web.public_url is required with WEB__ENABLED=true (env WEB__PUBLIC_URL), such as https://bot.example.com")
	}
	if err := validateWebPublicURL(c.PublicURL); err != nil {
		return err
	}

	if strings.TrimSpace(c.OIDC.ClientSecret) == "" {
		return fmt.Errorf("web.oidc.client_secret is required with WEB__ENABLED=true (env WEB__OIDC__CLIENT_SECRET)")
	}

	return nil
}

// TrustedProxyPrefixes parses TrustedProxies. A bare address becomes a
// single-host prefix, and IPv4-mapped IPv6 forms are unmapped so that they
// match the unmapped addresses the web package compares them with. Blank
// entries are ignored. Errors name the variable and the position of the bad
// entry among the non-empty ones, never its text: configuration errors reach
// plain stderr before the secret registry exists, and a mispasted credential
// must stay out of it.
func (c WebConfig) TrustedProxyPrefixes() ([]netip.Prefix, error) {
	var out []netip.Prefix

	n := 0

	for _, raw := range c.TrustedProxies {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}

		n++

		prefix, ok := parseTrustedProxy(entry)
		if !ok {
			return nil, fmt.Errorf(
				"web.trusted_proxies non-empty entry %d is not a valid IP address or CIDR range, "+
					"or it is a prefix of length 0 (env WEB__TRUSTED_PROXIES)", n,
			)
		}

		out = append(out, prefix)
	}

	return out, nil
}

// parseTrustedProxy reads one address or CIDR range. Zones are refused, and
// so are IPv4-mapped ranges shorter than ::ffff:0:0/96: they cannot be
// expressed as an IPv4 range. A range of length 0 (also ::ffff:0:0/96, which
// unmaps to 0.0.0.0/0) is refused: it would trust every address.
func parseTrustedProxy(entry string) (netip.Prefix, bool) {
	var prefix netip.Prefix

	if strings.Contains(entry, "/") {
		parsed, err := netip.ParsePrefix(entry)
		if err != nil {
			return netip.Prefix{}, false
		}
		prefix = parsed
	} else {
		addr, err := netip.ParseAddr(entry)
		if err != nil || addr.Zone() != "" {
			return netip.Prefix{}, false
		}
		prefix = netip.PrefixFrom(addr, addr.BitLen())
	}

	if addr := prefix.Addr(); addr.Is4In6() {
		if prefix.Bits() < 96 {
			return netip.Prefix{}, false
		}
		prefix = netip.PrefixFrom(addr.Unmap(), prefix.Bits()-96)
	}

	// Trusting every address would let any client choose its own key.
	if prefix.Bits() == 0 {
		return netip.Prefix{}, false
	}

	return prefix.Masked(), true
}

// validateWebPublicURL accepts an absolute https origin without a path, and,
// for local testing, plain http on localhost or 127.0.0.1. Errors quote the
// URL only in redacted form, like every endpoint URL.
func validateWebPublicURL(raw string) error {
	const name = "web.public_url (env WEB__PUBLIC_URL)"

	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.Hostname() == "" {
		return fmt.Errorf("%s %q is not an absolute url, such as https://bot.example.com", name, urlredact.RedactOne(raw))
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.ForceQuery || parsed.Opaque != "" {
		return fmt.Errorf("%s must be a bare origin without credentials, query or fragment", name)
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return fmt.Errorf("%s must have no path: the web UI is served at the root of its own host name", name)
	}

	switch strings.ToLower(parsed.Scheme) {
	case "https":
		return nil
	case "http":
		if host := strings.ToLower(parsed.Hostname()); host == "localhost" || host == "127.0.0.1" {
			return nil
		}

		return fmt.Errorf("%s must use https (plain http is accepted only for localhost and 127.0.0.1)", name)
	default:
		return fmt.Errorf("%s must use https (plain http is accepted only for localhost and 127.0.0.1)", name)
	}
}

// LoadHTTP reads only the HTTP__* section of the environment. The health
// check runs in a container whose environment is the bot's, but it must not
// depend on the rest of the configuration being valid. Names match
// case-insensitively and the last non-blank value wins, like Load.
func LoadHTTP() (HTTPConfig, error) {
	var cfg HTTPConfig

	for _, entry := range os.Environ() {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || !strings.EqualFold(name, envHTTPListenAddr) || strings.TrimSpace(value) == "" {
			continue
		}
		cfg.ListenAddr = strings.TrimSpace(value)
	}

	if err := cfg.Validate(); err != nil {
		return HTTPConfig{}, fmt.Errorf("config: %w", err)
	}

	return cfg, nil
}
