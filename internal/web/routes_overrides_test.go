package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

func TestOverridesShowOnlyDeviations(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	env.setChat(groupChatID, "language", "French")
	env.setChat(superChatID, "language", "German")
	env.setChat(superChatID, "decision_instructions", "Be quiet.")

	if err := env.service.SetPrompt(context.Background(), adminconfig.PromptFeatureSummarize, superChatID, "Chat summary.", testAdminID); err != nil {
		t.Fatal(err)
	}

	rec := env.getPage("/chats/overrides")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	body := rec.Body.String()

	// Only chats that deviate are rows; only used settings are columns.
	for _, want := range []string{"Gophers Club", "Rustaceans", "Language", "Summarize", "Decision instructions", "French", "German"} {
		if !strings.Contains(body, want) {
			t.Errorf("overview lacks %q", want)
		}
	}

	for _, absent := range []string{"Alice Smith", "Character name", "Gender", "Web search"} {
		if strings.Contains(body, absent) {
			t.Errorf("overview shows %q although nothing deviates", absent)
		}
	}

	// Cells link to the setting and to the prompt editor.
	for _, href := range []string{
		`href="/chats/-1001000000001/settings#f-language"`,
		`href="/chats/-1001000000002/settings#f-language"`,
		`href="/chats/-1001000000002/prompts/summarize"`,
		`href="/chats/-1001000000002/prompts/decision_instructions"`,
		`href="/chats/-1001000000001"`,
	} {
		if !strings.Contains(body, href) {
			t.Errorf("overview lacks the link %s", href)
		}
	}

	// A chat that does not deviate in a column has no cell link there.
	if n := countOf(body, `settings#f-language"`); n != 2 {
		t.Errorf("language cells = %d, want 2 (one per deviating chat)", n)
	}

	if n := countOf(body, `prompts/summarize"`); n != 1 {
		t.Errorf("summarize cells = %d, want 1", n)
	}
}

func TestOverridesWithoutDeviationsSaysSo(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	rec := env.getPage("/chats/overrides")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "No chat deviates") {
		t.Fatalf("status %d, body %.300s", rec.Code, rec.Body.String())
	}
}

func TestOverridesAnOverrideEqualToTheGlobalValueStillCounts(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	if err := env.service.SetGlobalSetting(context.Background(), "language", "French", testAdminID); err != nil {
		t.Fatal(err)
	}

	env.setChat(groupChatID, "language", "French")

	if !strings.Contains(env.getPage("/chats/overrides").Body.String(), `settings#f-language"`) {
		t.Errorf("an override equal to the global value is missing")
	}
}

func TestOverridesMarkInactiveSettingsWithoutAnAnchor(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	ctx := context.Background()

	env.setChat(groupChatID, "preview_mode", string(adminconfig.PreviewModeTools))

	if err := env.service.SetGlobalSetting(ctx, "show_reply_previews", "false", testAdminID); err != nil {
		t.Fatal(err)
	}

	body := env.getPage("/chats/overrides").Body.String()
	if !strings.Contains(body, "inactive") || strings.Contains(body, `settings#f-preview_mode"`) {
		t.Errorf("a hidden override is not marked inactive or links to a field the form does not show")
	}
}
