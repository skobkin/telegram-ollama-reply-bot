package sqlite

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/audit"
	"telegram-ollama-reply-bot/internal/interactivity"
)

// seedProfileConfiguration adds two custom profiles to the seeded
// configuration, one assigned as the global default and one to a chat.
func seedProfileConfiguration(t *testing.T, svc *adminconfig.Service, store *Store) (global, chat adminconfig.CustomProfile) {
	t.Helper()
	ctx := context.Background()

	svc.SetBuiltinProfileSource(interactivity.BuiltinProfileDefinition)
	seedConfiguration(t, svc, store)

	global = createProfile(t, svc, adminconfig.ProfileTalkLow, "Lively")
	chat = createProfile(t, svc, adminconfig.ProfileReactionsHigh, "Quiet reactor")

	if err := svc.SetGlobalSetting(ctx, "default_interaction_profile", string(global.ID), 7); err != nil {
		t.Fatalf("assign global profile: %v", err)
	}
	if err := svc.SetChatSetting(ctx, -1002, "interaction_profile", string(chat.ID), 7); err != nil {
		t.Fatalf("assign chat profile: %v", err)
	}

	return global, chat
}

func TestBackupRoundTripCarriesCustomProfilesAndTheirAssignments(t *testing.T) {
	ctx := context.Background()
	source, sourceStore := backupTestService(t)
	globalProfile, chatProfile := seedProfileConfiguration(t, source, sourceStore)

	snap, err := source.ExportSnapshot(ctx)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(snap.CustomProfiles) != 2 {
		t.Fatalf("exported profiles = %+v", snap.CustomProfiles)
	}
	encoded, err := adminconfig.EncodeSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := adminconfig.DecodeSnapshot(encoded)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	// A fresh database has none of them: the file recreates the profiles and
	// the settings that point at them in one go.
	target, targetStore := backupTestService(t)
	fingerprint, err := target.Fingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := target.ReplaceConfiguration(ctx, decoded, fingerprint, 99); err != nil {
		t.Fatalf("replace: %v", err)
	}

	if want, got := encodedConfiguration(t, source), encodedConfiguration(t, target); !bytes.Equal(want, got) {
		t.Errorf("the restored database exports differently:\n want %s\n  got %s", want, got)
	}

	restored, found, err := target.GetProfile(ctx, globalProfile.ID)
	if err != nil || !found {
		t.Fatalf("restored profile: %v found=%v", err, found)
	}
	if restored.Name != "Lively" || restored.Revision != 1 || restored.UpdatedBy != 99 || restored.CreatedAt.IsZero() {
		t.Errorf("restored profile = %+v, want revision 1 stamped by the importing admin", restored)
	}
	global, _ := targetStore.GetGlobalSettings(ctx)
	if string(global.DefaultInteractionProfile) != string(globalProfile.ID) {
		t.Errorf("global default = %q", global.DefaultInteractionProfile)
	}
	chatRow, _, _ := targetStore.GetChatSettings(ctx, -1002)
	if chatRow.InteractionProfile != chatProfile.ID {
		t.Errorf("chat profile = %q, want %q", chatRow.InteractionProfile, chatProfile.ID)
	}
}

