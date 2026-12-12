package sqlite

import (
	"context"
	"errors"
	"sync"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

const assignChat = int64(-1001000000001)

const missingProfile adminconfig.InteractionProfile = "custom:deadbeef"

// globalBefore is the stored global value of a field, as a page would carry it.
func globalBefore(t *testing.T, store *Store, field string) adminconfig.StoredValue {
	t.Helper()

	settings, err := store.GetGlobalSettings(context.Background())
	if err != nil {
		t.Fatalf("read global settings: %v", err)
	}

	return adminconfig.StoredValue{Set: true, Value: adminconfig.GlobalFieldValue(settings, field)}
}

func chatProfile(t *testing.T, store *Store, chatID int64) string {
	t.Helper()

	settings, found, err := store.GetChatSettings(context.Background(), chatID)
	if err != nil {
		t.Fatalf("read chat settings: %v", err)
	}
	if !found {
		return ""
	}

	return string(settings.InteractionProfile)
}

func globalProfile(t *testing.T, store *Store) string {
	t.Helper()

	settings, err := store.GetGlobalSettings(context.Background())
	if err != nil {
		t.Fatalf("read global settings: %v", err)
	}

	return string(settings.DefaultInteractionProfile)
}

func TestSettingsAssignAnExistingCustomProfile(t *testing.T) {
	ctx := context.Background()
	svc, store, recorder := profileService(t)
	profile := createProfile(t, svc, adminconfig.ProfileTalkLow, "Lively")
	recorder.take()

	if err := svc.SetGlobalSetting(ctx, "default_interaction_profile", string(profile.ID), 7); err != nil {
		t.Fatalf("assign globally: %v", err)
	}
	if err := svc.SetChatSetting(ctx, assignChat, "interaction_profile", string(profile.ID), 7); err != nil {
		t.Fatalf("assign to a chat: %v", err)
	}
	if globalProfile(t, store) != string(profile.ID) || chatProfile(t, store, assignChat) != string(profile.ID) {
		t.Fatalf("stored profiles: global %q, chat %q", globalProfile(t, store), chatProfile(t, store, assignChat))
	}
	if events := recorder.take(); len(events) != 2 {
		t.Fatalf("recorded %d events, want 2", len(events))
	}
}

func TestSettingsRefuseAMissingCustomProfile(t *testing.T) {
	ctx := context.Background()
	svc, store, recorder := profileService(t)
	recorder.take()
	initialGlobal := globalProfile(t, store)

	for name, assign := range map[string]func() error{
		"global": func() error {
			return svc.SetGlobalSetting(ctx, "default_interaction_profile", string(missingProfile), 7)
		},
		"chat": func() error {
			return svc.SetChatSetting(ctx, assignChat, "interaction_profile", string(missingProfile), 7)
		},
		"global batch": func() error {
			return svc.ApplyGlobalChanges(ctx, []adminconfig.SettingChange{
				{Field: "character_name", Value: "Fox", Before: globalBefore(t, store, "character_name")},
				{Field: "default_interaction_profile", Value: string(missingProfile), Before: globalBefore(t, store, "default_interaction_profile")},
			}, 7)
		},
		"chat batch": func() error {
			return svc.ApplyChatChanges(ctx, assignChat, []adminconfig.SettingChange{
				{Field: "character_name", Value: "Fox"},
				{Field: "interaction_profile", Value: string(missingProfile)},
			}, 7)
		},
	} {
		err := assign()
		if !errors.Is(err, adminconfig.ErrProfileNotFound) && !batchRefusedMissing(err) {
			t.Errorf("%s: err = %v, want the profile reported as not found", name, err)
		}
	}

	if globalProfile(t, store) != initialGlobal || chatProfile(t, store, assignChat) != "" {
		t.Fatalf("a missing profile was stored: global %q, chat %q", globalProfile(t, store), chatProfile(t, store, assignChat))
	}
	if settings, err := store.GetGlobalSettings(ctx); err != nil || settings.CharacterName == "Fox" {
		t.Fatalf("a refused batch stored its other change (err %v)", err)
	}
	if _, found, _ := store.GetChatSettings(ctx, assignChat); found {
		t.Fatal("a refused chat write created chat settings")
	}
	noEvents(t, recorder)
}

// batchRefusedMissing matches the per-field failure of a refused batch.
func batchRefusedMissing(err error) bool {
	var failures adminconfig.FieldErrors
	if !errors.As(err, &failures) {
		return false
	}
	for _, failure := range failures {
		if !errors.Is(failure, adminconfig.ErrProfileNotFound) {
			return false
		}
	}

	return len(failures) > 0
}

func TestSettingsRefuseAMalformedCustomProfileID(t *testing.T) {
	ctx := context.Background()
	svc, store, _ := profileService(t)
	initialGlobal := globalProfile(t, store)

	for _, id := range []string{"custom:", "custom:DEADBEEF", "custom:dead", "custom:deadbeef0", "other:deadbeef", "Custom:deadbeef"} {
		if err := svc.SetGlobalSetting(ctx, "default_interaction_profile", id, 7); err == nil {
			t.Errorf("global %q accepted", id)
		}
		if err := svc.SetChatSetting(ctx, assignChat, "interaction_profile", id, 7); err == nil {
			t.Errorf("chat %q accepted", id)
		}
	}
	if globalProfile(t, store) != initialGlobal || chatProfile(t, store, assignChat) != "" {
		t.Fatal("a malformed profile ID was stored")
	}
}

func TestBatchAssignsAnExistingCustomProfile(t *testing.T) {
	ctx := context.Background()
	svc, store, _ := profileService(t)
	profile := createProfile(t, svc, adminconfig.ProfileTalkLow, "Lively")

	err := svc.ApplyGlobalChanges(ctx, []adminconfig.SettingChange{
		{Field: "default_interaction_profile", Value: string(profile.ID), Before: globalBefore(t, store, "default_interaction_profile")},
	}, 7)
	if err != nil {
		t.Fatalf("global batch: %v", err)
	}
	if err := svc.ApplyChatChanges(ctx, assignChat, []adminconfig.SettingChange{
		{Field: "interaction_profile", Value: string(profile.ID)},
	}, 7); err != nil {
		t.Fatalf("chat batch: %v", err)
	}
	if globalProfile(t, store) != string(profile.ID) || chatProfile(t, store, assignChat) != string(profile.ID) {
		t.Fatal("the batches did not store the profile")
	}
}

// The existence check reads the store: a profile that was created behind the
// catalog's back is still assignable, and a deleted one is refused whatever a
// stale cache says.
func TestAssignmentChecksTheStoreNotTheCatalogCache(t *testing.T) {
	ctx := context.Background()
	svc, store, _ := profileService(t)
	profile := createProfile(t, svc, adminconfig.ProfileTalkLow, "Lively")

	adminconfig.RegisterProfileCatalog(staleCatalog{})
	t.Cleanup(func() { adminconfig.RegisterProfileCatalog(nil) })

	if err := svc.SetChatSetting(ctx, assignChat, "interaction_profile", string(profile.ID), 7); err != nil {
		t.Fatalf("a stored profile missing from the cache was refused: %v", err)
	}

	if err := svc.ClearChatOverride(ctx, assignChat, "interaction_profile", 7); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteProfile(ctx, profile.ID, 7); err != nil {
		t.Fatal(err)
	}

	adminconfig.RegisterProfileCatalog(fixedCatalog{{Value: string(profile.ID), Label: "Lively"}})
	if err := svc.SetChatSetting(ctx, assignChat, "interaction_profile", string(profile.ID), 7); !errors.Is(err, adminconfig.ErrProfileNotFound) {
		t.Fatalf("a deleted profile still in the cache was accepted: %v", err)
	}
	if chatProfile(t, store, assignChat) != "" {
		t.Fatal("the deleted profile was stored")
	}
}

type staleCatalog struct{}

func (staleCatalog) CustomProfileOptions() []adminconfig.EnumOption { return nil }

type fixedCatalog []adminconfig.EnumOption

func (c fixedCatalog) CustomProfileOptions() []adminconfig.EnumOption { return c }

func TestDeleteIsRefusedWhileAChatOverrideReferencesTheProfile(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := profileService(t)
	profile := createProfile(t, svc, adminconfig.ProfileTalkLow, "Lively")

	if err := svc.SetChatSetting(ctx, assignChat, "interaction_profile", string(profile.ID), 7); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetGlobalSetting(ctx, "default_interaction_profile", string(profile.ID), 7); err != nil {
		t.Fatal(err)
	}

	err := svc.DeleteProfile(ctx, profile.ID, 7)
	var referenced adminconfig.ErrProfileReferenced
	if !errors.As(err, &referenced) || !referenced.Global || len(referenced.ChatIDs) != 1 || referenced.ChatIDs[0] != assignChat {
		t.Fatalf("delete while referenced = %v, want the global default and the chat", err)
	}

	if err := svc.ClearChatOverride(ctx, assignChat, "interaction_profile", 7); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetGlobalSetting(ctx, "default_interaction_profile", string(adminconfig.ProfileNonInteractive), 7); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteProfile(ctx, profile.ID, 7); err != nil {
		t.Fatalf("delete after unassigning: %v", err)
	}
}

// The real race: one request assigns a profile to a chat while another deletes
// it. They serialize on the write lock, so exactly one wins: either the
// assignment stands and the delete is refused, or the delete goes first and
// the assignment is refused. A chat never references a deleted profile.
func TestAssignmentRacesDeleteWithExactlyOneWinner(t *testing.T) {
	ctx := context.Background()
	svc, store, _ := profileService(t)

	const rounds = 40
	for round := range rounds {
		profile := createProfile(t, svc, adminconfig.ProfileTalkLow, "Lively "+string(rune('A'+round%26))+string(rune('a'+round/26)))
		chat := assignChat - int64(round)

		start := make(chan struct{})
		var assignErr, deleteErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			assignErr = svc.SetChatSetting(ctx, chat, "interaction_profile", string(profile.ID), 7)
		}()
		go func() {
			defer wg.Done()
			<-start
			deleteErr = svc.DeleteProfile(ctx, profile.ID, 7)
		}()
		close(start)
		wg.Wait()

		var referenced adminconfig.ErrProfileReferenced
		_, exists, err := svc.GetProfile(ctx, profile.ID)
		if err != nil {
			t.Fatal(err)
		}
		stored := chatProfile(t, store, chat)

		switch {
		case assignErr == nil && errors.As(deleteErr, &referenced):
			if !exists || stored != string(profile.ID) {
				t.Fatalf("round %d: assignment won but exists=%v stored=%q", round, exists, stored)
			}
		case deleteErr == nil && errors.Is(assignErr, adminconfig.ErrProfileNotFound):
			if exists || stored != "" {
				t.Fatalf("round %d: delete won but exists=%v stored=%q", round, exists, stored)
			}
		default:
			t.Fatalf("round %d: assign err %v, delete err %v: want exactly one winner", round, assignErr, deleteErr)
		}
		if stored != "" && !exists {
			t.Fatalf("round %d: the chat references a deleted profile", round)
		}
	}
}

