package adminui

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/interactivity"
	"telegram-ollama-reply-bot/internal/persistence/sqlite"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/statistics/pngreport"
)

// profileEnv is a controller over a real store and catalog, so a custom
// profile exists the way it does in production: created through the service,
// which reloads the catalog.
type profileEnv struct {
	c       *Controller
	service *adminconfig.Service
	store   *sqlite.Store
}

// newProfileEnv wires the label catalog process-wide, so the tests using it
// do not run in parallel.
func newProfileEnv(t *testing.T, opts ...ControllerOption) *profileEnv {
	t.Helper()

	ctx := context.Background()
	store, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "bot.sqlite"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.UpsertChatCatalog(ctx, adminconfig.ChatCatalogEntry{ChatID: testGroupID, ChatType: "supergroup", Title: "Group Foo"}); err != nil {
		t.Fatalf("catalog chat: %v", err)
	}

	service := adminconfig.NewService(store, adminconfig.BuiltinTemplates{adminconfig.PromptFeatureChat: "builtin chat"}, nil)
	service.SetBuiltinProfileSource(interactivity.BuiltinProfileDefinition)

	catalog := interactivity.NewCatalog(store, nil)
	service.OnProfilesChanged(catalog.Reload)
	adminconfig.RegisterProfileCatalog(catalog)
	t.Cleanup(func() { adminconfig.RegisterProfileCatalog(nil) })

	c := NewController(NewManager(nil), service, []int64{testAdminID}, statistics.NewCollector(statistics.Config{}), append([]ControllerOption{WithProfileCatalog(catalog)}, opts...)...)

	return &profileEnv{c: c, service: service, store: store}
}

func (e *profileEnv) create(t *testing.T, name string) adminconfig.CustomProfile {
	t.Helper()

	profile, err := e.service.CreateProfile(context.Background(), adminconfig.ProfileTalkLow, name, testAdminID)
	if err != nil {
		t.Fatalf("create %q: %v", name, err)
	}

	return profile
}

// createInert creates a custom profile with both actions off.
func (e *profileEnv) createInert(t *testing.T, name string) adminconfig.CustomProfile {
	t.Helper()

	profile := e.create(t, name)
	profile.AllowReact, profile.AllowReply = false, false

	updated, err := e.service.UpdateProfile(context.Background(), profile, profile.Revision, testAdminID)
	if err != nil {
		t.Fatalf("update %q: %v", name, err)
	}

	return updated
}

func (e *profileEnv) chatProfile(t *testing.T) string {
	t.Helper()

	settings, _, err := e.store.GetChatSettings(context.Background(), testGroupID)
	if err != nil {
		t.Fatal(err)
	}

	return string(settings.InteractionProfile)
}

func (e *profileEnv) globalProfile(t *testing.T) string {
	t.Helper()

	settings, err := e.store.GetGlobalSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	return string(settings.DefaultInteractionProfile)
}

func (e *profileEnv) openChatEditor(t *testing.T, session *Session) *Screen {
	t.Helper()

	tap(t, e.c, session, VerbCatalog, "1")
	tap(t, e.c, session, VerbChat, strconv.FormatInt(testGroupID, 10))

	return tap(t, e.c, session, VerbField, "ip").Render.Built
}

func (e *profileEnv) openGlobalEditor(t *testing.T, session *Session) *Screen {
	t.Helper()

	tap(t, e.c, session, VerbGlobalSet)

	return tap(t, e.c, session, VerbField, "ip").Render.Built
}

// buttonNamed returns the button whose label contains the text.
func buttonNamed(t *testing.T, screen *Screen, text string) Button {
	t.Helper()

	for _, row := range screen.Rows {
		for _, button := range row {
			if strings.Contains(button.Label, text) {
				return button
			}
		}
	}

	t.Fatalf("no button %q:\n%s", text, screenButtons(screen))

	return Button{}
}

// pickArgs decodes the profile-pick button of the named profile into its
// arguments (field code, index).
func pickArgs(t *testing.T, screen *Screen, name string) []string {
	t.Helper()

	button := buttonNamed(t, screen, name)
	action, err := DecodeAction(button.Data)
	if err != nil || action.Verb != VerbProfilePick {
		t.Fatalf("%q is not a profile pick button: %q (%v)", name, button.Data, err)
	}

	return action.Args
}