func TestReplaceConfigurationReplacesTheProfileSetAndMovesRevisionsOn(t *testing.T) {
	ctx := context.Background()
	svc, _ := backupTestService(t)
	svc.SetBuiltinProfileSource(interactivity.BuiltinProfileDefinition)

	kept := createProfile(t, svc, adminconfig.ProfileTalkLow, "Kept")
	dropped := createProfile(t, svc, adminconfig.ProfileTalkHigh, "Dropped")

	snap, err := svc.ExportSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint, _ := svc.Fingerprint(ctx)

	// Keep "Kept" under a new name and coefficients; swap names to prove the
	// unique index is not tripped halfway; add one; drop "Dropped".
	var profiles []adminconfig.SnapshotProfile
	for _, profile := range snap.CustomProfiles {
		if profile.ID == dropped.ID {
			continue
		}
		profile.Name, profile.MaxIntrusion = "Renamed", 0.7
		profiles = append(profiles, profile)
	}
	added := adminconfig.SnapshotProfile{
		ID: "custom:0badf00d", Name: "Kept", AllowReact: true, ReactionThreshold: 0.2, ReplyThreshold: 0.4,
		RelevanceWeight: 0.5, ContributionWeight: 0.5, IntrusionPenalty: 0.3, ReactionSuitabilityMin: 0.4,
		ReplySuitabilityMin: 0.4, MaxIntrusion: 0.9,
	}
	profiles = append(profiles, added)
	snap.CustomProfiles = profiles

	if err := svc.ReplaceConfiguration(ctx, snap, fingerprint, 5); err != nil {
		t.Fatalf("replace: %v", err)
	}

	list, err := svc.ListProfiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("profiles after the replace = %+v", list)
	}
	byID := map[adminconfig.InteractionProfile]adminconfig.CustomProfile{}
	for _, profile := range list {
		byID[profile.ID] = profile
	}

	renamed := byID[kept.ID]
	if renamed.Name != "Renamed" || renamed.MaxIntrusion != 0.7 || renamed.Revision != kept.Revision+1 ||
		!renamed.CreatedAt.Equal(kept.CreatedAt) || renamed.UpdatedBy != 5 {
		t.Errorf("kept profile = %+v, want renamed, revision %d, created at %v", renamed, kept.Revision+1, kept.CreatedAt)
	}
	if fresh := byID["custom:0badf00d"]; fresh.Name != "Kept" || fresh.Revision != 1 || fresh.UpdatedBy != 5 {
		t.Errorf("added profile = %+v", fresh)
	}
	if _, ok := byID[dropped.ID]; ok {
		t.Error("a profile missing from the file must be removed")
	}
}

func TestReplaceConfigurationRefusesAFileWhoseSettingsPointAtAMissingProfile(t *testing.T) {
	ctx := context.Background()
	svc, store := backupTestService(t)
	seedConfiguration(t, svc, store)
	before := encodedConfiguration(t, svc)

	snap, _ := svc.ExportSnapshot(ctx)
	fingerprint, _ := svc.Fingerprint(ctx)
	snap.Global["default_interaction_profile"] = "custom:0000dead"
	snap.Chats = append(snap.Chats, adminconfig.SnapshotChat{ChatID: -77, Settings: map[string]string{"interaction_profile": "custom:0000beef"}})

	err := svc.ReplaceConfiguration(ctx, snap, fingerprint, 5)
	var invalid *adminconfig.SnapshotInvalidError
	if !errors.As(err, &invalid) || len(invalid.Problems) != 2 {
		t.Fatalf("err = %v, want two problems", err)
	}
	if after := encodedConfiguration(t, svc); !bytes.Equal(before, after) {
		t.Error("a refused file must not change the configuration")
	}
}

func TestReplaceConfigurationWithoutProfilesClearsThemWhenNothingPointsAtThem(t *testing.T) {
	ctx := context.Background()
	svc, store := backupTestService(t)
	svc.SetBuiltinProfileSource(interactivity.BuiltinProfileDefinition)
	seedConfiguration(t, svc, store)
	createProfile(t, svc, adminconfig.ProfileTalkLow, "Unused")

	// A file made before custom profiles existed: an empty list.
	snap, _ := svc.ExportSnapshot(ctx)
	fingerprint, _ := svc.Fingerprint(ctx)
	snap.CustomProfiles = nil

	if err := svc.ReplaceConfiguration(ctx, snap, fingerprint, 5); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if list, _ := svc.ListProfiles(ctx); len(list) != 0 {
		t.Errorf("profiles = %+v, want none", list)
	}
}