func TestGlobalAssignmentRacesDeleteWithExactlyOneWinner(t *testing.T) {
	ctx := context.Background()
	svc, store, _ := profileService(t)

	for round := range 20 {
		profile := createProfile(t, svc, adminconfig.ProfileTalkLow, "Global "+string(rune('A'+round)))

		start := make(chan struct{})
		var assignErr, deleteErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			assignErr = svc.SetGlobalSetting(ctx, "default_interaction_profile", string(profile.ID), 7)
		}()
		go func() {
			defer wg.Done()
			<-start
			deleteErr = svc.DeleteProfile(ctx, profile.ID, 7)
		}()
		close(start)
		wg.Wait()

		_, exists, err := svc.GetProfile(ctx, profile.ID)
		if err != nil {
			t.Fatal(err)
		}
		if (assignErr == nil) == (deleteErr == nil) {
			t.Fatalf("round %d: assign err %v, delete err %v: want exactly one winner", round, assignErr, deleteErr)
		}
		if globalProfile(t, store) == string(profile.ID) && !exists {
			t.Fatalf("round %d: the global default references a deleted profile", round)
		}

		// Leave the global default free for the next round.
		if err := svc.SetGlobalSetting(ctx, "default_interaction_profile", string(adminconfig.ProfileNonInteractive), 7); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStoreAcceptsOnlyBuiltinAndCustomShapedProfileValues(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	if err := store.SetGlobalField(ctx, "default_interaction_profile", "custom:0123abcd", 7); err != nil {
		t.Fatalf("custom-shaped global value: %v", err)
	}
	if err := store.SetChatField(ctx, assignChat, "interaction_profile", "custom:0123abcd", 7); err != nil {
		t.Fatalf("custom-shaped chat value: %v", err)
	}
	if err := store.SetChatField(ctx, assignChat, "interaction_profile", "custom:nothex!!", 7); err == nil {
		t.Fatal("a malformed profile value was stored")
	}
	if err := store.SetGlobalField(ctx, "default_interaction_profile", "mystery", 7); err == nil {
		t.Fatal("an unknown profile value was stored")
	}
}

// profileReadFails is a store whose profile reads fail, as a broken database
// would.
type profileReadFails struct {
	*Store
}

func (profileReadFails) GetCustomProfile(context.Context, adminconfig.InteractionProfile) (adminconfig.CustomProfile, bool, error) {
	return adminconfig.CustomProfile{}, false, errors.New("disk exploded")
}

// Only a missing profile is a field error. A store failure takes the normal
// failure path, so a form never shows its raw text as a field message.
func TestBatchStoreFailureIsNotAFieldError(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	svc := adminconfig.NewService(profileReadFails{store}, adminconfig.BuiltinTemplates{
		adminconfig.PromptFeatureChat: "builtin chat",
	}, nil)

	err := svc.ApplyChatChanges(ctx, assignChat, []adminconfig.SettingChange{
		{Field: "interaction_profile", Value: string(missingProfile)},
	}, 7)
	if err == nil {
		t.Fatal("a failed profile read accepted the batch")
	}

	var fields adminconfig.FieldErrors
	if errors.As(err, &fields) || errors.Is(err, adminconfig.ErrProfileNotFound) {
		t.Fatalf("a store failure was reported as a missing profile: %v", err)
	}
	if chatProfile(t, store, assignChat) != "" {
		t.Fatal("the batch was stored")
	}
}
