package adminui

import (
	"context"
	"strconv"
	"strings"
	"testing"
)

func openInstructions(t *testing.T, c *Controller, session *Session) *Screen {
	t.Helper()

	tap(t, c, session, VerbPrompts)

	return tap(t, c, session, VerbPromptFeat, "di").Render.Built
}

func replyText(t *testing.T, c *Controller, promptMsgID int, text string) Outcome {
	t.Helper()

	armPending(t, c, promptMsgID)
	outcome, err := c.HandleReply(context.Background(), testAdminID, ReplyInput{
		ReplyToMsgID: promptMsgID, TextAvailable: true, Text: text, ReplyMsgID: promptMsgID + 1,
	})
	if err != nil {
		t.Fatalf("handle reply: %v", err)
	}

	return outcome
}

func TestDecisionInstructionsAreListedWithThePrompts(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)

	menu := tap(t, c, session, VerbPrompts).Render.Built
	if !strings.Contains(screenButtons(menu), "Decision instructions") {
		t.Fatalf("prompts menu:\n%s", screenButtons(menu))
	}
	if !strings.Contains(menu.Text, "Decision instructions — effective: none") {
		t.Fatalf("prompts menu text: %q", menu.Text)
	}

	detail := tap(t, c, session, VerbPromptFeat, "di").Render.Built
	buttons := screenButtons(detail)
	for _, want := range []string{"View", "Download active", "Replace via text", "Upload file"} {
		if !strings.Contains(buttons, want) {
			t.Errorf("detail lacks %q:\n%s", want, buttons)
		}
	}
	for _, unwanted := range []string{"built-in", "Reset", "Use global"} {
		if strings.Contains(buttons, unwanted) {
			t.Errorf("unset global instructions offer %q:\n%s", unwanted, buttons)
		}
	}

	// Nothing to send: Telegram rejects empty messages and documents.
	for _, verb := range []string{VerbPromptView, VerbPromptDL} {
		outcome := tap(t, c, session, verb, "di")
		if outcome.Message != nil || outcome.Document != nil {
			t.Errorf("%s: nothing to send, got %+v %+v", verb, outcome.Message, outcome.Document)
		}
		if outcome.Render == nil || !strings.Contains(outcome.Render.Built.Text, "No decision instructions are set.") {
			t.Errorf("%s: expected a notice", verb)
		}
	}
}

func TestDecisionInstructionsKeepTheSettingsFieldRules(t *testing.T) {
	c, store := newTestController(t)
	session := mustOpen(t, c)
	openInstructions(t, c, session)

	tap(t, c, session, VerbPromptText, "di")
	outcome := replyText(t, c, 60, strings.Repeat("a", 4001))
	if outcome.Input == nil || !strings.Contains(outcome.Input.Text, "exceeds 4000 bytes") {
		t.Fatalf("4001 bytes must be rejected: %+v", outcome.Input)
	}
	store.assertCalls(t)

	// Template syntax is plain text here, not a template to validate.
	outcome = replyText(t, c, 62, "  be {{brief  ")
	store.assertCalls(t, "SetGlobalField:decision_instructions=be {{brief")
	if outcome.Render == nil || !strings.Contains(outcome.Render.Built.Text, "be {{brief") {
		t.Fatalf("the detail screen must preview the instructions: %+v", outcome.Render)
	}

	view := tap(t, c, session, VerbPromptView, "di")
	if view.Message == nil || view.Message.Text != "be {{brief" {
		t.Fatalf("view: %+v", view.Message)
	}
	download := tap(t, c, session, VerbPromptDL, "di")
	if download.Document == nil || download.Document.Filename != "decision_instructions.txt" {
		t.Fatalf("download: %+v", download.Document)
	}
}

