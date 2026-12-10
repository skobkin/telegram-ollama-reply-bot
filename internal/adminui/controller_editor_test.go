package adminui

import (
	"strconv"
	"strings"
	"testing"
)

func openChatEditor(t *testing.T, c *Controller, session *Session, code string) *Screen {
	t.Helper()

	tap(t, c, session, VerbChat, strconv.FormatInt(testGroupID, 10))

	return tap(t, c, session, VerbField, code).Render.Built
}

func TestChatEditorOffersUseGlobalAsTheFirstMarkedOption(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)
	screen := openChatEditor(t, c, session, "im")

	if got := rowLabels(screen.Rows[0]); got != "● Use global (Mentions only)" {
		t.Fatalf("first row of an inheriting editor: %q", got)
	}
	if !strings.Contains(screen.Text, "Effective: Mentions only (inherited from global)") {
		t.Fatalf("editor text: %q", screen.Text)
	}
	if strings.Contains(screenButtons(screen), "● Mentions only") {
		t.Fatalf("an inherited value must not look like an override:\n%s", screenButtons(screen))
	}

	// An override equal to the global value is still an override.
	screen = tap(t, c, session, VerbValue, "im", "mentions_only").Render.Built
	buttons := screenButtons(screen)
	if !strings.Contains(buttons, "○ Use global (Mentions only)") || !strings.Contains(buttons, "● Mentions only") {
		t.Fatalf("equal-valued override must be marked as one:\n%s", buttons)
	}
	if !strings.Contains(screen.Text, "(chat override)") {
		t.Fatalf("editor text: %q", screen.Text)
	}
}

func TestChatEditorUseGlobalClearsEveryFieldKind(t *testing.T) {
	cases := map[string]struct {
		code, field string
		set         func(*testing.T, *Controller, *Session)
	}{
		"tri-state": {"ws", "web_search_enabled", func(t *testing.T, c *Controller, s *Session) {
			tap(t, c, s, VerbValue, "ws", "on")
		}},
		"enum": {"im", "interactivity_mode", func(t *testing.T, c *Controller, s *Session) {
			tap(t, c, s, VerbValue, "im", "disabled")
		}},
	}
	for name, tc := range cases {
		c, store := newTestController(t)
		session := mustOpen(t, c)
		openChatEditor(t, c, session, tc.code)
		tc.set(t, c, session)

		// The first button of the editor is "Use global".
		tap(t, c, session, VerbBack)
		screen := tap(t, c, session, VerbField, tc.code)
		action, err := DecodeAction(screen.Render.Built.Rows[0][0].Data)
		if err != nil {
			t.Fatal(err)
		}
		tap(t, c, session, action.Verb, action.Args...)

		calls := store.writeCalls()
		want := "ClearChatField:" + strconv.FormatInt(testGroupID, 10) + ":" + tc.field
		if calls[len(calls)-1] != want {
			t.Errorf("%s: last store call %q, want %q", name, calls[len(calls)-1], want)
		}
	}
}

// The model editors say what an unset model means: no chat model stops the
// replies, while summarize and image recognition use the chat model. A
// selected model can be cleared.
func TestGlobalModelEditorNamesItsDefault(t *testing.T) {
	c, store := newTestController(t)
	session := mustOpen(t, c)
	tap(t, c, session, VerbGlobalSet)

	screen := tap(t, c, session, VerbField, "cm").Render.Built
	if !strings.Contains(screen.Text, "Effective: ⚠️ none selected") {
		t.Fatalf("editor text: %q", screen.Text)
	}
	if strings.Contains(screenButtons(screen), "✕ Clear") || strings.Contains(screenButtons(screen), "Reset to default") {
		t.Fatalf("nothing to clear yet:\n%s", screenButtons(screen))
	}
	tap(t, c, session, VerbBack)
	screen = tap(t, c, session, VerbField, "sm").Render.Built
	if !strings.Contains(screen.Text, "Effective: the chat model") {
		t.Fatalf("editor text: %q", screen.Text)
	}

	store.global.ChatModel = "picked"
	tap(t, c, session, VerbBack)
	screen = tap(t, c, session, VerbField, "cm").Render.Built
	if !strings.Contains(screenButtons(screen), "✕ Clear") {
		t.Fatalf("buttons:\n%s", screenButtons(screen))
	}

	for code, want := range map[string]string{"so": "↺ Reset to default (unconfigured)", "gm": "↺ Reset to default (none)", "sm": "✕ Clear"} {
		store.global.SystemOneModel, store.global.ImageGenerationModel, store.global.SummarizeModel = "a", "b", "c"
		tap(t, c, session, VerbBack)
		screen = tap(t, c, session, VerbField, code).Render.Built
		if !strings.Contains(screenButtons(screen), want) {
			t.Errorf("%s buttons:\n%s", code, screenButtons(screen))
		}
	}
}

func TestEditorsShowLabelsNotStorageValues(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)
	tap(t, c, session, VerbGlobalSet)

	for code, want := range map[string]string{
		"im": "Effective: Mentions only",
		"rp": "Effective: Off",
		"ip": "Effective: Non-interactive",
	} {
		screen := tap(t, c, session, VerbField, code).Render.Built
		if !strings.Contains(screen.Text, want) {
			t.Errorf("%s: %q does not contain %q", code, screen.Text, want)
		}
		if strings.Contains(screen.Text, "Default ") {
			t.Errorf("%s: scope is in the header, not the label: %q", code, screen.Text)
		}
		tap(t, c, session, VerbBack)
	}
}
