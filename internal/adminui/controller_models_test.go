package adminui

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// stubDiscovery serves a fixed model list (or error) for the picker tests.
type stubDiscovery struct {
	models []string
	err    error
	calls  int
}

func (d *stubDiscovery) ListModels(context.Context) ([]string, error) {
	d.calls++

	return d.models, d.err
}

// newDiscoveringController wires a controller with per-feature discovery
// stubs, mirroring the production option wiring.
func newDiscoveringController(t *testing.T, chat, image, systemOne ModelDiscovery) (*Controller, *recordingStore) {
	t.Helper()

	return newTestController(t, WithModelDiscovery(chat, image, systemOne))
}

// toGlobalSettings navigates an open dashboard to the global settings hub.
func toGlobalSettings(t *testing.T, c *Controller, session *Session) {
	t.Helper()

	outcome := tap(t, c, session, VerbGlobalSet)
	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenHub {
		t.Fatalf("global settings tap must render the hub: %+v", outcome.Render)
	}
}

// toFieldEditor navigates to a global field editor and returns its render.
func toFieldEditor(t *testing.T, c *Controller, session *Session, code string) Outcome {
	t.Helper()
	toGlobalSettings(t, c, session)

	outcome := tap(t, c, session, VerbField, code)
	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenFieldEditor {
		t.Fatalf("field tap must open the editor: %+v", outcome.Render)
	}

	return outcome
}

// TestModelPickerFlow pins the index-based picker: the backend list is
// fetched once, cached into the session, rendered as index buttons (model IDs
// overflow callback data), and a pick applies the selected model.
func TestModelPickerFlow(t *testing.T) {
	discovery := &stubDiscovery{models: []string{"zeta-9b", "alpha-70b", "mid-8b"}}
	c, store := newDiscoveringController(t, discovery, discovery, nil)
	session := mustOpen(t, c)

	outcome := toFieldEditor(t, c, session, "cm")
	// The fetch button shows from the start (discovery is wired); model IDs
	// must not render before the list was actually fetched.
	before := screenButtons(outcome.Render.Built) + "\n" + outcome.Render.Built.Text
	if strings.Contains(before, "alpha-70b") {
		t.Fatalf("model buttons must only appear after a fetch, got %q", before)
	}

	outcome = tap(t, c, session, VerbModelList, "cm")
	if discovery.calls != 1 {
		t.Fatalf("expected exactly one discovery call, got %d", discovery.calls)
	}
	built := outcome.Render.Built
	buttons := screenButtons(built)
	for _, model := range []string{"alpha-70b", "mid-8b", "zeta-9b"} {
		if !strings.Contains(buttons, model) {
			t.Fatalf("sorted list must show %q, got %q", model, buttons)
		}
	}
	if !strings.Contains(built.Text, "filtered by what the backend advertises") {
		t.Fatalf("picker must say what the list is filtered by: %q", built.Text)
	}
	if !strings.Contains(screenButtons(built), "✏️ Enter model ID…") {
		t.Fatalf("manual entry must stay available: %q", screenButtons(built))
	}

	// The second-sorted model (index 0) applies on pick.
	outcome = tap(t, c, session, VerbModelPick, "cm", "0")
	if outcome.Render.Screen.Kind != ScreenFieldEditor {
		t.Fatalf("pick must stay on the editor: %+v", outcome.Render.Screen)
	}
	if !strings.Contains(outcome.Render.Built.Text, "Saved.") {
		t.Fatalf("pick must acknowledge: %q", outcome.Render.Built.Text)
	}
	store.assertCalls(t, "SetGlobalField:chat_model=alpha-70b")

	// The cache survives the pick: another pick needs no second fetch.
	outcome = tap(t, c, session, VerbModelPick, "cm", "2")
	store.assertCalls(t, "SetGlobalField:chat_model=alpha-70b", "SetGlobalField:chat_model=zeta-9b")
	if discovery.calls != 1 {
		t.Fatalf("cached list must not refetch, got %d calls", discovery.calls)
	}
}

