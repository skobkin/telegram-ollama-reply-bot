package config

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
)

// clearWebEnv blanks the variables of the HTTP and WEB sections, which Load
// and LoadHTTP treat as unset, so a test does not depend on the ambient
// environment.
func clearWebEnv(t *testing.T) {
	t.Helper()

	for _, name := range []string{"HTTP__LISTEN_ADDR", "WEB__ENABLED", "WEB__PUBLIC_URL", "WEB__OIDC__CLIENT_SECRET", "WEB__TRUSTED_PROXIES"} {
		t.Setenv(name, "")
	}
}

func TestLoadWebDefaultsAreOff(t *testing.T) {
	clearWebEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.HTTP.ListenAddr != "" || cfg.Web.Enabled || cfg.Web.PublicURL != "" || cfg.Web.OIDC.ClientSecret != "" {
		t.Fatalf("expected no listener and no web UI by default, got %+v %+v", cfg.HTTP, cfg.Web)
	}
}

func TestLoadReadsHTTPAndWebSections(t *testing.T) {
	clearWebEnv(t)
	t.Setenv("HTTP__LISTEN_ADDR", "  :8080 ")
	t.Setenv("WEB__ENABLED", "true")
	t.Setenv("WEB__PUBLIC_URL", " https://bot.example.com/ ")
	t.Setenv("WEB__OIDC__CLIENT_SECRET", "s3cret")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.HTTP.ListenAddr != ":8080" {
		t.Errorf("listen addr = %q, want trimmed :8080", cfg.HTTP.ListenAddr)
	}
	if !cfg.Web.Enabled || cfg.Web.PublicURL != "https://bot.example.com" || cfg.Web.OIDC.ClientSecret != "s3cret" {
		t.Errorf("unexpected web config: %+v", cfg.Web)
	}
}

func TestLoadStripsTheTrailingSlashOfThePublicURL(t *testing.T) {
	clearWebEnv(t)
	t.Setenv("WEB__PUBLIC_URL", "https://bot.example.com/")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Web.PublicURL != "https://bot.example.com" {
		t.Fatalf("public url = %q, want the trailing slash stripped", cfg.Web.PublicURL)
	}
}

func TestLoadValidatesWebSettings(t *testing.T) {
	valid := map[string]string{
		"HTTP__LISTEN_ADDR":        ":8080",
		"WEB__ENABLED":             "true",
		"WEB__PUBLIC_URL":          "https://bot.example.com",
		"WEB__OIDC__CLIENT_SECRET": "s3cret",
	}

	cases := []struct {
		name    string
		mutate  func(env map[string]string)
		wantErr string // empty: must load
	}{
		{name: "valid", mutate: func(map[string]string) {}},
		{name: "trailing slash accepted", mutate: func(e map[string]string) { e["WEB__PUBLIC_URL"] = "https://bot.example.com/" }},
		{name: "https with port accepted", mutate: func(e map[string]string) { e["WEB__PUBLIC_URL"] = "https://bot.example.com:8443" }},
		{name: "http localhost accepted", mutate: func(e map[string]string) { e["WEB__PUBLIC_URL"] = "http://localhost:8080" }},
		{name: "http 127.0.0.1 accepted", mutate: func(e map[string]string) { e["WEB__PUBLIC_URL"] = "http://127.0.0.1:8080" }},
		{name: "no listen addr", mutate: func(e map[string]string) { delete(e, "HTTP__LISTEN_ADDR") }, wantErr: "HTTP__LISTEN_ADDR"},
		{name: "no public url", mutate: func(e map[string]string) { delete(e, "WEB__PUBLIC_URL") }, wantErr: "WEB__PUBLIC_URL"},
		{name: "no client secret", mutate: func(e map[string]string) { delete(e, "WEB__OIDC__CLIENT_SECRET") }, wantErr: "WEB__OIDC__CLIENT_SECRET"},
		{name: "http public host", mutate: func(e map[string]string) { e["WEB__PUBLIC_URL"] = "http://bot.example.com" }, wantErr: "WEB__PUBLIC_URL"},
		{name: "other scheme", mutate: func(e map[string]string) { e["WEB__PUBLIC_URL"] = "ftp://bot.example.com" }, wantErr: "WEB__PUBLIC_URL"},
		{name: "relative", mutate: func(e map[string]string) { e["WEB__PUBLIC_URL"] = "bot.example.com" }, wantErr: "WEB__PUBLIC_URL"},
		{name: "sub-path", mutate: func(e map[string]string) { e["WEB__PUBLIC_URL"] = "https://bot.example.com/admin" }, wantErr: "WEB__PUBLIC_URL"},
		{name: "query", mutate: func(e map[string]string) { e["WEB__PUBLIC_URL"] = "https://bot.example.com/?x=1" }, wantErr: "WEB__PUBLIC_URL"},
		{name: "userinfo", mutate: func(e map[string]string) { e["WEB__PUBLIC_URL"] = "https://u:p@bot.example.com" }, wantErr: "WEB__PUBLIC_URL"},
		{name: "port zero", mutate: func(e map[string]string) { e["HTTP__LISTEN_ADDR"] = ":0" }, wantErr: "HTTP__LISTEN_ADDR"},
		{name: "port too large", mutate: func(e map[string]string) { e["HTTP__LISTEN_ADDR"] = ":65536" }, wantErr: "HTTP__LISTEN_ADDR"},
		{name: "malformed listen addr", mutate: func(e map[string]string) { e["HTTP__LISTEN_ADDR"] = "8080" }, wantErr: "HTTP__LISTEN_ADDR"},
		{
			name: "web off needs nothing",
			mutate: func(e map[string]string) {
				e["WEB__ENABLED"] = "false"
				delete(e, "HTTP__LISTEN_ADDR")
				delete(e, "WEB__PUBLIC_URL")
				delete(e, "WEB__OIDC__CLIENT_SECRET")
			},
		},
		{
			name: "listener alone",
			mutate: func(e map[string]string) {
				delete(e, "WEB__ENABLED")
				delete(e, "WEB__PUBLIC_URL")
				delete(e, "WEB__OIDC__CLIENT_SECRET")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearWebEnv(t)
			env := map[string]string{}
			for k, v := range valid {
				env[k] = v
			}
			tc.mutate(env)
			for k, v := range env {
				t.Setenv(k, v)
			}

			_, err := Load()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected load to pass, got %v", err)
				}

				return
			}
			if err == nil {
				t.Fatal("expected load to fail")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not name %s", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Fatalf("error leaks the client secret: %q", err)
			}
		})
	}
}

