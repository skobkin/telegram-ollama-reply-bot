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

// openToolsSection opens one child of the Tools sub-hub from a hub.
func openToolsSection(t *testing.T, c *Controller, session *Session, child string) *Screen {
	t.Helper()

	requireSection(t, tap(t, c, session, VerbSection, "tl"), "tl")

	return requireSection(t, tap(t, c, session, VerbSection, child), child)
}

func TestToolsSectionGlobalFlow(t *testing.T) {
	c, store := newTestController(t)
	store.global.WebSearchEnabled = true
	store.global.KeepToolHistory = true
	session := mustOpen(t, c)

	tap(t, c, session, VerbGlobalSet)
	web := openToolsSection(t, c, session, "tw")
	for _, want := range []string{"🔍 Web — 🌍 Global", "paid provider resources"} {
		if !strings.Contains(web.Text, want) {
			t.Fatalf("web section missing %q: %q", want, web.Text)
		}
	}
	if !strings.Contains(screenButtons(web), "Web search: On ›") {
		t.Fatalf("web section:\n%s", screenButtons(web))
	}

	tap(t, c, session, VerbField, "ws")
	tap(t, c, session, VerbValue, "ws", "off")
	store.assertCalls(t, "SetGlobalField:web_search_enabled=false")

	web = requireSection(t, tap(t, c, session, VerbBack), "tw")
	if !strings.Contains(screenButtons(web), "Web search: Off ›") {
		t.Fatalf("section must reflect the saved value:\n%s", screenButtons(web))
	}

	tap(t, c, session, VerbBack)
	general := requireSection(t, tap(t, c, session, VerbSection, "tg"), "tg")
	if !strings.Contains(screenButtons(general), "Keep tool history: On ›") {
		t.Fatalf("general section:\n%s", screenButtons(general))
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
	tools := openToolsSection(t, c, session, "tw")
	if !strings.Contains(screenButtons(tools), "Web search: On · global ›") {
		t.Fatalf("an untouched chat must show an inherited value:\n%s", screenButtons(tools))
	}

	tap(t, c, session, VerbField, "ws")
	tap(t, c, session, VerbValue, "ws", "off")
	tools = requireSection(t, tap(t, c, session, VerbBack), "tw")
	if !strings.Contains(screenButtons(tools), "Web search: Off · override ›") {
		t.Fatalf("override must show its source:\n%s", screenButtons(tools))
	}

	tap(t, c, session, VerbField, "ws")
	tap(t, c, session, VerbValue, "ws", "inh")
	tools = requireSection(t, tap(t, c, session, VerbBack), "tw")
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
		general := openToolsSection(t, c, session, "tg")
		if got := strings.Contains(screenButtons(general), "Keep tool history"); got != previews {
			t.Fatalf("keep tool history shown = %v, want %v:\n%s", got, previews, screenButtons(general))
		}
		tap(t, c, session, VerbBack)
		web := requireSection(t, tap(t, c, session, VerbSection, "tw"), "tw")
		if !strings.Contains(screenButtons(web), "Web search") {
			t.Fatalf("web search must stay available:\n%s", screenButtons(web))
		}
	}
}

func TestToolsSectionListsSettingsInTheSameOrderInBothScopes(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)

	positions := func(screen *Screen) (search, fetch int) {
		buttons := screenButtons(screen)

		return strings.Index(buttons, "Web search"), strings.Index(buttons, "URL fetching")
	}

	tap(t, c, session, VerbGlobalSet)
	globalSearch, globalFetch := positions(openToolsSection(t, c, session, "tw"))

	tap(t, c, session, VerbHome)
	openChatHub(t, c, session)
	chatSearch, chatFetch := positions(openToolsSection(t, c, session, "tw"))

	if globalSearch < 0 || globalFetch < 0 || chatSearch < 0 || chatFetch < 0 {
		t.Fatalf("both screens must offer both editors: global=%d/%d chat=%d/%d", globalSearch, globalFetch, chatSearch, chatFetch)
	}
	if (globalSearch < globalFetch) != (chatSearch < chatFetch) {
		t.Fatalf("the global and chat Web sections list the settings in a different order")
	}
}