func TestReplaceConfigurationReloadsTheCatalogAfterTheWrite(t *testing.T) {
	ctx := context.Background()
	source, sourceStore := backupTestService(t)
	seedProfileConfiguration(t, source, sourceStore)
	snap, _ := source.ExportSnapshot(ctx)

	target, _ := backupTestService(t)
	var reloads, profilesSeen int
	target.OnProfilesChanged(func(ctx context.Context) error {
		reloads++
		list, err := target.ListProfiles(ctx)
		profilesSeen = len(list)

		return err
	})

	fingerprint, _ := target.Fingerprint(ctx)
	if err := target.ReplaceConfiguration(ctx, snap, fingerprint, 5); err != nil {
		t.Fatal(err)
	}
	if reloads != 1 || profilesSeen != 2 {
		t.Errorf("reloads = %d, profiles seen by the reload = %d, want 1 and 2", reloads, profilesSeen)
	}
}

func TestReplaceConfigurationFailureRollsTheProfilesBack(t *testing.T) {
	ctx := context.Background()
	svc, store := backupTestService(t)
	svc.SetBuiltinProfileSource(interactivity.BuiltinProfileDefinition)
	createProfile(t, svc, adminconfig.ProfileTalkLow, "Original")
	before := encodedConfiguration(t, svc)

	// The profiles are written first, so a later failure must undo them.
	if _, err := store.db.Exec(`CREATE TRIGGER fail_whitelist BEFORE INSERT ON chat_whitelist BEGIN SELECT RAISE(ABORT, 'injected failure'); END`); err != nil {
		t.Fatal(err)
	}

	global := map[string]string{}
	for _, spec := range adminconfig.GlobalFieldSpecs() {
		global[spec.Name] = adminconfig.GlobalFieldDefault(spec)
	}
	replacement := adminconfig.ConfigurationReplacement{
		Global: global, AccessPolicy: adminconfig.AccessPolicyAllowlist, Allowlist: []int64{-9},
		Profiles: []adminconfig.CustomProfile{{
			ID: "custom:0badf00d", Name: "Replacement", ReactionThreshold: 0.2, ReplyThreshold: 0.4,
			RelevanceWeight: 0.5, ContributionWeight: 0.5, MaxIntrusion: 0.9,
		}},
	}
	if err := store.ReplaceConfiguration(ctx, replacement, 5); err == nil {
		t.Fatal("the replace must fail")
	}

	if after := encodedConfiguration(t, svc); !bytes.Equal(before, after) {
		t.Errorf("a failed replace changed the profiles:\n before %s\n  after %s", before, after)
	}
}

func TestImportAuditEventCountsTheCustomProfiles(t *testing.T) {
	ctx := context.Background()
	svc, store, recorder := profileService(t)
	seedProfileConfiguration(t, svc, store)
	recorder.take()

	snap, _ := svc.ExportSnapshot(ctx)
	fingerprint, _ := svc.Fingerprint(ctx)
	if err := svc.ReplaceConfiguration(ctx, snap, fingerprint, 7); err != nil {
		t.Fatal(err)
	}

	event := onlyEvent(t, recorder)
	if event.Action != audit.ActionBackupImport {
		t.Fatalf("event = %+v", event)
	}
	if want := "2 custom profiles"; !bytes.Contains([]byte(event.Detail), []byte(want)) {
		t.Errorf("detail = %q, want it to count %q", event.Detail, want)
	}
}

// Names the editor accepts as different ("İzmir", "Izmir") must survive an
// export and an import.
func TestBackupRestoresProfilesWhoseNamesOnlyToLowerFoldTogether(t *testing.T) {
	ctx := context.Background()
	source, _ := backupTestService(t)
	source.SetBuiltinProfileSource(interactivity.BuiltinProfileDefinition)
	createProfile(t, source, adminconfig.ProfileTalkLow, "İzmir")
	createProfile(t, source, adminconfig.ProfileTalkLow, "Izmir")

	snap, err := source.ExportSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}

	target, _ := backupTestService(t)
	fingerprint, _ := target.Fingerprint(ctx)
	if err := target.ReplaceConfiguration(ctx, snap, fingerprint, 5); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if list, _ := target.ListProfiles(ctx); len(list) != 2 {
		t.Fatalf("restored profiles = %+v", list)
	}
}