// TestImageGenerationModelPicker pins that the image generation field lists
// from its own provider, and from no other one.
func TestImageGenerationModelPicker(t *testing.T) {
	other := &stubDiscovery{models: []string{"chat-only"}}
	imageGen := &stubDiscovery{models: []string{"flux"}}
	c, store := newTestController(t,
		WithModelDiscovery(other, other, other),
		WithImageGenerationDiscovery(imageGen),
	)
	session := mustOpen(t, c)

	toFieldEditor(t, c, session, "gm")
	outcome := tap(t, c, session, VerbModelList, "gm")
	if buttons := screenButtons(outcome.Render.Built); !strings.Contains(buttons, "flux") {
		t.Fatalf("expected the image generation list, got %q", buttons)
	}
	if other.calls != 0 || imageGen.calls != 1 {
		t.Fatalf("calls: other=%d imageGen=%d", other.calls, imageGen.calls)
	}

	tap(t, c, session, VerbModelPick, "gm", "0")
	store.assertCalls(t, "SetGlobalField:image_generation_model=flux")
}

// TestModelPickerNoSuitableModels covers a list that capability filtering left
// empty: a notice, with manual entry intact.
func TestModelPickerNoSuitableModels(t *testing.T) {
	discovery := &stubDiscovery{}
	c, store := newDiscoveringController(t, discovery, discovery, discovery)
	session := mustOpen(t, c)

	toFieldEditor(t, c, session, "cm")
	outcome := tap(t, c, session, VerbModelList, "cm")
	if !strings.Contains(outcome.Render.Built.Text, "lists no suitable models") {
		t.Fatalf("expected the empty-list notice: %q", outcome.Render.Built.Text)
	}
	if !strings.Contains(screenButtons(outcome.Render.Built), "✏️ Enter model ID…") {
		t.Fatalf("manual entry must stay available: %q", screenButtons(outcome.Render.Built))
	}
	if len(store.writeCalls()) != 0 {
		t.Fatalf("no store writes expected, got %v", store.writeCalls())
	}
}

// TestModelPickerOutOfBoundIndexRejected pins that only cached indices
// apply: a stale or forged index never writes.
func TestModelPickerOutOfBoundIndexRejected(t *testing.T) {
	discovery := &stubDiscovery{models: []string{"alpha-70b"}}
	c, store := newDiscoveringController(t, discovery, discovery, discovery)
	session := mustOpen(t, c)

	toFieldEditor(t, c, session, "so")
	tap(t, c, session, VerbModelList, "so")

	outcome := tap(t, c, session, VerbModelPick, "so", "5")
	if outcome.Answer != AnswerUnknown {
		t.Fatalf("out-of-bound index must map to unknown action, got %q", outcome.Answer)
	}
	if len(store.writeCalls()) != 0 {
		t.Fatalf("no store write may happen, got %v", store.writeCalls())
	}

	outcome = tap(t, c, session, VerbModelPick, "so", "-1")
	if outcome.Answer != AnswerUnknown {
		t.Fatalf("negative index must map to unknown action, got %q", outcome.Answer)
	}
}

