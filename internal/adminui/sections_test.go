package adminui

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// sectionPaths lists every leaf section as the codes tapped from the hub.
var sectionPaths = [][]string{
	{"pe"}, {"md"}, {"ia"}, {"rs"}, {"ls"}, {"tl", "tg"}, {"tl", "tw"}, {"tl", "ti"}, {"sy"},
}

func openChatHub(t *testing.T, c *Controller, session *Session) *Screen {
	t.Helper()

	return tap(t, c, session, VerbChat, strconv.FormatInt(testGroupID, 10)).Render.Built
}

// sectionFields opens every section reachable from the hub on screen and
// returns the fields their buttons edit.
func sectionFields(t *testing.T, c *Controller, session *Session, global bool) []string {
	t.Helper()

	seen := map[string]bool{}
	for _, path := range sectionPaths {
		var outcome Outcome
		for _, code := range path {
			outcome = tap(t, c, session, VerbSection, code)
		}
		if outcome.Render == nil {
			if global {
				t.Fatalf("section %v must open in the global scope", path)
			}

			continue // global-only section
		}
		screen := outcome.Render.Built
		for _, row := range screen.Rows {
			for _, button := range row {
				action, err := DecodeAction(button.Data)
				if err != nil {
					t.Fatal(err)
				}
				if action.Verb != VerbField {
					continue
				}
				name, ok := FieldName(action.Args[0], global)
				if !ok {
					t.Fatalf("unknown field code %q", action.Args[0])
				}
				seen[name] = true
			}
		}
		for range path {
			tap(t, c, session, VerbBack)
		}
	}

	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)

	return names
}

func specNames(specs []adminconfig.FieldSpec, without ...string) []string {
	names := make([]string, 0, len(specs))
	for _, spec := range specs {
		if !slices.Contains(without, spec.Name) {
			names = append(names, spec.Name)
		}
	}
	sort.Strings(names)

	return names
}

func TestBothScopesShareOneHubLayout(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)

	global := tap(t, c, session, VerbGlobalSet).Render.Built
	want := []string{
		"👤 Persona › | 🤖 Models ›",
		"🧠 Interactivity › | 💬 Replies & history ›",
		"📰 Link summaries › | 🛠 Tools ›",
		"📝 Prompts › | ⚙ System ›",
		"‹ Back | ⌂ Home | ✕ Close",
	}
	labels := func(screen *Screen) []string {
		rows := make([]string, 0, len(screen.Rows))
		for _, row := range screen.Rows {
			rows = append(rows, rowLabels(row))
		}

		return rows
	}
	if got := labels(global); !slices.Equal(got, want) {
		t.Fatalf("global hub rows: %q", got)
	}
	for _, text := range []string{"🌍 Global settings", "Interactivity: Mentions only", "Profile: Non-interactive"} {
		if !strings.Contains(global.Text, text) {
			t.Errorf("global hub text lacks %q: %q", text, global.Text)
		}
	}

	tap(t, c, session, VerbHome)
	chat := openChatHub(t, c, session)
	got := labels(chat)
	// The chat hub has no System section: it holds global settings only.
	if len(got) != 8 || !slices.Equal(got[:3], want[:3]) || got[3] != "📝 Prompts ›" || got[7] != want[4] {
		t.Fatalf("chat hub rows: %q", got)
	}
	if !strings.Contains(got[4], "allowlist") || !strings.Contains(got[5], "Reset") || !strings.Contains(got[6], "Reset ALL") {
		t.Fatalf("chat actions: %q", got[4:7])
	}
	for _, text := range []string{"Access: ", "Overrides: none — everything is inherited."} {
		if !strings.Contains(chat.Text, text) {
			t.Errorf("chat hub text lacks %q: %q", text, chat.Text)
		}
	}
}

func TestEverySettingHasASection(t *testing.T) {
	c, store := newTestController(t)
	store.global.ShowReplyPreviews = true
	session := mustOpen(t, c)

	tap(t, c, session, VerbGlobalSet)
	want := specNames(adminconfig.GlobalFieldSpecs(), "decision_instructions")
	if got := sectionFields(t, c, session, true); !slices.Equal(got, want) {
		t.Errorf("global fields:\n got %q\nwant %q", got, want)
	}

	tap(t, c, session, VerbHome)
	openChatHub(t, c, session)
	want = specNames(adminconfig.ChatFieldSpecs(), "decision_instructions")
	if got := sectionFields(t, c, session, false); !slices.Equal(got, want) {
		t.Errorf("chat fields:\n got %q\nwant %q", got, want)
	}
}

