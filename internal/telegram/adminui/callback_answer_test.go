package adminui

import (
	"errors"
	"strings"
	"testing"

	core "telegram-ollama-reply-bot/internal/adminui"
)

// A callback answered after Telegram's deadline (a backlog after an outage)
// fails with "query is too old": expected, so it is logged at INFO. Any other
// answer failure stays a WARN.
func TestCallbackAnswerTooOldLoggedAtInfo(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		description string
		wantLevel   string
	}{
		{"too old", "Bad Request: query is too old and response timeout expired or query ID is invalid", "level=INFO"},
		{"other failure", "Bad Request: something else", "level=WARN"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.api.failMethods["answerCallbackQuery"] = errors.New(tc.description)

			// Malformed data: answered with a toast, no session needed.
			h.deliver(t, callbackUpdate(testAdmin, 1, core.CallbackPrefix+"garbage"))

			var line string
			for _, l := range strings.Split(h.logs.String(), "\n") {
				if strings.Contains(l, "cannot answer callback query") {
					line = l
				}
			}
			if line == "" {
				t.Fatalf("no callback answer failure logged:\n%s", h.logs.String())
			}
			if !strings.Contains(line, tc.wantLevel) {
				t.Fatalf("log line %q, want %s", line, tc.wantLevel)
			}
		})
	}
}