// TestModelPickerDiscoveryUnavailableAndFailing covers the two degradation
// paths: no provider wired, and a failing provider. Both are notices on the
// editor with manual entry intact — never error screens, never writes.
func TestModelPickerDiscoveryUnavailableAndFailing(t *testing.T) {
	t.Run("no provider wired", func(t *testing.T) {
		c, store := newTestController(t)
		session := mustOpen(t, c)

		outcome := toFieldEditor(t, c, session, "iv")
		if strings.Contains(screenButtons(outcome.Render.Built), "Backend models") {
			t.Fatalf("no provider means no picker button: %q", screenButtons(outcome.Render.Built))
		}

		outcome = tap(t, c, session, VerbModelList, "iv")
		if !strings.Contains(outcome.Render.Built.Text, "No backend list available") {
			t.Fatalf("expected unavailability notice: %q", outcome.Render.Built.Text)
		}
		if len(store.writeCalls()) != 0 {
			t.Fatalf("no store writes expected, got %v", store.writeCalls())
		}
	})

	t.Run("provider fails", func(t *testing.T) {
		discovery := &stubDiscovery{err: errors.New("backend down")}
		c, store := newDiscoveringController(t, discovery, discovery, discovery)
		session := mustOpen(t, c)

		toFieldEditor(t, c, session, "cm")
		outcome := tap(t, c, session, VerbModelList, "cm")
		if !strings.Contains(outcome.Render.Built.Text, "unavailable") {
			t.Fatalf("expected failure notice: %q", outcome.Render.Built.Text)
		}
		if strings.Contains(outcome.Render.Built.Text, "backend down") {
			t.Fatalf("transport detail must never reach the screen: %q", outcome.Render.Built.Text)
		}
		if len(store.writeCalls()) != 0 {
			t.Fatalf("no store writes expected, got %v", store.writeCalls())
		}
	})
}

// TestModelPickerPagination pins index-stable paging: page 2 buttons carry
// absolute list indices, so a pick applies the right model regardless of the
// page shown.
func TestModelPickerPagination(t *testing.T) {
	models := make([]string, 0, 20)
	for i := range 20 {
		models = append(models, fmt.Sprintf("model-%02d", i))
	}
	discovery := &stubDiscovery{models: models}
	c, _ := newDiscoveringController(t, discovery, discovery, discovery)
	session := mustOpen(t, c)

	toFieldEditor(t, c, session, "sm")
	tap(t, c, session, VerbModelList, "sm")

	outcome := tap(t, c, session, VerbModelPage, "2")
	labels := screenButtons(outcome.Render.Built)
	if !strings.Contains(outcome.Render.Built.Text, "page 2/3") {
		t.Fatalf("expected a 3-page pager, got %q", outcome.Render.Built.Text)
	}
	// sorted list is model-00..model-19; page 2 shows model-08..model-15
	for _, want := range []string{"model-08", "model-15"} {
		if !strings.Contains(labels, want) {
			t.Fatalf("page 2 must show %q, got %q", want, labels)
		}
	}
	if strings.Contains(labels, "model-00") {
		t.Fatalf("page 1 models must not leak onto page 2: %q", labels)
	}

	// Picking the first button of page 2 applies absolute index 8.
	outcome = tap(t, c, session, VerbModelPick, "sm", "8")
	if outcome.Answer == AnswerUnknown {
		t.Fatalf("in-range page-2 pick must apply")
	}
}

// TestChatScopeModelPicker pins the chat override path: the picker on a chat
// field editor writes the chat override, not a global value.
func TestChatScopeModelPicker(t *testing.T) {
	discovery := &stubDiscovery{models: []string{"julia-1", "laya"}}
	c, store := newDiscoveringController(t, discovery, discovery, discovery)
	session := mustOpen(t, c)

	tap(t, c, session, VerbCatalog, "1")
	tap(t, c, session, VerbChat, strconv.FormatInt(testGroupID, 10))
	outcome := tap(t, c, session, VerbField, "so")
	if outcome.Render.Screen.Kind != ScreenFieldEditor {
		t.Fatalf("field tap must open the editor: %+v", outcome.Render)
	}

	tap(t, c, session, VerbModelList, "so")
	outcome = tap(t, c, session, VerbModelPick, "so", "1")
	if outcome.Answer == AnswerUnknown {
		t.Fatalf("chat-scope pick must apply")
	}
	store.assertCalls(t, "SetChatField:"+strconv.FormatInt(testGroupID, 10)+":systemone_model=laya")
}

