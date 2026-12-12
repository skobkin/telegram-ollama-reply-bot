package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// History backend values (STATE__BACKEND).
const (
	StateBackendMemory = "memory"
	StateBackendRemote = "remote"
)

// StateLimits are the STATE__* size and lifetime limits of the in-memory
// store. The bot applies them with the memory backend, the historyd daemon
// always.
type StateLimits struct {
	MaxBytes           int64         `koanf:"max_bytes"`
	HistoryMaxBytes    int64         `koanf:"history_max_bytes"`
	HistoryStreamsMax  int           `koanf:"history_streams_max"`
	ImageCacheMaxBytes int64         `koanf:"image_cache_max_bytes"`
	ImageCacheTTL      time.Duration `koanf:"image_cache_ttl"`
}

// StateConfig is the bot's STATE__* section: where conversation history and
// the image description cache live.
type StateConfig struct {
	StateLimits `koanf:",squash"`

	// Backend is StateBackendMemory or StateBackendRemote after Load.
	Backend string            `koanf:"backend"`
	Remote  StateRemoteConfig `koanf:"remote"`
	// IgnoredLimitVars lists the STATE__ limit variables set while the
	// backend is remote; they apply in the daemon, not here.
	IgnoredLimitVars []string `koanf:"-"`
}

// StateRemoteConfig is the STATE__REMOTE__* section: the connection to the
// historyd daemon.
type StateRemoteConfig struct {
	// URL is the daemon base URL, optionally with a path prefix.
	URL string `koanf:"url"`
	// AuthToken is the bearer token, equal to the daemon's
	// HISTORYD__AUTH_TOKEN.
	AuthToken string `koanf:"auth_token"`
	// Timeout bounds one RPC.
	Timeout time.Duration `koanf:"timeout"`
}

// stateLimitVars are the variables of StateLimits.
var stateLimitVars = []string{
	"STATE__MAX_BYTES",
	"STATE__HISTORY_MAX_BYTES",
	"STATE__HISTORY_STREAMS_MAX",
	"STATE__IMAGE_CACHE_MAX_BYTES",
	"STATE__IMAGE_CACHE_TTL",
}

// resolveState normalizes and validates the STATE__* backend selection. The
// remote settings, and the history limits the daemon depends on, are checked
// only with the remote backend. Errors name the environment variable and
// never echo a value: any of them may hold a mispasted credential.
func (c *Config) resolveState() error {
	state := &c.State

	state.Backend = strings.ToLower(strings.TrimSpace(state.Backend))
	switch state.Backend {
	case StateBackendMemory:
		return nil
	case StateBackendRemote:
	default:
		return fmt.Errorf("STATE__BACKEND must be %s or %s", StateBackendMemory, StateBackendRemote)
	}

	baseURL, err := normalizeRemoteURL(state.Remote.URL)
	if err != nil {
		return err
	}
	state.Remote.URL = baseURL

	if err := validateAuthToken("STATE__REMOTE__AUTH_TOKEN", state.Remote.AuthToken); err != nil {
		return err
	}
	if state.Remote.Timeout <= 0 {
		return errors.New("STATE__REMOTE__TIMEOUT must be positive")
	}

	state.IgnoredLimitVars = setStateLimitVars()

	return nil
}

// normalizeRemoteURL validates the daemon base URL and returns it without
// surrounding space and trailing slashes.
func normalizeRemoteURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("STATE__REMOTE__URL is required with STATE__BACKEND=remote")
	}

	// The parse error is dropped: it quotes the URL.
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("STATE__REMOTE__URL is not a valid URL")
	}
	// The bearer header would silently replace basic auth.
	if parsed.User != nil {
		return "", errors.New("STATE__REMOTE__URL must not carry userinfo: credentials belong in STATE__REMOTE__AUTH_TOKEN")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", errors.New("STATE__REMOTE__URL must use http or https")
	}
	if parsed.Hostname() == "" {
		return "", errors.New("STATE__REMOTE__URL must name a host")
	}
	if !validURLPort(parsed) {
		return "", errors.New("STATE__REMOTE__URL must have a port from 1 to 65535, or none")
	}
	// The raw string is checked: parsing loses an empty fragment.
	if strings.ContainsAny(raw, "?#") {
		return "", errors.New("STATE__REMOTE__URL must not carry a query or a fragment")
	}

	return strings.TrimRight(raw, "/"), nil
}

// validURLPort reports whether the URL has no port or one that can be dialled:
// url.Parse also accepts an empty port and any number of digits.
func validURLPort(u *url.URL) bool {
	port := u.Port()
	if port == "" {
		return !strings.HasSuffix(u.Host, ":")
	}
	n, err := strconv.ParseUint(port, 10, 16)

	return err == nil && n > 0
}

// setStateLimitVars returns the limit variables present in the environment,
// matched like the loader matches them: any letter case, blank is unset.
func setStateLimitVars() []string {
	present := make(map[string]bool)
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if strings.TrimSpace(value) != "" {
			present[strings.ToUpper(name)] = true
		}
	}

	var set []string
	for _, name := range stateLimitVars {
		if present[name] {
			set = append(set, name)
		}
	}

	return set
}
