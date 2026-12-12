package reminders

import (
	"context"
	"errors"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

func TestCleanTaskTitleKeepsOneVisibleLine(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		title string
		want  string
	}{
		{"plain", "Joke of the day", "Joke of the day"},
		{"whitespace runs collapse", "  Daily \n\t digest  ", "Daily digest"},
		{"control characters are dropped", "Dai\x00ly\x07 digest", "Daily digest"},
		{"bidi override and isolate are dropped", "Report \u202eevil\u202c \u2067x\u2069", "Report evil x"},
		{"zero-width characters are dropped", "Dai\u200bly\u200c dig\u200dest\ufeff", "Daily digest"},
		{"only format characters", "\u200b\u202e\u2066\ufeff", ""},
	} {
		if got := cleanTaskTitle(tc.title); got != tc.want {
			t.Errorf("%s: cleanTaskTitle(%q) = %q, want %q", tc.name, tc.title, got, tc.want)
		}
	}
}

// A title made only of format characters is empty once cleaned, so it is
// refused like a blank one.
func TestAddTaskRefusesATitleOfOnlyFormatCharacters(t *testing.T) {
	t.Parallel()

	_, err := (&Service{}).AddTask(context.Background(), state.ConversationScope{ChatID: -1001}, 7,
		TaskCreateRequest{Title: "\u200b\u202e\ufeff", Prompt: "say hi"}, 5)

	var validation *ValidationError
	if !errors.As(err, &validation) || validation.Message != "title is required" {
		t.Fatalf("err = %v, want the empty-title ValidationError", err)
	}
}