// TestClearGlobalModelSemantics pins the two clear verb labels and effects:
// the chat model clears to unset (no replies until one is selected), the
// System One model clears the global default with per-chat overrides
// surviving.
func TestClearGlobalModelSemantics(t *testing.T) {
	discovery := &stubDiscovery{models: []string{"gemma4"}}
	c, store := newDiscoveringController(t, discovery, discovery, discovery)
	store.global.ChatModel = "gemma4:e4b" // seeded, not a recorded write
	store.global.SystemOneModel = "laya"
	session := mustOpen(t, c)

	outcome := toFieldEditor(t, c, session, "cm")
	if !strings.Contains(screenButtons(outcome.Render.Built), "✕ Clear") {
		t.Fatalf("generation model editor must offer the clear: %q", screenButtons(outcome.Render.Built))
	}

	outcome = tap(t, c, session, VerbClearGlobal, "cm")
	if !strings.Contains(outcome.Render.Built.Text, "Cleared. The bot cannot reply until a chat model is selected.") {
		t.Fatalf("reset notice unexpected: %q", outcome.Render.Built.Text)
	}
	if store.global.ChatModel != "" {
		t.Fatalf("generation model must clear to empty, got %q", store.global.ChatModel)
	}

	// Navigate to the SO model editor and clear there.
	tap(t, c, session, VerbBack)
	outcome = tap(t, c, session, VerbField, "so")
	if !strings.Contains(screenButtons(outcome.Render.Built), "↺ Reset to default (unconfigured)") {
		t.Fatalf("SO editor must offer the distinct clear label: %q", screenButtons(outcome.Render.Built))
	}
	outcome = tap(t, c, session, VerbClearGlobal, "so")
	if !strings.Contains(outcome.Render.Built.Text, "chats with explicit overrides keep theirs") {
		t.Fatalf("SO clear notice unexpected: %q", outcome.Render.Built.Text)
	}
	if store.global.SystemOneModel != "" {
		t.Fatalf("SO model must clear to empty, got %q", store.global.SystemOneModel)
	}

	// An unset model offers no clear button.
	builtCM := toFieldEditor(t, c, session, "cm").Render.Built
	if strings.Contains(screenButtons(builtCM), "✕ Clear") {
		t.Fatalf("unset model must not offer a clear, got %q", screenButtons(builtCM))
	}
	builtSO := tap(t, c, session, VerbField, "so").Render.Built
	if strings.Contains(screenButtons(builtSO), "↺ Reset to default (unconfigured)") {
		t.Fatalf("unset SO model must not offer a clear, got %q", screenButtons(builtSO))
	}
}

// TestGlobalProfileChangeRequiresConfirmation pins the scope confirmation:
// enabling an interactive profile as the global default needs an explicit
// confirm naming the inheriting-chat count, and nothing is written before it.
func TestGlobalProfileChangeRequiresConfirmation(t *testing.T) {
	c, store := newTestController(t)
	session := mustOpen(t, c)

	outcome := toFieldEditor(t, c, session, "ip")
	if !strings.Contains(outcome.Render.Built.Text, "Effective: Non-interactive") {
		t.Fatalf("editor must show the effective profile: %q", outcome.Render.Built.Text)
	}

	// Enabling a talk profile goes through confirmation; no write yet.
	outcome = tap(t, c, session, VerbValue, "ip", string(adminconfig.ProfileTalkLow))
	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenConfirm {
		t.Fatalf("global enable must show the confirm screen: %+v", outcome.Render)
	}
	if !strings.Contains(outcome.Render.Built.Text, "1 chat(s)") {
		t.Fatalf("confirmation must name the inheriting-chat count: %q", outcome.Render.Built.Text)
	}
	if len(store.writeCalls()) != 0 {
		t.Fatalf("no store write before confirmation, got %v", store.writeCalls())
	}

	// Cancelling keeps the default untouched.
	outcome = tap(t, c, session, VerbConfirmNo)
	if len(store.writeCalls()) != 0 {
		t.Fatalf("cancel must not write, got %v", store.writeCalls())
	}

	// Re-do it and confirm: the write happens now.
	tap(t, c, session, VerbValue, "ip", string(adminconfig.ProfileTalkLow))
	outcome = tap(t, c, session, VerbConfirmYes)
	if !strings.Contains(outcome.Render.Built.Text, "Talk (low)") {
		t.Fatalf("editor must reflect the new default: %q", outcome.Render.Built.Text)
	}
	store.assertCalls(t, "SetGlobalField:default_interaction_profile=talk_low")
}

