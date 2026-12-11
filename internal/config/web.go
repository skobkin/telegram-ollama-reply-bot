package config

import (
	"fmt"
	"net"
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
