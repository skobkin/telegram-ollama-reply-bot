package adminui

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

func seedOverrides(store *recordingStore) {
	store.mu.Lock()
	defer store.mu.Unlock()

	store.chatRows[testGroupID] = map[string]string{"language": "Deutsch", "decision_instructions": "stay brief"}
	store.prompts[promptKey{feature: adminconfig.PromptFeatureChat, chat: testGroupID}] = "chat template {{.Language}}"
}

func TestChatHubOffersBothResets(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)
	hub := openChatHub(t, c, session)

	buttons := screenButtons(hub)
	for _, want := range []string{"↺ Reset settings (keep prompts)", "↺ Reset ALL"} {
		if !strings.Contains(buttons, want) {
			t.Errorf("hub lacks %q:\n%s", want, buttons)
		}
	}
}

func TestResetSettingsKeepsPrompts(t *testing.T) {
	c, store := newTestController(t)
	seedOverrides(store)
	session := mustOpen(t, c)
	openChatHub(t, c, session)

	confirm := tap(t, c, session, VerbResetChat).Render.Built
	for _, want := range []string{"Removed: Language.", "Kept: Chat, Decision instructions."} {
		if !strings.Contains(confirm.Text, want) {
			t.Errorf("confirmation lacks %q: %q", want, confirm.Text)
		}
	}
	tap(t, c, session, VerbConfirmNo)
	store.assertCalls(t)

	tap(t, c, session, VerbResetChat)
	done := tap(t, c, session, VerbConfirmYes).Render.Built
	store.assertCalls(t, "ClearChatField:"+strconv.FormatInt(testGroupID, 10)+":all_except_instructions")
	if !strings.Contains(done.Text, "Prompts: Chat, Decision instructions") || strings.Contains(done.Text, "Settings: Language") {
		t.Fatalf("hub after reset: %q", done.Text)
	}
}

func TestResetAllRemovesSettingsAndPrompts(t *testing.T) {
	c, store := newTestController(t)
	seedOverrides(store)
	session := mustOpen(t, c)
	openChatHub(t, c, session)

	confirm := tap(t, c, session, VerbResetAll).Render.Built
	if !strings.Contains(confirm.Text, "Removed: Language, Chat, Decision instructions.") {
		t.Fatalf("confirmation: %q", confirm.Text)
	}
	store.assertCalls(t)

	done := tap(t, c, session, VerbConfirmYes).Render.Built
	chat := strconv.FormatInt(testGroupID, 10)
	store.assertCalls(t,
		"ClearChatField:"+chat+":all",
		"ClearPromptTemplate:"+chat+":chat",
	)
	if !strings.Contains(done.Text, "Overrides: none") {
		t.Fatalf("hub after reset: %q", done.Text)
	}
}

func TestResetAllReportsAHalfDoneReset(t *testing.T) {
	c, store := newTestController(t)
	seedOverrides(store)
	session := mustOpen(t, c)
	openChatHub(t, c, session)
	tap(t, c, session, VerbResetAll)
	store.failOnce("ClearPromptTemplate", errors.New("sqlite busy"))

	done := tap(t, c, session, VerbConfirmYes).Render.Built

	for _, want := range []string{"⚠️ Settings were reset, but not every prompt template", "Prompts: Chat"} {
		if !strings.Contains(done.Text, want) {
			t.Errorf("partial reset must be reported, lacks %q: %q", want, done.Text)
		}
	}
	if _, found, err := store.GetChatSettings(context.Background(), testGroupID); err != nil || found {
		t.Fatalf("settings must be gone: found=%v err=%v", found, err)
	}
}

func TestResetsWithNothingToRemoveSaySo(t *testing.T) {
	c, store := newTestController(t)
	session := mustOpen(t, c)
	openChatHub(t, c, session)

	for _, verb := range []string{VerbResetChat, VerbResetAll} {
		outcome := tap(t, c, session, verb)
		if outcome.Render.Screen.Kind != ScreenHub || !strings.Contains(outcome.Render.Built.Text, "Nothing to reset.") {
			t.Errorf("%s: %q", verb, outcome.Render.Built.Text)
		}
	}
	store.assertCalls(t)
}

func TestCancelCommandLeavesTheConfirmationScreen(t *testing.T) {
	c, store := newTestController(t)
	seedOverrides(store)
	session := mustOpen(t, c)
	openChatHub(t, c, session)
	tap(t, c, session, VerbResetAll)

	outcome, err := c.Cancel(context.Background(), testAdminID)
	if err != nil {
		t.Fatal(err)
	}

	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenHub {
		t.Fatalf("/cancel must return to the hub: %+v", outcome.Render)
	}
	store.assertCalls(t)
}