// TestGlobalProfileToNonInteractiveAppliesDirectly pins that returning to
// the non-interactive default is a direct set without confirmation.
func TestGlobalProfileToNonInteractiveAppliesDirectly(t *testing.T) {
	c, store := newTestController(t)
	store.global.DefaultInteractionProfile = adminconfig.ProfileTalkHigh // seeded, not a recorded write
	session := mustOpen(t, c)

	toFieldEditor(t, c, session, "ip")

	outcome := tap(t, c, session, VerbValue, "ip", string(adminconfig.ProfileNonInteractive))
	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenFieldEditor {
		t.Fatalf("disabling must apply directly in the editor: %+v", outcome.Render)
	}
	store.assertCalls(t, "SetGlobalField:default_interaction_profile=non_interactive")
}

// TestChatProfileChangeAppliesDirectly pins that per-chat profile changes
// need no confirmation and write the chat override.
func TestChatProfileChangeAppliesDirectly(t *testing.T) {
	c, store := newTestController(t)
	session := mustOpen(t, c)

	tap(t, c, session, VerbCatalog, "1")
	tap(t, c, session, VerbChat, strconv.FormatInt(testGroupID, 10))
	tap(t, c, session, VerbField, "ip")

	outcome := tap(t, c, session, VerbValue, "ip", string(adminconfig.ProfileReactionsHigh))
	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenFieldEditor {
		t.Fatalf("chat profile change must apply in the editor without confirmation: %+v", outcome.Render)
	}
	if strings.Contains(outcome.Render.Built.Text, "Confirm") {
		t.Fatalf("no confirmation may appear for chat scope: %q", outcome.Render.Built.Text)
	}
	store.assertCalls(t, "SetChatField:"+strconv.FormatInt(testGroupID, 10)+":interaction_profile=reactions_high")
	if !strings.Contains(outcome.Render.Built.Text, "Reactions (high) (chat override)") {
		t.Fatalf("editor must flag the chat override: %q", outcome.Render.Built.Text)
	}
}

// TestInteractivitySectionWithDiscovery pins the configured-backend path: the
// decision model editor opens from the section and Back returns there.
func TestInteractivitySectionWithDiscovery(t *testing.T) {
	discovery := &stubDiscovery{models: []string{"laya"}}
	c, store := newDiscoveringController(t, discovery, discovery, discovery)
	session := mustOpen(t, c)

	toGlobalSettings(t, c, session)
	tap(t, c, session, VerbSection, "ia")
	outcome := tap(t, c, session, VerbField, "so")
	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenFieldEditor {
		t.Fatalf("model editor must open from the section: %+v", outcome.Render)
	}
	tap(t, c, session, VerbModelList, "so")
	tap(t, c, session, VerbModelPick, "so", "0")
	store.assertCalls(t, "SetGlobalField:systemone_model=laya")

	section := requireSection(t, tap(t, c, session, VerbBack), "ia")
	if !strings.Contains(screenButtons(section), "laya ›") {
		t.Fatalf("section must show the decision model:\n%s", screenButtons(section))
	}
}

// TestMultilineInstructionsInput pins the multi-line input: line breaks are
// stored as sent.
func TestMultilineInstructionsInput(t *testing.T) {
	c, store := newTestController(t)
	session := mustOpen(t, c)
	openInstructions(t, c, session)

	tap(t, c, session, VerbPromptText, "di")
	replyText(t, c, 555, "Engage with programming topics.\nStay polite.")

	if len(store.writeCalls()) != 1 {
		t.Fatalf("expected exactly one store write, got %v", store.writeCalls())
	}
	if store.global.DecisionInstructions != "Engage with programming topics.\nStay polite." {
		t.Fatalf("instructions must store verbatim, got %q", store.global.DecisionInstructions)
	}
}
