package adminui

import (
	"context"
	"strings"
	"testing"
)

func rowLabels(row ButtonRow) string {
	labels := make([]string, 0, len(row))
	for _, button := range row {
		labels = append(labels, button.Label)
	}

	return strings.Join(labels, " | ")
}

func lastRow(t *testing.T, screen *Screen) string {
	t.Helper()

	if len(screen.Rows) == 0 {
		t.Fatalf("screen has no buttons: %q", screen.Text)
	}

	return rowLabels(screen.Rows[len(screen.Rows)-1])
}

func TestEveryScreenBelowTheDashboardEndsWithTheSameFooter(t *testing.T) {
	const footer = "‹ Back | ⌂ Home | ✕ Close"
	c, _ := newTestController(t)

	paths := map[string][][]string{
		"catalog":    {{VerbCatalog, "1"}},
		"access":     {{VerbAccess}},
		"prompts":    {{VerbPrompts}},
		"statistics": {{VerbStats}},
		"tool stats": {{VerbStats}, {VerbToolStats}},
		"scope":      {{VerbStats}, {VerbStatsScope}},
	}
	for name, path := range paths {
		session := mustOpen(t, c)
		var outcome Outcome
		for _, step := range path {
			outcome = tap(t, c, session, step[0], step[1:]...)
		}
		if got := lastRow(t, outcome.Render.Built); got != footer {
			t.Errorf("%s: last row %q, want %q", name, got, footer)
		}
		if got := screenButtons(outcome.Render.Built); strings.Count(got, "‹ Back") != 1 {
			t.Errorf("%s: Back must appear once:\n%s", name, got)
		}
	}
}

func TestDashboardAndConfirmationOfferClose(t *testing.T) {
	c, _ := newTestController(t)
	outcome, err := c.OpenDashboard(context.Background(), testAdminID)
	if err != nil {
		t.Fatal(err)
	}
	if got := lastRow(t, outcome.Render.Built); got != "✕ Close" {
		t.Fatalf("dashboard last row %q", got)
	}
	if strings.Contains(screenButtons(outcome.Render.Built), "Refresh") {
		t.Fatalf("dashboard has no Refresh button:\n%s", screenButtons(outcome.Render.Built))
	}

	session := mustOpen(t, c)
	tap(t, c, session, VerbAccess)
	confirm := tap(t, c, session, VerbAccessPol, "allow_all")
	if got := lastRow(t, confirm.Render.Built); got != "✕ Close" {
		t.Fatalf("confirmation last row %q", got)
	}
	if strings.Contains(screenButtons(confirm.Render.Built), "‹ Back") {
		t.Fatal("confirmation offers Confirm/Cancel, not Back")
	}
}

func TestHomeForgetsTheBackHistory(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)
	tap(t, c, session, VerbCatalog, "1")
	tap(t, c, session, VerbChat, "-100200300400")
	tap(t, c, session, VerbHome)

	if len(session.Stack) != 0 || session.Screen.Kind != ScreenDashboard {
		t.Fatalf("home must reset to the dashboard, got %s with %d on the stack", session.Screen.Kind, len(session.Stack))
	}
}

func TestCloseEndsTheSessionAndDeletesItsMessages(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)
	tap(t, c, session, VerbGlobalSet)
	tap(t, c, session, VerbString, "lg")
	armPending(t, c, 555)

	outcome := tap(t, c, session, VerbClose)

	if outcome.CloseMenuMsgID != 100 {
		t.Fatalf("menu message to delete = %d, want 100", outcome.CloseMenuMsgID)
	}
	if len(outcome.DeleteMsgIDs) != 1 || outcome.DeleteMsgIDs[0] != 555 {
		t.Fatalf("pending prompt must be deleted: %v", outcome.DeleteMsgIDs)
	}
	if outcome.Render != nil {
		t.Fatal("a closed menu is not re-rendered")
	}
	if c.manager.Session(testAdminID) != nil {
		t.Fatal("close must remove the session")
	}
	err := c.RecreateMenu(context.Background(), testAdminID, func(*Render, *Session) error {
		t.Fatal("a closed menu must not be re-created")

		return nil
	})
	if err == nil {
		t.Fatal("re-creation after close must report that the session is gone")
	}
}

func TestCloseWorksFromAStaleButtonAndDropsThePicker(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)
	tap(t, c, session, VerbAccess)
	tap(t, c, session, VerbCatalog, "a")

	outcome, err := c.HandleCallback(context.Background(), testAdminID, 100, EncodeAction(VerbClose, session.Seq+7))
	if err != nil {
		t.Fatal(err)
	}
	if outcome.CloseMenuMsgID != 100 || outcome.DropPicker != MsgPickerClosed {
		t.Fatalf("stale close must still close and drop the picker: %+v", outcome)
	}
}

func TestCloseOnAnotherMessageLeavesTheSession(t *testing.T) {
	c, _ := newTestController(t)
	mustOpen(t, c)

	outcome, err := c.HandleCallback(context.Background(), testAdminID, 42, EncodeAction(VerbClose, 1))
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Answer != AnswerMenuGone || c.manager.Session(testAdminID) == nil {
		t.Fatalf("an old menu must not close the current session: %+v", outcome)
	}
}

func TestCloseSessionOnlyRemovesTheCurrentOne(t *testing.T) {
	m := NewManager(nil)
	old := m.Replace(testAdminID, ScreenState{Kind: ScreenDashboard})
	current := m.Replace(testAdminID, ScreenState{Kind: ScreenDashboard})

	if _, ok := m.CloseSession(old); ok {
		t.Fatal("a replaced session cannot be closed")
	}
	if m.Session(testAdminID) != current {
		t.Fatal("the newer session must survive")
	}
	if _, ok := m.CloseSession(current); !ok {
		t.Fatal("the current session must close")
	}
	if m.AdoptMsgID(current, 9) {
		t.Fatal("a closed session must refuse adoption")
	}
}
