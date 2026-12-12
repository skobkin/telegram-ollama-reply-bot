package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	validRemoteURL   = "http://historyd.internal:8080"
	validRemoteToken = "remote-token-0123456789abcdefghijklmnop"
)

// setRemoteEnv sets a valid remote-backend environment and then the
// overrides; an empty override value unsets the variable for the loader.
func setRemoteEnv(t *testing.T, overrides map[string]string) {
	t.Helper()
	t.Setenv("STATE__BACKEND", "remote")
	t.Setenv("STATE__REMOTE__URL", validRemoteURL)
	t.Setenv("STATE__REMOTE__AUTH_TOKEN", validRemoteToken)
	for k, v := range overrides {
		t.Setenv(k, v)
	}
}

func TestLoadStateBackendDefaults(t *testing.T) {
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.State.Backend != StateBackendMemory {
		t.Errorf("Backend = %q, want %q", cfg.State.Backend, StateBackendMemory)
	}
	if cfg.State.Remote.Timeout != 5*time.Second {
		t.Errorf("Remote.Timeout = %s, want 5s", cfg.State.Remote.Timeout)
	}
	want := StateLimits{
		MaxBytes:           256 << 20,
		HistoryMaxBytes:    160 << 20,
		HistoryStreamsMax:  1024,
		ImageCacheMaxBytes: 64 << 20,
		ImageCacheTTL:      24 * time.Hour,
	}
	if cfg.State.StateLimits != want {
		t.Errorf("StateLimits = %+v, want %+v", cfg.State.StateLimits, want)
	}
}

func TestLoadStateRemoteBackend(t *testing.T) {
	setRemoteEnv(t, map[string]string{
		"STATE__BACKEND":         " Remote ",
		"STATE__REMOTE__TIMEOUT": "750ms",
	})

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.State.Backend != StateBackendRemote {
		t.Errorf("Backend = %q, want %q", cfg.State.Backend, StateBackendRemote)
	}
	if cfg.State.Remote.URL != validRemoteURL {
		t.Errorf("Remote.URL = %q, want %q", cfg.State.Remote.URL, validRemoteURL)
	}
	if cfg.State.Remote.AuthToken != validRemoteToken {
		t.Error("Remote.AuthToken was not loaded verbatim")
	}
	if cfg.State.Remote.Timeout != 750*time.Millisecond {
		t.Errorf("Remote.Timeout = %s, want 750ms", cfg.State.Remote.Timeout)
	}
}

func TestLoadStateRemoteURLForms(t *testing.T) {
	for _, tc := range []struct {
		name string
		url  string
		want string
	}{
		{"https", "https://historyd.internal", "https://historyd.internal"},
		{"upper-case scheme", "HTTP://historyd:8080", "HTTP://historyd:8080"},
		{"surrounding space", "  http://historyd:8080 ", "http://historyd:8080"},
		{"trailing slash", "http://historyd:8080/", "http://historyd:8080"},
		{"path prefix", "https://gw.internal/historyd", "https://gw.internal/historyd"},
		{"path prefix with slash", "https://gw.internal/historyd/", "https://gw.internal/historyd"},
		{"IPv6 host", "http://[::1]:8080", "http://[::1]:8080"},
		{"at sign in path", "http://historyd/a@b", "http://historyd/a@b"},
		{"lowest port", "http://historyd:1", "http://historyd:1"},
		{"highest port", "http://historyd:65535", "http://historyd:65535"},
		{"IPv6 without port", "http://[::1]", "http://[::1]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setRemoteEnv(t, map[string]string{"STATE__REMOTE__URL": tc.url})

			cfg, err := Load()
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if cfg.State.Remote.URL != tc.want {
				t.Errorf("Remote.URL = %q, want %q", cfg.State.Remote.URL, tc.want)
			}
		})
	}
}

