package adminui

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestTextFieldInputButtonNamesWhatItAsksFor(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)
	tap(t, c, session, VerbGlobalSet)

	outcome := tap(t, c, session, VerbField, "lg")
	if buttons := screenButtons(outcome.Render.Built); !strings.Contains(buttons, "✏️ Enter value…") ||
		strings.Contains(buttons, "model ID") {
		t.Fatalf("a plain text field must not ask for a model ID:\n%s", buttons)
	}

	tap(t, c, session, VerbBack)
	outcome = tap(t, c, session, VerbField, "cm")
	if buttons := screenButtons(outcome.Render.Built); !strings.Contains(buttons, "✏️ Enter model ID…") {
		t.Fatalf("a model field must ask for a model ID:\n%s", buttons)
	}
}

func TestRefreshAlwaysRedrawsStatistics(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)
	tap(t, c, session, VerbStats)

	if outcome := tap(t, c, session, VerbStats); outcome.Render == nil {
		t.Fatal("Refresh on statistics must redraw even without a notice to clear")
	}
	tap(t, c, session, VerbToolStats)
	if outcome := tap(t, c, session, VerbToolStats); outcome.Render == nil {
		t.Fatal("Refresh on tool statistics must redraw even without a notice to clear")
	}
}

func TestModelPickerPageNumberIsTextNotAButton(t *testing.T) {
	models := []string{"m01", "m02", "m03", "m04", "m05", "m06", "m07", "m08", "m09"}
	c, _ := newTestController(t, WithModelDiscovery(staticModels(models), nil, nil))
	session := mustOpen(t, c)
	tap(t, c, session, VerbGlobalSet)
	tap(t, c, session, VerbField, "cm")

	outcome := tap(t, c, session, VerbModelList, "cm")
	buttons := screenButtons(outcome.Render.Built)
	if strings.Contains(buttons, "1/2") {
		t.Fatalf("page number must not be a button:\n%s", buttons)
	}
	if !strings.Contains(outcome.Render.Built.Text, "page 1/2") {
		t.Fatalf("page number must be in the text: %q", outcome.Render.Built.Text)
	}
	if !strings.Contains(buttons, "Next ›") {
		t.Fatalf("pagination must use ‹ Prev / Next ›:\n%s", buttons)
	}
}

func TestNoticesCarryTheirKind(t *testing.T) {
	c, _ := newTestController(t, WithModelDiscovery(failingModels{}, nil, nil))
	session := mustOpen(t, c)
	tap(t, c, session, VerbGlobalSet)
	tap(t, c, session, VerbField, "im")

	outcome := tap(t, c, session, VerbValue, "im", "disabled")
	if !strings.HasPrefix(outcome.Render.Built.Text, "✅ Saved.\n") {
		t.Fatalf("a saved value is a success notice: %q", outcome.Render.Built.Text)
	}

	stale, err := c.HandleCallback(context.Background(), testAdminID, 100, EncodeAction(VerbHome, session.Seq+100))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stale.Render.Built.Text, "ℹ️ Menu updated.\n") {
		t.Fatalf("a stale press is information: %q", stale.Render.Built.Text)
	}

	tap(t, c, session, VerbBack)
	tap(t, c, session, VerbField, "cm")
	outcome = tap(t, c, session, VerbModelList, "cm")
	if !strings.HasPrefix(outcome.Render.Built.Text, "⚠️ Backend model list is unavailable") {
		t.Fatalf("a failure is a warning: %q", outcome.Render.Built.Text)
	}
}

type failingModels struct{}

func (failingModels) ListModels(context.Context) ([]string, error) {
	return nil, errors.New("backend down")
}

type staticModels []string

func (m staticModels) ListModels(context.Context) ([]string, error) {
	return append([]string(nil), m...), nil
}