func TestDecisionInstructionsUploadAndGlobalReset(t *testing.T) {
	c, store := newTestController(t)
	session := mustOpen(t, c)
	openInstructions(t, c, session)

	tap(t, c, session, VerbPromptUp, "di")
	armPending(t, c, 70)
	if _, err := c.HandleReply(context.Background(), testAdminID, ReplyInput{
		ReplyToMsgID: 70, TextAvailable: true, ReplyMsgID: 71,
		Document: &DocumentInput{Filename: "how.md", Content: []byte("stay calm\n")},
	}); err != nil {
		t.Fatal(err)
	}
	store.assertCalls(t, "SetGlobalField:decision_instructions=stay calm")

	tap(t, c, session, VerbBack)
	detail := tap(t, c, session, VerbPromptFeat, "di").Render.Built
	if !strings.Contains(screenButtons(detail), "↺ Reset to default (none)") {
		t.Fatalf("buttons:\n%s", screenButtons(detail))
	}
	tap(t, c, session, VerbPromptRstG, "di")
	store.assertCalls(t, "SetGlobalField:decision_instructions=stay calm") // confirmed only
	done := tap(t, c, session, VerbConfirmYes)
	store.assertCalls(t,
		"SetGlobalField:decision_instructions=stay calm",
		"SetGlobalField:decision_instructions=")
	if !strings.Contains(done.Render.Built.Text, "Decision instructions cleared.") {
		t.Fatalf("notice: %q", done.Render.Built.Text)
	}
}

func TestInstructionsFileAtTheLimitMayEndWithANewline(t *testing.T) {
	c, store := newTestController(t)
	session := mustOpen(t, c)
	openInstructions(t, c, session)

	tap(t, c, session, VerbPromptUp, "di")
	armPending(t, c, 75)
	full := strings.Repeat("a", 4000)
	if _, err := c.HandleReply(context.Background(), testAdminID, ReplyInput{
		ReplyToMsgID: 75, TextAvailable: true, ReplyMsgID: 76,
		Document: &DocumentInput{Filename: "full.txt", Content: []byte(full + "\n")},
	}); err != nil {
		t.Fatal(err)
	}
	store.assertCalls(t, "SetGlobalField:decision_instructions="+full)
}

func TestChatDecisionInstructionsUseTheChatScope(t *testing.T) {
	c, store := newTestController(t)
	store.global.DecisionInstructions = "global rules"
	session := mustOpen(t, c)
	tap(t, c, session, VerbChat, strconv.FormatInt(testGroupID, 10))

	detail := openInstructions(t, c, session)
	if !strings.Contains(detail.Text, "Effective source: global") || strings.Contains(screenButtons(detail), "Use global prompt") {
		t.Fatalf("inherited instructions: %q\n%s", detail.Text, screenButtons(detail))
	}

	tap(t, c, session, VerbPromptText, "di")
	outcome := replyText(t, c, 80, "chat rules")
	chat := strconv.FormatInt(testGroupID, 10)
	store.assertCalls(t, "SetChatField:"+chat+":decision_instructions=chat rules")
	if !strings.Contains(screenButtons(outcome.Render.Built), "↺ Use global prompt") {
		t.Fatalf("buttons:\n%s", screenButtons(outcome.Render.Built))
	}

	tap(t, c, session, VerbPromptRstC, "di")
	tap(t, c, session, VerbConfirmYes)
	store.assertCalls(t,
		"SetChatField:"+chat+":decision_instructions=chat rules",
		"ClearChatField:"+chat+":decision_instructions")
}

func TestSavedDecisionInstructionsAreNotCalledATemplate(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)
	openInstructions(t, c, session)
	tap(t, c, session, VerbPromptText, "di")

	outcome := replyText(t, c, 60, "будь краток")

	if outcome.Render == nil || !strings.Contains(outcome.Render.Built.Text, "Instructions saved.") {
		t.Fatalf("saved notice: %+v", outcome.Render)
	}
	if !strings.Contains(outcome.Render.Built.Text, "Active body: 11 chars") {
		t.Fatalf("the body length must count characters: %q", outcome.Render.Built.Text)
	}
}
