package config

import (
	"slices"
	"strings"
	"testing"
)

func TestUnreadEnvVarsNamesOnlyWhatTheConfigDoesNotRead(t *testing.T) {
	environ := []string{
		// Read by the config: never reported.
		"LLM__BACKENDS__OPENAI_COMPAT__BASE_URL=http://llm:8080/v1",
		"BOT__ADMIN_IDS=1,2",
		"bot__dm_admins_only=true", // names are case-insensitive, like the loader
		"MCP__SERVERS__prod__URL=https://mcp.example.com",
		"MCP__SERVERS__PROD__ALLOWED_TOOLS=a,b",
		"MCP__SERVERS__PROD__HEADERS__X__API__KEY=secret-header",
		"LLM__IMAGE_RECOGNITION__MINIMAX_VLM__API_KEY=secret-key",
		"IMAGE_GENERATION__BACKEND=openai_compat",
		"HTTP__LISTEN_ADDR=:8080",
		"WEB__ENABLED=true",
		"WEB__PUBLIC_URL=https://bot.example.com",
		"WEB__OIDC__CLIENT_SECRET=secret-oidc",
		"WEB__TRUSTED_PROXIES=10.0.0.0/8",
		// Retired or mistyped under our prefixes: reported.
		"LLM__FEATURES__CHAT__MODEL=gemma",
		"BOT__PROCESSING_TIMEOUT=30s",
		"SEARCH__BACKEND=chain",
		"IMAGE_GENERATION__TIMEOUT=60s",
		"LLM__BACKENDS__OPENAI_COMPAT__BASEURL=http://typo",
		"MCP__SERVERS__PROD__URL__EXTRA=x",
		"HTTP__LISTEN=:8080",
		"WEB__PUBLIC_ORIGIN=https://x",
		// Blank counts as unset, like the loader: not reported.
		"CONTENT__FETCH__TIMEOUT=",
		"CONTENT__FETCH__USER_AGENT=   ",
		// Exempt: the history daemon reads it (#231).
		"LOG__LEVEL=debug",
		// Not ours: ignored.
		"PATH=/usr/bin",
		"FOO__BAR=x",
		"LOG=debug",
		"BOT=x",
	}

	got := UnreadEnvVars(environ)
	want := []string{
		"BOT__PROCESSING_TIMEOUT",
		"HTTP__LISTEN",
		"IMAGE_GENERATION__TIMEOUT",
		"LLM__BACKENDS__OPENAI_COMPAT__BASEURL",
		"LLM__FEATURES__CHAT__MODEL",
		"MCP__SERVERS__PROD__URL__EXTRA",
		"SEARCH__BACKEND",
		"WEB__PUBLIC_ORIGIN",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("unread = %v, want %v", got, want)
	}
	for _, name := range got {
		if strings.Contains(name, "=") || strings.Contains(name, "secret") {
			t.Fatalf("only names may be reported, got %q", name)
		}
	}
}

func TestUnreadEnvVarsIsEmptyForAReadEnvironment(t *testing.T) {
	if got := UnreadEnvVars([]string{"BOT__TELEGRAM__TOKEN=1:x", "STATE__IMAGE_CACHE_TTL=1h"}); len(got) != 0 {
		t.Fatalf("unread = %v, want none", got)
	}
}

// The remote history backend's variables are read through the squashed state
// limits and the backend fields; the daemon's own variables, which a shared
// env file may hold, are not under a bot prefix.
func TestUnreadEnvVarsReadsTheHistoryBackendVariables(t *testing.T) {
	environ := []string{
		"STATE__BACKEND=remote",
		"STATE__REMOTE__URL=http://historyd:8091",
		"STATE__REMOTE__AUTH_TOKEN=x",
		"STATE__REMOTE__TIMEOUT=5s",
		"STATE__MAX_BYTES=1",
		"STATE__HISTORY_STREAMS_MAX=1",
		"HISTORYD__LISTEN_ADDR=:8091",
		"HISTORYD__AUTH_TOKEN=x",
		"LOG__LEVEL=info",
	}
	if got := UnreadEnvVars(environ); len(got) != 0 {
		t.Fatalf("unread = %v, want none", got)
	}
	if got := UnreadEnvVars([]string{"STATE__REMOTE__TIMEOUTS=5s"}); !slices.Equal(got, []string{"STATE__REMOTE__TIMEOUTS"}) {
		t.Fatalf("unread = %v, want the typo reported", got)
	}
}
