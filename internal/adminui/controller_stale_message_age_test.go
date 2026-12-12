package adminui

import (
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

func openRepliesSection(t *testing.T, c *Controller, session *Session) *Screen {
	t.Helper()

	return requireSection(t, tap(t, c, session, VerbSection, "rs"), "rs")
}

func TestStaleMessageAgeGlobalFlow(t *testing.T) {
	c, store := newTestController(t)
	store.global.StaleMessageAge = adminconfig.DefaultStaleMessageAge
	session := mustOpen(t, c)

	tap(t, c, session, VerbGlobalSet)
	replies := openRepliesSection(t, c, session)
	buttons := screenButtons(replies)
	if !strings.Contains(buttons, "Skip replies to messages older than: 10 minutes ›") {
		t.Fatalf("replies section must offer the setting:\n%s", buttons)
	}
	if strings.Index(buttons, "Preview mode") > strings.Index(buttons, "Skip replies") {
		t.Fatalf("the setting must come after the preview mode:\n%s", buttons)
	}
	if !strings.Contains(replies.Text, "saved to history but get no reply, reaction or summary") ||
		!strings.Contains(replies.Text, "Old commands are ignored.") {
		t.Fatalf("replies section must explain the setting: %q", replies.Text)
	}

	tap(t, c, session, VerbField, "sa")
	tap(t, c, session, VerbValue, "sa", "off")
	store.assertCalls(t, "SetGlobalField:stale_message_age=off")

	replies = requireSection(t, tap(t, c, session, VerbBack), "rs")
	if !strings.Contains(screenButtons(replies), "Skip replies to messages older than: Off (always reply) ›") {
		t.Fatalf("section must reflect the saved value:\n%s", screenButtons(replies))
	}
}

func TestStaleMessageAgeIsNotAChatSetting(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)

	openChatHub(t, c, session)
	replies := openRepliesSection(t, c, session)
	if strings.Contains(screenButtons(replies), "Skip replies") || strings.Contains(replies.Text, "Old commands") {
		t.Fatalf("a chat section must not offer the global setting:\n%s\n%s", screenButtons(replies), replies.Text)
	}
}