func TestLoadStateRejects(t *testing.T) {
	const (
		urlVar     = "STATE__REMOTE__URL"
		tokenVar   = "STATE__REMOTE__AUTH_TOKEN" //nolint:gosec // variable name, not a credential
		timeoutVar = "STATE__REMOTE__TIMEOUT"
	)

	for _, tc := range []struct {
		name    string
		env     map[string]string
		wantVar string
	}{
		{"unknown backend", map[string]string{"STATE__BACKEND": "redis"}, "STATE__BACKEND"},
		{"missing URL", map[string]string{urlVar: ""}, urlVar},
		{"ftp scheme", map[string]string{urlVar: "ftp://SECRETHOST"}, urlVar},
		{"no scheme", map[string]string{urlVar: "SECRETHOST:8080"}, urlVar},
		{"empty host", map[string]string{urlVar: "http://"}, urlVar},
		{"port without host", map[string]string{urlVar: "http://:8080"}, urlVar},
		{"opaque form", map[string]string{urlVar: "http:SECRETHOST"}, urlVar},
		{"single slash", map[string]string{urlVar: "http:/SECRETHOST"}, urlVar},
		{"port 0", map[string]string{urlVar: "http://SECRETHOST:0"}, urlVar},
		{"port over range", map[string]string{urlVar: "http://SECRETHOST:99999"}, urlVar},
		{"empty port", map[string]string{urlVar: "http://SECRETHOST:"}, urlVar},
		{"empty IPv6 port", map[string]string{urlVar: "http://[::1]:/SECRETPATH"}, urlVar},
		{"unparseable", map[string]string{urlVar: "http://SECRETHOST/%zz"}, urlVar},
		{"userinfo", map[string]string{urlVar: "http://ops:SECRETPASS@SECRETHOST"}, urlVar}, //nolint:gosec // fake fixture, not a credential
		{"username only", map[string]string{urlVar: "http://SECRETUSER@SECRETHOST"}, urlVar},
		{"query", map[string]string{urlVar: "http://SECRETHOST?a=1"}, urlVar},
		{"empty query", map[string]string{urlVar: "http://SECRETHOST/?"}, urlVar},
		{"fragment", map[string]string{urlVar: "http://SECRETHOST/#a"}, urlVar},
		{"empty fragment", map[string]string{urlVar: "http://SECRETHOST/#"}, urlVar},
		{"missing token", map[string]string{tokenVar: ""}, tokenVar},
		{"short token", map[string]string{tokenVar: "SECRETSHORT"}, tokenVar},
		{"token with space", map[string]string{tokenVar: strings.Repeat("S", 20) + " " + strings.Repeat("T", 20)}, tokenVar},
		{"zero timeout", map[string]string{timeoutVar: "0s"}, timeoutVar},
		{"negative timeout", map[string]string{timeoutVar: "-1s"}, timeoutVar},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setRemoteEnv(t, tc.env)

			cfg, err := Load()
			if err == nil {
				t.Fatalf("load succeeded: %+v", cfg.State)
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.wantVar) {
				t.Errorf("error %q does not name %s", msg, tc.wantVar)
			}
			// The history limits have documented LLM__ names that win over
			// the BOT__ ones, so the error names both.
			if name, ok := strings.CutPrefix(tc.wantVar, "BOT__"); ok && !strings.Contains(msg, "LLM__"+name) {
				t.Errorf("error %q does not name LLM__%s", msg, name)
			}
			if tc.wantVar == urlVar && strings.Contains(msg, "SECRET") {
				t.Errorf("error %q echoes the URL", msg)
			}
			if token := tc.env[tokenVar]; token != "" && strings.Contains(msg, token) {
				t.Errorf("error %q echoes the token", msg)
			}
			if strings.Contains(msg, validRemoteToken) {
				t.Errorf("error %q echoes the token", msg)
			}
		})
	}
}

// TestLoadStateMemoryBackendSkipsRemoteChecks: with the memory backend the
// remote settings are not validated.
func TestLoadStateMemoryBackendSkipsRemoteChecks(t *testing.T) {
	t.Setenv("STATE__REMOTE__URL", "ftp://ops:pw@nowhere?q#f")
	t.Setenv("STATE__REMOTE__AUTH_TOKEN", "short")
	t.Setenv("STATE__REMOTE__TIMEOUT", "0s")

	if _, err := Load(); err != nil {
		t.Fatalf("load: %v", err)
	}
}

func TestLoadStateIgnoredLimitVars(t *testing.T) {
	t.Run("remote, none set", func(t *testing.T) {
		setRemoteEnv(t, nil)

		cfg, err := Load()
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if len(cfg.State.IgnoredLimitVars) != 0 {
			t.Errorf("IgnoredLimitVars = %v, want none", cfg.State.IgnoredLimitVars)
		}
	})

	t.Run("remote, one set", func(t *testing.T) {
		setRemoteEnv(t, map[string]string{"STATE__MAX_BYTES": "1000000"})

		cfg, err := Load()
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if want := []string{"STATE__MAX_BYTES"}; !slices.Equal(cfg.State.IgnoredLimitVars, want) {
			t.Errorf("IgnoredLimitVars = %v, want %v", cfg.State.IgnoredLimitVars, want)
		}
	})

	// Names are matched like the loader matches them: any case, blank unset.
	t.Run("remote, all set", func(t *testing.T) {
		setRemoteEnv(t, map[string]string{
			"STATE__IMAGE_CACHE_TTL":       "1h",
			"STATE__IMAGE_CACHE_MAX_BYTES": "4096",
			"state__history_streams_max":   "7",
			"STATE__HISTORY_MAX_BYTES":     "800000",
			"STATE__MAX_BYTES":             "  ",
		})

		cfg, err := Load()
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		want := []string{
			"STATE__HISTORY_MAX_BYTES",
			"STATE__HISTORY_STREAMS_MAX",
			"STATE__IMAGE_CACHE_MAX_BYTES",
			"STATE__IMAGE_CACHE_TTL",
		}
		if !slices.Equal(cfg.State.IgnoredLimitVars, want) {
			t.Errorf("IgnoredLimitVars = %v, want %v", cfg.State.IgnoredLimitVars, want)
		}
	})

	t.Run("memory", func(t *testing.T) {
		t.Setenv("STATE__MAX_BYTES", "1000000")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if len(cfg.State.IgnoredLimitVars) != 0 {
			t.Errorf("IgnoredLimitVars = %v, want none", cfg.State.IgnoredLimitVars)
		}
	})
}
