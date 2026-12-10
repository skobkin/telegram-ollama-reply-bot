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
		// Retired or mistyped under our prefixes: reported.
		"LLM__FEATURES__CHAT__MODEL=gemma",
		"BOT__PROCESSING_TIMEOUT=30s",
		"SEARCH__BACKEND=chain",
		"IMAGE_GENERATION__TIMEOUT=60s",
		"LLM__BACKENDS__OPENAI_COMPAT__BASEURL=http://typo",
		"MCP__SERVERS__PROD__URL__EXTRA=x",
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
		"IMAGE_GENERATION__TIMEOUT",
		"LLM__BACKENDS__OPENAI_COMPAT__BASEURL",
		"LLM__FEATURES__CHAT__MODEL",
		"MCP__SERVERS__PROD__URL__EXTRA",
		"SEARCH__BACKEND",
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