func TestSectionsHideWhatTheDeploymentCannotUse(t *testing.T) {
	c, _ := newTestController(t, WithHiddenImageModel(), WithHiddenWebSearch(), WithHiddenImageGeneration())
	session := mustOpen(t, c)

	tap(t, c, session, VerbGlobalSet)
	global := sectionFields(t, c, session, true)
	for _, hidden := range []string{"image_recognition_model", "web_search_enabled", "search_providers", "image_generation_enabled", "image_generation_model"} {
		if slices.Contains(global, hidden) {
			t.Errorf("global %s must be hidden", hidden)
		}
	}
	if !slices.Contains(global, "default_preview_mode") {
		t.Error("the global preview mode is never hidden")
	}

	// Previews are off: the chat fields they govern disappear.
	tap(t, c, session, VerbHome)
	openChatHub(t, c, session)
	chat := sectionFields(t, c, session, false)
	for _, hidden := range []string{"preview_mode", "keep_tool_history"} {
		if slices.Contains(chat, hidden) {
			t.Errorf("chat %s must be hidden while previews are off", hidden)
		}
	}
	// The URL fetch policy needs no backend, so it is all the Web section
	// has left here.
	tap(t, c, session, VerbSection, "tl")
	web := tap(t, c, session, VerbSection, "tw").Render.Built
	if buttons := screenButtons(web); !strings.Contains(buttons, "URL fetching") || strings.Contains(buttons, "Web search") {
		t.Errorf("web section:\n%s", buttons)
	}
}

// The chat Tools ▸ General section holds only keep tool history, which the
// preview master switch hides: the screen says so instead of staying blank.
func TestEmptySectionSaysSo(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)
	openChatHub(t, c, session)

	tap(t, c, session, VerbSection, "tl")
	empty := tap(t, c, session, VerbSection, "tg").Render.Built
	if !strings.Contains(empty.Text, "No settings are available here right now.") {
		t.Errorf("empty section: %q", empty.Text)
	}
}

func TestSectionButtonsShowValueAndSource(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)

	tap(t, c, session, VerbGlobalSet)
	persona := tap(t, c, session, VerbSection, "pe").Render.Built
	if !strings.Contains(screenButtons(persona), "Language: English ›") {
		t.Fatalf("global persona:\n%s", screenButtons(persona))
	}
	if !strings.Contains(persona.Text, "👤 Persona — 🌍 Global") {
		t.Fatalf("header: %q", persona.Text)
	}

	tap(t, c, session, VerbHome)
	openChatHub(t, c, session)
	persona = tap(t, c, session, VerbSection, "pe").Render.Built
	if !strings.Contains(screenButtons(persona), "Language: English · global ›") {
		t.Fatalf("chat persona:\n%s", screenButtons(persona))
	}
	tap(t, c, session, VerbField, "lg")
	tap(t, c, session, VerbString, "lg")
	replyText(t, c, 90, "Deutsch")
	back := tap(t, c, session, VerbBack).Render.Built
	if !strings.Contains(screenButtons(back), "Language: Deutsch · override ›") {
		t.Fatalf("back from the editor returns to the section:\n%s", screenButtons(back))
	}
	hub := tap(t, c, session, VerbBack).Render.Built
	if !strings.Contains(hub.Text, "Overrides: 1 setting") || !strings.Contains(hub.Text, "Settings: Language") {
		t.Fatalf("hub text: %q", hub.Text)
	}
}

func TestHubListsHiddenAndPromptOverrides(t *testing.T) {
	c, store := newTestController(t, WithHiddenWebSearch())
	store.chatRows[testGroupID] = map[string]string{
		"language":              "Deutsch",
		"web_search_enabled":    "true",
		"decision_instructions": "stay brief",
	}
	session := mustOpen(t, c)
	hub := openChatHub(t, c, session)

	for _, want := range []string{
		"Overrides: 2 settings, 1 prompt",
		"Settings: Language, Web search (inactive)",
		"Prompts: Decision instructions",
	} {
		if !strings.Contains(hub.Text, want) {
			t.Errorf("hub lacks %q: %q", want, hub.Text)
		}
	}
}

func TestHubWarnsAboutAMissingDecisionModel(t *testing.T) {
	const warning = "decision features stay off in this scope"
	c, store := newTestController(t)
	session := mustOpen(t, c)

	if hub := tap(t, c, session, VerbGlobalSet).Render.Built; strings.Contains(hub.Text, warning) {
		t.Fatalf("a non-interactive profile needs no model: %q", hub.Text)
	}
	store.global.DefaultInteractionProfile = adminconfig.ProfileTalkLow
	tap(t, c, session, VerbHome)
	if hub := tap(t, c, session, VerbGlobalSet).Render.Built; !strings.Contains(hub.Text, warning) {
		t.Fatalf("expected the warning: %q", hub.Text)
	}
	store.global.SystemOneModel = "d1"
	tap(t, c, session, VerbHome)
	if hub := tap(t, c, session, VerbGlobalSet).Render.Built; strings.Contains(hub.Text, warning) {
		t.Fatalf("configured model, no warning: %q", hub.Text)
	}
}
