package app

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// One warning names every unread variable, never a value; a clean
// environment stays silent.
func TestWarnAboutUnreadEnvLogsNamesOnce(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))

	warnAboutUnreadEnv([]string{"BOT__TELEGRAM__TOKEN=1:x"}, logger)
	if logs.Len() != 0 {
		t.Fatalf("no warning expected, got %q", logs.String())
	}

	warnAboutUnreadEnv([]string{
		"LLM__FEATURES__CHAT__MODEL=secret-model-name",
		"SEARCH__BACKEND=brave",
		"BOT__TELEGRAM__TOKEN=1:x",
	}, logger)
	out := logs.String()
	if strings.Count(out, "level=WARN") != 1 || strings.Count(out, "\n") != 1 {
		t.Fatalf("one warning line expected, got %q", out)
	}
	if !strings.Contains(out, "LLM__FEATURES__CHAT__MODEL") || !strings.Contains(out, "SEARCH__BACKEND") {
		t.Fatalf("names missing: %q", out)
	}
	if strings.Contains(out, "secret-model-name") || strings.Contains(out, "brave") || strings.Contains(out, "TOKEN") {
		t.Fatalf("values or read variables leaked: %q", out)
	}
}
