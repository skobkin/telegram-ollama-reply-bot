package adminui

import (
	"strconv"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

func TestURLFetchPolicyGlobalFlow(t *testing.T) {
	c, store := newTestController(t)
	store.global.URLFetchPolicy = adminconfig.URLFetchKnownOnly
	session := mustOpen(t, c)

	tap(t, c, session, VerbGlobalSet)
	tools := openToolsSection(t, c, session, "tw")
	if !strings.Contains(screenButtons(tools), "URL fetching: Known links only ›") {
		t.Fatalf("tools section must offer the policy:\n%s", screenButtons(tools))
	}
	if !strings.Contains(tools.Text, "web search results") {
		t.Fatalf("tools section must explain the policy: %q", tools.Text)
	}

	tap(t, c, session, VerbField, "uf")
	tap(t, c, session, VerbValue, "uf", "unrestricted")
	store.assertCalls(t, "SetGlobalField:url_fetch_policy=unrestricted")

	tools = requireSection(t, tap(t, c, session, VerbBack), "tw")
	if !strings.Contains(screenButtons(tools), "URL fetching: Any URL ›") {
		t.Fatalf("section must reflect the saved value:\n%s", screenButtons(tools))
	}
}

func TestURLFetchPolicyChatOverrideFlow(t *testing.T) {
	c, store := newTestController(t)
	store.global.URLFetchPolicy = adminconfig.URLFetchKnownOnly
	session := mustOpen(t, c)
	chat := strconv.FormatInt(testGroupID, 10)

	openChatHub(t, c, session)
	tools := openToolsSection(t, c, session, "tw")
	if !strings.Contains(screenButtons(tools), "URL fetching: Known links only · global ›") {
		t.Fatalf("an untouched chat must show an inherited value:\n%s", screenButtons(tools))
	}

	tap(t, c, session, VerbField, "uf")
	tap(t, c, session, VerbValue, "uf", "off")
	tools = requireSection(t, tap(t, c, session, VerbBack), "tw")
	if !strings.Contains(screenButtons(tools), "URL fetching: Off · override ›") {
		t.Fatalf("override must show its source:\n%s", screenButtons(tools))
	}

	tap(t, c, session, VerbField, "uf")
	tap(t, c, session, VerbClear, "uf")
	tools = requireSection(t, tap(t, c, session, VerbBack), "tw")
	if !strings.Contains(screenButtons(tools), "URL fetching: Known links only · global ›") {
		t.Fatalf("clearing the override must return to inheritance:\n%s", screenButtons(tools))
	}

	store.assertCalls(t,
		"SetChatField:"+chat+":url_fetch_policy=off",
		"ClearChatField:"+chat+":url_fetch_policy",
	)
}