func TestLoadHTTPReadsOnlyTheHTTPSection(t *testing.T) {
	// A broken value elsewhere must not matter to the health check.
	t.Setenv("SYSTEMONE__MAX_RESPONSE_BYTES", "0")
	t.Setenv("http__listen_addr", " 0.0.0.0:9090 ")

	got, err := LoadHTTP()
	if err != nil {
		t.Fatalf("LoadHTTP: %v", err)
	}
	if got.ListenAddr != "0.0.0.0:9090" {
		t.Fatalf("listen addr = %q", got.ListenAddr)
	}
}

func TestLoadHTTPUnset(t *testing.T) {
	clearWebEnv(t)
	got, err := LoadHTTP()
	if err != nil {
		t.Fatalf("LoadHTTP: %v", err)
	}
	if got.ListenAddr != "" {
		t.Fatalf("listen addr = %q, want empty", got.ListenAddr)
	}
}

// Validate checks the client secret trimmed, so it must be used trimmed: a
// secret with stray whitespace around it is what BotFather issued without it.
func TestLoadTrimsTheClientSecret(t *testing.T) {
	clearWebEnv(t)
	t.Setenv("WEB__OIDC__CLIENT_SECRET", "  s3cret\t")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Web.OIDC.ClientSecret != "s3cret" {
		t.Fatalf("client secret = %q, want it trimmed", cfg.Web.OIDC.ClientSecret)
	}
}

func TestLoadWebTrustedProxies(t *testing.T) {
	cases := []struct {
		name string
		env  string
		want []string
	}{
		{name: "unset", env: "", want: nil},
		{name: "blank", env: "   ", want: nil},
		{
			name: "addresses and ranges",
			env:  "10.0.0.1, 172.16.0.0/12 ,::1,fd00::/8",
			want: []string{"10.0.0.1/32", "172.16.0.0/12", "::1/128", "fd00::/8"},
		},
		{name: "trailing comma and empty entries", env: "10.0.0.1,, ,192.168.0.0/16,", want: []string{"10.0.0.1/32", "192.168.0.0/16"}},
		{name: "host bits are masked", env: "10.1.2.3/8", want: []string{"10.0.0.0/8"}},
		{name: "mapped address is unmapped", env: "::ffff:10.0.0.1", want: []string{"10.0.0.1/32"}},
		{name: "mapped range is unmapped", env: "::ffff:10.0.0.0/104", want: []string{"10.0.0.0/8"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearWebEnv(t)
			t.Setenv("WEB__TRUSTED_PROXIES", tc.env)

			cfg, err := Load()
			if err != nil {
				t.Fatalf("load: %v", err)
			}

			prefixes, err := cfg.Web.TrustedProxyPrefixes()
			if err != nil {
				t.Fatalf("parse: %v", err)
			}

			var got []string
			for _, p := range prefixes {
				got = append(got, p.String())
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("trusted proxies = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLoadRejectsInvalidWebTrustedProxies(t *testing.T) {
	cases := map[string]string{
		"not an address":      "10.0.0.1,proxy.internal",
		"bad prefix length":   "10.0.0.0/33",
		"credential mispaste": "hunter2-secret-token",
		"zone":                "fe80::1%eth0",
		"mapped wide prefix":  "::ffff:0:0/80",
		"empty prefix part":   "/8",
		"ipv4 everything":     "10.0.0.1,0.0.0.0/0",
		"ipv6 everything":     "::/0",
		"mapped everything":   "::ffff:0:0/96",
	}

	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			clearWebEnv(t)
			t.Setenv("WEB__TRUSTED_PROXIES", value)

			// The web UI is off: the list is still checked when set.
			_, err := Load()
			if err == nil {
				t.Fatal("expected load to fail")
			}
			if !strings.Contains(err.Error(), "WEB__TRUSTED_PROXIES") {
				t.Fatalf("error %q does not name WEB__TRUSTED_PROXIES", err)
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("error echoes the bad entry: %q", err)
			}
		})
	}
}

func TestTrustedProxyPrefixesErrorCountsNonEmptyEntries(t *testing.T) {
	_, err := WebConfig{TrustedProxies: []string{"10.0.0.1", "", "bad"}}.TrustedProxyPrefixes()
	if err == nil || !strings.Contains(err.Error(), "non-empty entry 2") {
		t.Fatalf("error = %v, want it to name non-empty entry 2", err)
	}
}

func TestTrustedProxyPrefixesIgnoresBlankEntries(t *testing.T) {
	got, err := WebConfig{TrustedProxies: []string{"", " 10.0.0.1 ", "  "}}.TrustedProxyPrefixes()
	if err != nil {
		t.Fatal(err)
	}
	if want := []netip.Prefix{netip.MustParsePrefix("10.0.0.1/32")}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
