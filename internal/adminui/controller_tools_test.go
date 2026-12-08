package adminui

import (
	"strconv"
	"strings"
	"testing"
)

func requireSection(t *testing.T, outcome Outcome, code string) *Screen {
	t.Helper()

	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenSection || outcome.Render.Screen.Section != code {
		t.Fatalf("expected the %s section, got %+v", code, outcome.Render)
	}

	return outcome.Render.Built
}

func openToolsSection(t *testing.T, c *Controller, session *Session) *Screen {
	t.Helper()

	return requireSection(t, tap(t, c, session, VerbSection, "tl"), "tl")
}

func TestToolsSectionGlobalFlow(t *testing.T) {
	c, store := newTestController(t)
	store.global.WebSearchEnabled = true
	store.global.KeepToolHistory = true
	session := mustOpen(t, c)

	tap(t, c, session, VerbGlobalSet)
	tools := openToolsSection(t, c, session)
	for _, want := range []string{"🛠 Tools — 🌍 Global", "paid provider resources"} {
		if !strings.Contains(tools.Text, want) {
			t.Fatalf("tools section missing %q: %q", want, tools.Text)
		}
	}
	for _, want := range []string{"Web search: On ›", "Keep tool history: On ›"} {
		if !strings.Contains(screenButtons(tools), want) {
			t.Fatalf("tools section missing %q:\n%s", want, screenButtons(tools))
		}
	}

	tap(t, c, session, VerbField, "ws")
	tap(t, c, session, VerbValue, "ws", "off")
	store.assertCalls(t, "SetGlobalField:web_search_enabled=false")

	tools = requireSection(t, tap(t, c, session, VerbBack), "tl")
	if !strings.Contains(screenButtons(tools), "Web search: Off ›") {
		t.Fatalf("section must reflect the saved value:\n%s", screenButtons(tools))
	}
}

// In chat scope the button says whether the value is inherited or overridden,
// and the field editor can set, flip and clear the override.
func TestToolsSectionChatOverrideFlow(t *testing.T) {
	c, store := newTestController(t)
	store.global.WebSearchEnabled = true
	session := mustOpen(t, c)
	chat := strconv.FormatInt(testGroupID, 10)

	openChatHub(t, c, session)
	tools := openToolsSection(t, c, session)
	if !strings.Contains(screenButtons(tools), "Web search: On · global ›") {
		t.Fatalf("an untouched chat must show an inherited value:\n%s", screenButtons(tools))
	}

	tap(t, c, session, VerbField, "ws")
	tap(t, c, session, VerbValue, "ws", "off")
	tools = requireSection(t, tap(t, c, session, VerbBack), "tl")
	if !strings.Contains(screenButtons(tools), "Web search: Off · override ›") {
		t.Fatalf("override must show its source:\n%s", screenButtons(tools))
	}

	tap(t, c, session, VerbField, "ws")
	tap(t, c, session, VerbValue, "ws", "inh")
	tools = requireSection(t, tap(t, c, session, VerbBack), "tl")
	if !strings.Contains(screenButtons(tools), "Web search: On · global ›") {
		t.Fatalf("clearing the override must return to inheritance:\n%s", screenButtons(tools))
	}

	store.assertCalls(t,
		"SetChatField:"+chat+":web_search_enabled=false",
		"ClearChatField:"+chat+":web_search_enabled",
	)
}

// Keep tool history only matters while live previews are on, so the chat
// section hides it with the preview master switch.
func TestToolsSectionKeepToolHistoryFollowsPreviewMasterSwitch(t *testing.T) {
	for _, previews := range []bool{false, true} {
		c, store := newTestController(t)
		store.global.ShowReplyPreviews = previews
		session := mustOpen(t, c)

		openChatHub(t, c, session)
		tools := openToolsSection(t, c, session)

		if got := strings.Contains(screenButtons(tools), "Keep tool history"); got != previews {
			t.Fatalf("keep tool history shown = %v, want %v:\n%s", got, previews, screenButtons(tools))
		}
		if !strings.Contains(screenButtons(tools), "Web search") {
			t.Fatalf("web search must stay available:\n%s", screenButtons(tools))
		}
	}
}

func TestToolsSectionListsSettingsInTheSameOrderInBothScopes(t *testing.T) {
	c, store := newTestController(t)
	store.global.ShowReplyPreviews = true
	session := mustOpen(t, c)

	positions := func(screen *Screen) (web, keep int) {
		buttons := screenButtons(screen)

		return strings.Index(buttons, "Web search"), strings.Index(buttons, "Keep tool")
	}

	tap(t, c, session, VerbGlobalSet)
	globalWeb, globalKeep := positions(openToolsSection(t, c, session))

	tap(t, c, session, VerbHome)
	openChatHub(t, c, session)
	chatWeb, chatKeep := positions(openToolsSection(t, c, session))

	if globalWeb < 0 || globalKeep < 0 || chatWeb < 0 || chatKeep < 0 {
		t.Fatalf("both screens must offer both editors: global=%d/%d chat=%d/%d", globalWeb, globalKeep, chatWeb, chatKeep)
	}
	if (globalWeb < globalKeep) != (chatWeb < chatKeep) {
		t.Fatalf("the global and chat Tools sections list the settings in a different order")
	}
}
