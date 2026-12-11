package config

import (
	"strings"
	"testing"
)

// clearWebEnv blanks the variables of the HTTP and WEB sections, which Load
// and LoadHTTP treat as unset, so a test does not depend on the ambient
// environment.
func clearWebEnv(t *testing.T) {
	t.Helper()

	for _, name := range []string{"HTTP__LISTEN_ADDR", "WEB__ENABLED", "WEB__PUBLIC_URL", "WEB__OIDC__CLIENT_SECRET"} {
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