func TestProfilePickerListsCustomProfilesAfterTheBuiltinsWithoutTheirIDs(t *testing.T) {
	env := newProfileEnv(t)
	zebra := env.create(t, "Zebra")
	alpha := env.create(t, "alpha")
	session := mustOpen(t, env.c)

	screen := env.openChatEditor(t, session)
	labels := strings.Split(screenButtons(screen), "\n")

	order := map[string]int{}
	for i, label := range labels {
		order[label] = i
	}
	builtIn := order["○ Talk (high)"]
	if builtIn == 0 || order["○ alpha"] <= builtIn || order["○ Zebra"] <= order["○ alpha"] {
		t.Fatalf("built-ins, then custom profiles by name expected:\n%s", screenButtons(screen))
	}

	for _, row := range screen.Rows {
		for _, button := range row {
			if strings.Contains(button.Data, "custom:") || strings.Contains(button.Data, string(zebra.ID)) || strings.Contains(button.Data, string(alpha.ID)) {
				t.Fatalf("a callback carries a custom profile ID: %q", button.Data)
			}
			if len(button.Data) > MaxCallbackBytes {
				t.Fatalf("callback %q is %d bytes", button.Data, len(button.Data))
			}
		}
	}

	// Index 0 is the first custom profile by name.
	if args := pickArgs(t, screen, "alpha"); args[0] != "ip" || args[1] != "0" {
		t.Fatalf("alpha pick args = %v", args)
	}
	if args := pickArgs(t, screen, "Zebra"); args[1] != "1" {
		t.Fatalf("Zebra pick args = %v", args)
	}
}

func TestProfilePickerAssignsACustomProfileByIndex(t *testing.T) {
	env := newProfileEnv(t)
	profile := env.create(t, "Lively")
	session := mustOpen(t, env.c)

	screen := env.openChatEditor(t, session)
	args := pickArgs(t, screen, "Lively")

	outcome := tap(t, env.c, session, VerbProfilePick, args...)
	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenFieldEditor {
		t.Fatalf("a chat pick must apply in the editor: %+v", outcome.Render)
	}
	if got := env.chatProfile(t); got != string(profile.ID) {
		t.Fatalf("stored chat profile = %q, want %q", got, profile.ID)
	}

	text := outcome.Render.Built.Text
	if !strings.Contains(text, "Effective: Lively (chat override)") || !strings.HasPrefix(text, "✅ Saved.") {
		t.Fatalf("editor text: %q", text)
	}
	if !strings.Contains(screenButtons(outcome.Render.Built), "● Lively") {
		t.Fatalf("the chosen custom profile is not marked:\n%s", screenButtons(outcome.Render.Built))
	}
}

func TestProfilePickerGlobalPickOfAnActiveProfileNeedsConfirmation(t *testing.T) {
	env := newProfileEnv(t)
	profile := env.create(t, "Lively")
	session := mustOpen(t, env.c)

	screen := env.openGlobalEditor(t, session)
	outcome := tap(t, env.c, session, VerbProfilePick, pickArgs(t, screen, "Lively")...)

	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenConfirm {
		t.Fatalf("a global pick of an interactive profile must confirm: %+v", outcome.Render)
	}
	if !strings.Contains(outcome.Render.Built.Text, "Set Lively as the global default") {
		t.Fatalf("confirmation text: %q", outcome.Render.Built.Text)
	}
	if got := env.globalProfile(t); got == string(profile.ID) {
		t.Fatal("the default changed before the confirmation")
	}

	outcome = tap(t, env.c, session, VerbConfirmYes)
	if got := env.globalProfile(t); got != string(profile.ID) {
		t.Fatalf("stored default = %q, want %q", got, profile.ID)
	}
	if !strings.Contains(outcome.Render.Built.Text, "Default interaction profile set to Lively.") {
		t.Fatalf("notice: %q", outcome.Render.Built.Text)
	}
}

