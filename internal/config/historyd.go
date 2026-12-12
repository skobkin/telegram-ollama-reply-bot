package config

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/knadh/koanf/v2"
)

// MinTokenLength is the minimum length, in bytes, of the historyd bearer
// token (HISTORYD__AUTH_TOKEN, and STATE__REMOTE__AUTH_TOKEN in the bot).
const MinTokenLength = 32

// HistorydConfig is the configuration of the historyd daemon. It is loaded by
// LoadHistoryd from HISTORYD__*, the STATE__* limits and LOG__* only; the
// daemon needs no Telegram or LLM settings.
type HistorydConfig struct {
	Historyd HistorydSection `koanf:"historyd"`
	State    StateLimits     `koanf:"state"`
	Log      LoggingConfig   `koanf:"log"`
}

// HistorydSection is the HISTORYD__* section.
type HistorydSection struct {
	// ListenAddr is the host:port to listen on; an empty host means all
	// interfaces. Required, there is no default bind.
	ListenAddr string `koanf:"listen_addr"`
	// AuthToken is the bearer token every request must present. Required;
	// see ValidateAuthToken.
	AuthToken string `koanf:"auth_token"`
}

// historydEnvSections are the top-level env prefixes LoadHistoryd reads.
var historydEnvSections = []string{"HISTORYD", "STATE", "LOG"}

// LoadHistoryd reads the daemon configuration from the environment, applies
// the daemon defaults and validates it. Errors name the environment variable
// and never contain the token.
func LoadHistoryd() (*HistorydConfig, error) {
	k := koanf.New(".")

	if err := applyHistorydDefaults(k); err != nil {
		return nil, fmt.Errorf("config: apply defaults: %w", err)
	}

	if err := loadEnv(k, isHistorydVar); err != nil {
		return nil, fmt.Errorf("config: load env: %w", err)
	}

	var cfg HistorydConfig
	if err := k.UnmarshalWithConf("", &cfg, unmarshalConf()); err != nil {
		return nil, fmt.Errorf("config: unmarshal: %w", err)
	}

	cfg.Historyd.ListenAddr = strings.TrimSpace(cfg.Historyd.ListenAddr)

	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}

	return &cfg, nil
}

// isHistorydVar reports whether a variable belongs to a section the daemon
// reads, matching the section name case-insensitively like the loader.
func isHistorydVar(key string) bool {
	section, _, _ := strings.Cut(key, "__")
	for _, s := range historydEnvSections {
		if strings.EqualFold(section, s) {
			return true
		}
	}

	return false
}

// applyHistorydDefaults seeds the daemon defaults. The daemon holds the state
// of every bot that uses it, so the total and history budgets are larger
// than the bot's; the other STATE__* defaults match the bot's applyDefaults.
func applyHistorydDefaults(k *koanf.Koanf) error {
	defaults := map[string]any{
		"state.max_bytes":             int64(512 << 20),
		"state.history_max_bytes":     int64(384 << 20),
		"state.history_streams_max":   1024,
		"state.image_cache_max_bytes": int64(64 << 20),
		"state.image_cache_ttl":       "24h",
		"log.level":                   "info",
	}
	for key, value := range defaults {
		if err := k.Set(key, value); err != nil {
			return fmt.Errorf("set %q: %w", key, err)
		}
	}

	return nil
}

func (c HistorydConfig) validate() error {
	if err := validateHistorydListenAddr(c.Historyd.ListenAddr); err != nil {
		return err
	}
	if err := ValidateAuthToken(c.Historyd.AuthToken); err != nil {
		return err
	}

	// memory.New substitutes its own, smaller defaults for a value that is
	// not positive; the daemon refuses it instead.
	for _, limit := range []struct {
		env   string
		value int64
	}{
		{"STATE__MAX_BYTES", c.State.MaxBytes},
		{"STATE__HISTORY_MAX_BYTES", c.State.HistoryMaxBytes},
		{"STATE__HISTORY_STREAMS_MAX", int64(c.State.HistoryStreamsMax)},
		{"STATE__IMAGE_CACHE_MAX_BYTES", c.State.ImageCacheMaxBytes},
		{"STATE__IMAGE_CACHE_TTL", int64(c.State.ImageCacheTTL)},
	} {
		if limit.value <= 0 {
			return fmt.Errorf("%s must be positive", limit.env)
		}
	}

	return nil
}

// validateHistorydListenAddr requires host:port with a numeric port in 1..65535; the
// host may be empty. The value is not echoed: it is not secret, but a token
// pasted into the wrong variable would be.
func validateHistorydListenAddr(addr string) error {
	if addr == "" {
		return errors.New("HISTORYD__LISTEN_ADDR is required (host:port; an empty host listens on all interfaces)")
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("HISTORYD__LISTEN_ADDR must be host:port (an empty host listens on all interfaces)")
	}
	// ParseUint takes no sign, so "+80" is refused like a named port.
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return errors.New("HISTORYD__LISTEN_ADDR must have a numeric port from 1 to 65535")
	}

	return nil
}

// ValidateAuthToken checks the historyd bearer token: at least
// MinTokenLength bytes, each visible ASCII (0x21-0x7E), so no spaces. The
// error names HISTORYD__AUTH_TOKEN and never contains the token.
func ValidateAuthToken(token string) error {
	return validateAuthToken("HISTORYD__AUTH_TOKEN", token)
}

// validateAuthToken is ValidateAuthToken for the variable the token was read
// from.
func validateAuthToken(envName, token string) error {
	if token == "" {
		return fmt.Errorf("%s is required", envName)
	}
	for i := range len(token) {
		if token[i] < 0x21 || token[i] > 0x7e {
			return fmt.Errorf("%s must contain only visible ASCII characters, without spaces", envName)
		}
	}
	if len(token) < MinTokenLength {
		return fmt.Errorf("%s must be at least %d characters long", envName, MinTokenLength)
	}

	return nil
}
