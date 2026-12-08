package adminui

import (
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

func TestChatListStartsWithTheGlobalScope(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)

	list := tap(t, c, session, VerbCatalog, "1").Render.Built
	if got := rowLabels(list.Rows[0]); got != "🌍 Global" {
		t.Fatalf("first row: %q", got)
	}
	if strings.Contains(screenButtons(list), "Add chat") {
		t.Fatalf("chats are added in Access only:\n%s", screenButtons(list))
	}

	filtered := tap(t, c, session, VerbCatalog, string(adminconfig.ChatFilterPrivate)).Render.Built
	if got := rowLabels(filtered.Rows[0]); got != "🌍 Global" {
		t.Fatalf("first row of a filtered list: %q", got)
	}

	hub := tap(t, c, session, VerbGlobalSet)
	if hub.Render.Screen.Kind != ScreenHub || hub.Render.Screen.ChatID != 0 {
		t.Fatalf("global entry opens the global hub: %+v", hub.Render.Screen)
	}
	back := tap(t, c, session, VerbBack)
	if back.Render.Screen.Kind != ScreenCatalog {
		t.Fatalf("back returns to the list: %+v", back.Render.Screen)
	}

	tap(t, c, session, VerbCatalog, "s")
	found := replyText(t, c, 40, "Foo").Render.Built
	if strings.Contains(screenButtons(found), "🌍 Global") {
		t.Fatalf("search results hold only chats:\n%s", screenButtons(found))
	}
}

func TestAccessButtonsNameTheChat(t *testing.T) {
	c, store := newTestController(t)
	store.whitelist[testGroupID] = adminconfig.WhitelistEntry{ChatID: testGroupID}
	store.whitelist[-42] = adminconfig.WhitelistEntry{ChatID: -42} // never seen
	session := mustOpen(t, c)

	buttons := screenButtons(tap(t, c, session, VerbAccess).Render.Built)
	for _, want := range []string{"✕ Group Foo (-100200300400)", "✕ -42\n", "➕ Add chat"} {
		if !strings.Contains(buttons+"\n", want) {
			t.Errorf("access lacks %q:\n%s", want, buttons)
		}
	}
}

func TestStatisticsScopeUsesTheSelectionMarks(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)
	tap(t, c, session, VerbStats)

	buttons := screenButtons(tap(t, c, session, VerbStatsScope).Render.Built)
	if !strings.Contains(buttons, "● Global") || !strings.Contains(buttons, "○ Group Foo") {
		t.Fatalf("scope picker:\n%s", buttons)
	}
}

func TestPromptScreensSpellBuiltIn(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)

	menu := tap(t, c, session, VerbPrompts).Render.Built
	detail := tap(t, c, session, VerbPromptFeat, "ch").Render.Built
	for _, screen := range []*Screen{menu, detail} {
		if !strings.Contains(screen.Text, "built-in") || strings.Contains(screen.Text, "builtin ") || strings.Contains(screen.Text, ": builtin") {
			t.Errorf("spelling: %q", screen.Text)
		}
	}
}