func TestProfilePickerGlobalPickOfAnInertProfileAppliesDirectly(t *testing.T) {
	env := newProfileEnv(t)
	profile := env.createInert(t, "Silent")
	session := mustOpen(t, env.c)

	screen := env.openGlobalEditor(t, session)
	outcome := tap(t, env.c, session, VerbProfilePick, pickArgs(t, screen, "Silent")...)

	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenFieldEditor {
		t.Fatalf("an inert profile enables nothing and needs no confirmation: %+v", outcome.Render)
	}
	if got := env.globalProfile(t); got != string(profile.ID) {
		t.Fatalf("stored default = %q, want %q", got, profile.ID)
	}
}

func TestProfilePickDeletedAfterTheEditorOpenedAnswersAndRedraws(t *testing.T) {
	env := newProfileEnv(t)
	doomed := env.create(t, "Doomed")
	kept := env.create(t, "Kept")
	session := mustOpen(t, env.c)

	screen := env.openChatEditor(t, session)
	doomedArgs := pickArgs(t, screen, "Doomed")

	if err := env.service.DeleteProfile(context.Background(), doomed.ID, testAdminID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	outcome := tap(t, env.c, session, VerbProfilePick, doomedArgs...)
	if outcome.Answer != "This profile no longer exists" {
		t.Fatalf("answer = %q", outcome.Answer)
	}
	if outcome.Render == nil || strings.Contains(screenButtons(outcome.Render.Built), "Doomed") {
		t.Fatalf("the picker was not redrawn without the deleted profile: %+v", outcome.Render)
	}
	if got := env.chatProfile(t); got != "" {
		t.Fatalf("a deleted profile was assigned: %q", got)
	}

	// The re-snapshot renumbered the survivors; their fresh buttons work.
	redrawn := outcome.Render.Built
	if args := pickArgs(t, redrawn, "Kept"); args[1] != "0" {
		t.Fatalf("Kept pick args after the redraw = %v", args)
	}
	tap(t, env.c, session, VerbProfilePick, pickArgs(t, redrawn, "Kept")...)
	if got := env.chatProfile(t); got != string(kept.ID) {
		t.Fatalf("stored chat profile = %q, want %q", got, kept.ID)
	}
}

func TestProfilePickIndexKeepsMeaningWhenAnotherProfileIsDeleted(t *testing.T) {
	env := newProfileEnv(t)
	first := env.create(t, "Alpha")
	second := env.create(t, "Beta")
	session := mustOpen(t, env.c)

	screen := env.openChatEditor(t, session)
	betaArgs := pickArgs(t, screen, "Beta") // index 1 of the snapshot

	if err := env.service.DeleteProfile(context.Background(), first.ID, testAdminID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	// The old keyboard is still on screen: index 1 is Beta, not whatever sits
	// at index 1 of the catalog now (nothing).
	tap(t, env.c, session, VerbProfilePick, betaArgs...)
	if got := env.chatProfile(t); got != string(second.ID) {
		t.Fatalf("stored chat profile = %q, want %q", got, second.ID)
	}
}

func TestProfileConfirmationFindsTheProfileGone(t *testing.T) {
	env := newProfileEnv(t)
	doomed := env.create(t, "Doomed")
	session := mustOpen(t, env.c)

	screen := env.openGlobalEditor(t, session)
	tap(t, env.c, session, VerbProfilePick, pickArgs(t, screen, "Doomed")...)

	if err := env.service.DeleteProfile(context.Background(), doomed.ID, testAdminID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	outcome := tap(t, env.c, session, VerbConfirmYes)
	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenFieldEditor {
		t.Fatalf("the editor must come back: %+v", outcome.Render)
	}
	if !strings.Contains(outcome.Render.Built.Text, "This profile no longer exists") {
		t.Fatalf("notice: %q", outcome.Render.Built.Text)
	}
	if strings.Contains(screenButtons(outcome.Render.Built), "Doomed") {
		t.Fatalf("the picker still lists the deleted profile:\n%s", screenButtons(outcome.Render.Built))
	}
	if got := env.globalProfile(t); got == string(doomed.ID) {
		t.Fatal("a deleted profile became the default")
	}
}

// The catalog is a cache: a profile deleted behind its back (here straight in
// the store) still resolves, and the write finds the profile missing. That is
// the same stale path as a catalog miss, not an error.
func TestProfilePickWhoseWriteFindsTheProfileMissingTakesTheStalePath(t *testing.T) {
	env := newProfileEnv(t)
	doomed := env.create(t, "Doomed")
	session := mustOpen(t, env.c)

	screen := env.openChatEditor(t, session)
	args := pickArgs(t, screen, "Doomed")

	if err := env.store.DeleteCustomProfile(context.Background(), doomed.ID); err != nil {
		t.Fatalf("delete behind the catalog: %v", err)
	}

	outcome := tap(t, env.c, session, VerbProfilePick, args...)
	if outcome.Answer != "This profile no longer exists" || outcome.Render == nil {
		t.Fatalf("answer = %q, render = %+v", outcome.Answer, outcome.Render)
	}
	if got := env.chatProfile(t); got != "" {
		t.Fatalf("a deleted profile was assigned: %q", got)
	}
}

func TestProfileConfirmationWhoseWriteFindsTheProfileMissingTakesTheStalePath(t *testing.T) {
	env := newProfileEnv(t)
	doomed := env.create(t, "Doomed")
	session := mustOpen(t, env.c)

	screen := env.openGlobalEditor(t, session)
	tap(t, env.c, session, VerbProfilePick, pickArgs(t, screen, "Doomed")...)

	if err := env.store.DeleteCustomProfile(context.Background(), doomed.ID); err != nil {
		t.Fatalf("delete behind the catalog: %v", err)
	}

	outcome := tap(t, env.c, session, VerbConfirmYes)
	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenFieldEditor ||
		!strings.Contains(outcome.Render.Built.Text, "This profile no longer exists") {
		t.Fatalf("the editor must come back with the stale notice: %+v", outcome.Render)
	}
	if got := env.globalProfile(t); got == string(doomed.ID) {
		t.Fatal("a deleted profile became the default")
	}
}

// A profile that both actions were turned off for between the confirmation and
// the Yes is applied: an inert default enables nothing.
func TestProfileConfirmationAppliesAProfileMadeInertMeanwhile(t *testing.T) {
	env := newProfileEnv(t)
	profile := env.create(t, "Lively")
	session := mustOpen(t, env.c)

	screen := env.openGlobalEditor(t, session)
	tap(t, env.c, session, VerbProfilePick, pickArgs(t, screen, "Lively")...)

	inert := profile
	inert.AllowReact, inert.AllowReply = false, false
	if _, err := env.service.UpdateProfile(context.Background(), inert, profile.Revision, testAdminID); err != nil {
		t.Fatalf("make inert: %v", err)
	}

	outcome := tap(t, env.c, session, VerbConfirmYes)
	if got := env.globalProfile(t); got != string(profile.ID) {
		t.Fatalf("stored default = %q, want %q", got, profile.ID)
	}
	if outcome.Render == nil || !strings.Contains(outcome.Render.Built.Text, "Default interaction profile set to Lively.") {
		t.Fatalf("notice: %+v", outcome.Render)
	}
}

func TestProfilePickRejectsMalformedArguments(t *testing.T) {
	env := newProfileEnv(t)
	env.create(t, "Lively")
	session := mustOpen(t, env.c)
	env.openChatEditor(t, session)

	for name, args := range map[string][]string{
		"index out of range": {"ip", "5"},
		"negative index":     {"ip", "-1"},
		"not a number":       {"ip", "x"},
		"too few args":       {"ip"},
		"not a profile":      {"im", "0"},
		"global code":        {"dp", "0"},
	} {
		if outcome := tap(t, env.c, session, VerbProfilePick, args...); outcome.Answer != AnswerUnknown {
			t.Errorf("%s: answer %q, want %q", name, outcome.Answer, AnswerUnknown)
		}
	}
	if got := env.chatProfile(t); got != "" {
		t.Fatalf("a malformed pick stored %q", got)
	}
}

func TestProfilePickerOffersBuiltinsOnlyWithoutACatalog(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)

	tap(t, c, session, VerbGlobalSet)
	screen := tap(t, c, session, VerbField, "ip").Render.Built
	if strings.Contains(screenButtons(screen), "custom") {
		t.Fatalf("custom profiles without a catalog:\n%s", screenButtons(screen))
	}
	if outcome := tap(t, c, session, VerbProfilePick, "ip", "0"); outcome.Answer != AnswerUnknown {
		t.Fatalf("a pick without a snapshot answered %q", outcome.Answer)
	}
}

func TestProfilePickerCapsTheListAndPointsToTheWebAdmin(t *testing.T) {
	env := newProfileEnv(t)
	for i := range maxPickerProfiles + 3 {
		env.create(t, fmt.Sprintf("Profile %02d", i))
	}
	session := mustOpen(t, env.c)

	screen := env.openChatEditor(t, session)
	picks := 0
	for _, row := range screen.Rows {
		for _, button := range row {
			if strings.HasPrefix(button.Data, "a:"+VerbProfilePick+":") {
				picks++
			}
		}
	}
	if picks != maxPickerProfiles {
		t.Fatalf("%d profile buttons, want %d", picks, maxPickerProfiles)
	}
	if !strings.Contains(screen.Text, "3 more custom profile(s) are available in the web admin.") {
		t.Fatalf("editor text: %q", screen.Text)
	}
}

func TestProfileEnablesParticipation(t *testing.T) {
	env := newProfileEnv(t)
	active := env.create(t, "Active")
	inert := env.createInert(t, "Inert")

	for id, want := range map[adminconfig.InteractionProfile]bool{
		adminconfig.ProfileNonInteractive: false,
		adminconfig.ProfileTalkLow:        true,
		active.ID:                         true,
		inert.ID:                          false,
		"custom:00000000":                 true, // unknown: the service refuses it
	} {
		if got := env.c.profileEnablesParticipation(id); got != want {
			t.Errorf("profileEnablesParticipation(%q) = %v, want %v", id, got, want)
		}
	}
}

// The profile pick verb is part of the callback protocol: the worst case fits
// the limit, and the verb is known to the decoder.
func TestProfilePickCallbackFitsTheLimit(t *testing.T) {
	data := EncodeAction(VerbProfilePick, 4294967295, "ip", strconv.Itoa(maxPickerProfiles))
	if len(data) > MaxCallbackBytes {
		t.Fatalf("%q is %d bytes", data, len(data))
	}

	action, err := DecodeAction(data)
	if err != nil || action.Verb != VerbProfilePick || len(action.Args) != 2 {
		t.Fatalf("decode %q: %+v, %v", data, action, err)
	}
}

// The menu's own statistics cycle stays on the built-ins, but a profile filter
// that names a custom profile (any other front end of the same state) resolves
// through the catalog: its thresholds mark the report, its name labels it, and
// a deleted one reads "Deleted profile" without markers.
func TestStatsExportResolvesCustomProfilesThroughTheCatalog(t *testing.T) {
	var captured []pngreport.Report
	env := newProfileEnv(t, WithStatsReport(captureStatsRenderer(&captured, nil)))
	profile := env.create(t, "Lively")
	seedInteraction(t, env.c, testGroupID, "m1")

	session, _ := openStats(t, env.c)
	setFilter := func(id string) {
		session.mu.Lock()
		session.Screen.StatsProfile = id
		session.mu.Unlock()
	}

	setFilter(string(profile.ID))
	tap(t, env.c, session, VerbStatsExport)
	if len(captured) != 1 || captured[0].Annotations == nil {
		t.Fatalf("a custom profile export must carry annotations: %+v", captured)
	}
	if got := captured[0].Annotations; got.ProfileID != string(profile.ID) || got.ReactionThreshold != profile.ReactionThreshold || got.ReplyThreshold != profile.ReplyThreshold {
		t.Fatalf("annotations %+v do not match the profile %+v", *got, profile)
	}
	if captured[0].ProfileLabel != "Lively" {
		t.Fatalf("profile label = %q", captured[0].ProfileLabel)
	}

	if err := env.service.DeleteProfile(context.Background(), profile.ID, testAdminID); err != nil {
		t.Fatal(err)
	}
	captured = nil
	tap(t, env.c, session, VerbStatsExport)
	if len(captured) != 1 || captured[0].Annotations != nil || captured[0].ProfileLabel != adminconfig.DeletedProfileLabel {
		t.Fatalf("a deleted profile must read %q and carry no markers: %+v", adminconfig.DeletedProfileLabel, captured)
	}
}
