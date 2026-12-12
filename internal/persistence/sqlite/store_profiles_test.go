package sqlite

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/audit"
	"telegram-ollama-reply-bot/internal/interactivity"
)

// profileService builds a configuration service over a fresh store with the
// built-in profile source and the audit recorder installed, as the wiring does.
func profileService(t *testing.T) (*adminconfig.Service, *Store, *eventRecorder) {
	t.Helper()

	svc, store, recorder := auditedService(t)
	svc.SetBuiltinProfileSource(interactivity.BuiltinProfileDefinition)

	return svc, store, recorder
}

// referenceGlobally and referenceFromChat point the settings at a profile the
// way the settings write will once it accepts catalog IDs (#163, S8.T2).
func referenceGlobally(t *testing.T, store *Store, id adminconfig.InteractionProfile) {
	t.Helper()

	if _, err := store.db.ExecContext(context.Background(),
		`UPDATE global_settings SET default_interaction_profile = ? WHERE id = 1`, string(id)); err != nil {
		t.Fatalf("reference globally: %v", err)
	}
}

func referenceFromChat(t *testing.T, store *Store, chatID int64, id adminconfig.InteractionProfile) {
	t.Helper()

	ctx := context.Background()
	if err := store.SetChatField(ctx, chatID, "language", "German", 1); err != nil {
		t.Fatalf("create chat settings: %v", err)
	}
	if _, err := store.db.ExecContext(ctx,
		`UPDATE chat_settings SET interaction_profile = ? WHERE chat_id = ?`, string(id), chatID); err != nil {
		t.Fatalf("reference from chat: %v", err)
	}
}

func createProfile(t *testing.T, svc *adminconfig.Service, copyFrom adminconfig.InteractionProfile, name string) adminconfig.CustomProfile {
	t.Helper()

	profile, err := svc.CreateProfile(context.Background(), copyFrom, name, 7)
	if err != nil {
		t.Fatalf("create profile %q: %v", name, err)
	}

	return profile
}

func TestCreateProfileCopiesABuiltinAndStartsAtRevisionOne(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := profileService(t)

	before := time.Now().Add(-time.Minute)
	created := createProfile(t, svc, adminconfig.ProfileTalkHigh, "  Lively  ")

	if !adminconfig.IsCustomProfileID(created.ID) {
		t.Fatalf("ID %q is not a custom profile ID", created.ID)
	}
	if created.Name != "Lively" {
		t.Fatalf("name = %q, want trimmed", created.Name)
	}
	if created.Revision != 1 || created.UpdatedBy != 7 || created.CreatedAt.Before(before) {
		t.Fatalf("bookkeeping: revision %d, updated_by %d, created %v", created.Revision, created.UpdatedBy, created.CreatedAt)
	}

	talkHigh, _ := interactivity.ProfileByID(adminconfig.ProfileTalkHigh)
	if !created.AllowReact || !created.AllowReply ||
		created.ReactionThreshold != talkHigh.ReactionThreshold || created.ReplyThreshold != talkHigh.ReplyThreshold ||
		created.IntrusionPenalty != talkHigh.IntrusionPenalty || created.ReplySuitabilityMin != talkHigh.ReplySuitabilityMin ||
		created.RelevanceWeight != talkHigh.RelevanceWeight || created.MaxIntrusion != talkHigh.MaxIntrusion {
		t.Fatalf("coefficients were not copied from talk_high: %+v", created)
	}

	stored, found, err := svc.GetProfile(ctx, created.ID)
	if err != nil || !found || stored != created {
		t.Fatalf("stored = %+v, %v, %v; want %+v", stored, found, err, created)
	}
}

func TestCreateProfileCopiesACustomProfile(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := profileService(t)

	source := createProfile(t, svc, adminconfig.ProfileTalkLow, "Source")
	source.ReplyThreshold, source.IntrusionPenalty = 0.77, 0.12
	source, err := svc.UpdateProfile(ctx, source, source.Revision, 7)
	if err != nil {
		t.Fatal(err)
	}

	copied := createProfile(t, svc, source.ID, "Copy")
	if copied.ID == source.ID || copied.Revision != 1 || copied.Name != "Copy" {
		t.Fatalf("copy identity: %+v", copied)
	}
	if copied.ReplyThreshold != 0.77 || copied.IntrusionPenalty != 0.12 {
		t.Fatalf("the copy did not take the custom profile's coefficients: %+v", copied)
	}
}

func TestCreateProfileRules(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := profileService(t)
	createProfile(t, svc, adminconfig.ProfileTalkLow, "Taken")

	for _, tc := range []struct {
		name     string
		copyFrom adminconfig.InteractionProfile
		input    string
		want     error
	}{
		{"duplicate name", adminconfig.ProfileTalkLow, "Taken", adminconfig.ErrProfileNameTaken},
		{"duplicate name, other case", adminconfig.ProfileTalkLow, "tAKEN", adminconfig.ErrProfileNameTaken},
		{"built-in display name", adminconfig.ProfileTalkLow, "Talk (low)", adminconfig.ErrProfileNameTaken},
		{"built-in ID as name", adminconfig.ProfileTalkLow, "talk_high", adminconfig.ErrProfileNameTaken},
		{"empty name", adminconfig.ProfileTalkLow, "   ", adminconfig.ErrInvalidProfile},
		{"too long", adminconfig.ProfileTalkLow, strings.Repeat("x", 41), adminconfig.ErrInvalidProfile},
		{"control character", adminconfig.ProfileTalkLow, "a\x07b", adminconfig.ErrInvalidProfile},
		{"unknown source", "bogus", "Fresh", adminconfig.ErrProfileNotFound},
		{"missing custom source", "custom:0000ffff", "Fresh", adminconfig.ErrProfileNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.CreateProfile(ctx, tc.copyFrom, tc.input, 7); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}

	profiles, err := svc.ListProfiles(ctx)
	if err != nil || len(profiles) != 1 {
		t.Fatalf("rejected creations left %d profiles (%v), want only the first", len(profiles), err)
	}
}

func TestCreateProfileWithoutABuiltinSourceFails(t *testing.T) {
	svc, _, _ := auditedService(t)

	if _, err := svc.CreateProfile(context.Background(), adminconfig.ProfileTalkLow, "Fresh", 7); !errors.Is(err, adminconfig.ErrProfileSourceMissing) {
		t.Fatalf("error = %v, want ErrProfileSourceMissing", err)
	}
}

func TestListProfilesIsOrderedByNameIgnoringCase(t *testing.T) {
	svc, _, _ := profileService(t)
	for _, name := range []string{"zebra", "Alpha", "beta", "Gamma"} {
		createProfile(t, svc, adminconfig.ProfileTalkLow, name)
	}

	profiles, err := svc.ListProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range profiles {
		got = append(got, p.Name)
	}
	if len(got) != 4 || got[0] != "Alpha" || got[1] != "beta" || got[2] != "Gamma" || got[3] != "zebra" {
		t.Fatalf("order = %v", got)
	}
}

func TestUpdateProfileSavesBumpsRevisionAndRejectsStale(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := profileService(t)
	created := createProfile(t, svc, adminconfig.ProfileTalkLow, "Lively")

	edit := created
	edit.Name = "Livelier"
	edit.ReplyThreshold = 0.9
	edit.AllowReact = false
	saved, err := svc.UpdateProfile(ctx, edit, created.Revision, 8)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if saved.Revision != 2 || saved.Name != "Livelier" || saved.ReplyThreshold != 0.9 || saved.AllowReact || saved.UpdatedBy != 8 {
		t.Fatalf("saved = %+v", saved)
	}
	if !saved.CreatedAt.Equal(created.CreatedAt) {
		t.Fatalf("created_at moved: %v -> %v", created.CreatedAt, saved.CreatedAt)
	}

	// A second editor still holding revision 1 is stale and writes nothing.
	stale := created
	stale.ReplyThreshold = 0.6
	if _, err := svc.UpdateProfile(ctx, stale, created.Revision, 9); !errors.Is(err, adminconfig.ErrProfileStale) {
		t.Fatalf("error = %v, want ErrProfileStale", err)
	}
	stored, _, _ := svc.GetProfile(ctx, created.ID)
	if stored.ReplyThreshold != 0.9 || stored.Revision != 2 || stored.UpdatedBy != 8 {
		t.Fatalf("a stale update changed the profile: %+v", stored)
	}

	// The refreshed revision succeeds.
	if saved, err = svc.UpdateProfile(ctx, saved, saved.Revision, 9); err != nil || saved.Revision != 2 {
		t.Fatalf("a no-op save of the current revision = %+v, %v", saved, err)
	}
}

func TestUpdateProfileRules(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := profileService(t)
	first := createProfile(t, svc, adminconfig.ProfileTalkLow, "First")
	second := createProfile(t, svc, adminconfig.ProfileTalkLow, "Second")

	rename := func(p adminconfig.CustomProfile, name string) adminconfig.CustomProfile {
		p.Name = name

		return p
	}
	withID := func(id adminconfig.InteractionProfile) adminconfig.CustomProfile {
		p := first
		p.ID = id

		return p
	}
	mutated := func(change func(*adminconfig.CustomProfile)) adminconfig.CustomProfile {
		p := first
		change(&p)

		return p
	}

	for _, tc := range []struct {
		name    string
		profile adminconfig.CustomProfile
		want    error
	}{
		{"name of another profile", rename(first, "second"), adminconfig.ErrProfileNameTaken},
		{"built-in name", rename(first, "Talk (high)"), adminconfig.ErrProfileNameTaken},
		{"empty name", rename(first, ""), adminconfig.ErrInvalidProfile},
		{"threshold out of range", mutated(func(p *adminconfig.CustomProfile) { p.ReplyThreshold = 1.5 }), adminconfig.ErrInvalidProfile},
		{"thresholds out of order", mutated(func(p *adminconfig.CustomProfile) { p.ReactionThreshold, p.ReplyThreshold = 0.9, 0.2 }), adminconfig.ErrInvalidProfile},
		{"weights not summing to one", mutated(func(p *adminconfig.CustomProfile) { p.RelevanceWeight = 0.9 }), adminconfig.ErrInvalidProfile},
		{"unknown profile", withID("custom:0000ffff"), adminconfig.ErrProfileNotFound},
		{"built-in profile", withID(adminconfig.ProfileTalkLow), adminconfig.ErrProfileBuiltin},
		{"malformed ID", withID("custom:xyz"), adminconfig.ErrProfileNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.UpdateProfile(ctx, tc.profile, first.Revision, 7); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}

	// Renaming to its own name in another case is a change, not a conflict.
	renamed, err := svc.UpdateProfile(ctx, rename(second, "SECOND"), second.Revision, 7)
	if err != nil || renamed.Name != "SECOND" || renamed.Revision != 2 {
		t.Fatalf("case-only rename = %+v, %v", renamed, err)
	}
	stored, _, _ := svc.GetProfile(ctx, first.ID)
	if stored != first {
		t.Fatalf("a rejected update changed the profile: %+v", stored)
	}
}

func TestBuiltinProfilesAreNeverWritten(t *testing.T) {
	ctx := context.Background()
	svc, store, _ := profileService(t)

	for _, id := range adminconfig.InteractionProfiles() {
		if err := svc.DeleteProfile(ctx, id, 7); !errors.Is(err, adminconfig.ErrProfileBuiltin) {
			t.Errorf("delete %q = %v, want ErrProfileBuiltin", id, err)
		}
		def, _ := interactivity.BuiltinProfileDefinition(id)
		def.ID = id
		if _, err := svc.UpdateProfile(ctx, def, 1, 7); !errors.Is(err, adminconfig.ErrProfileBuiltin) {
			t.Errorf("update %q = %v, want ErrProfileBuiltin", id, err)
		}
	}

	var rows int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM interaction_profiles`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the catalog table has %d rows (%v), want none", rows, err)
	}
	// The built-ins are unchanged.
	if got, ok := interactivity.ProfileByID(adminconfig.ProfileTalkLow); !ok || got.ReplyThreshold != 0.45 {
		t.Fatalf("talk_low changed: %+v", got)
	}
}

func TestDeleteProfileIsRefusedWhileReferenced(t *testing.T) {
	ctx := context.Background()
	svc, store, _ := profileService(t)

	both := createProfile(t, svc, adminconfig.ProfileTalkLow, "Both")
	chatsOnly := createProfile(t, svc, adminconfig.ProfileTalkLow, "ChatsOnly")
	unused := createProfile(t, svc, adminconfig.ProfileTalkLow, "Unused")

	referenceGlobally(t, store, both.ID)
	referenceFromChat(t, store, -1002, both.ID)
	referenceFromChat(t, store, -1001, both.ID)
	referenceFromChat(t, store, -1003, chatsOnly.ID)

	var referenced adminconfig.ErrProfileReferenced
	err := svc.DeleteProfile(ctx, both.ID, 7)
	if !errors.As(err, &referenced) || !referenced.Global || !slices.Equal(referenced.ChatIDs, []int64{-1002, -1001}) && !slices.Equal(referenced.ChatIDs, []int64{-1001, -1002}) {
		t.Fatalf("error = %v (%+v), want global and two chats", err, referenced)
	}
	if !slices.IsSorted(referenced.ChatIDs) {
		t.Fatalf("chat IDs are not sorted: %v", referenced.ChatIDs)
	}

	err = svc.DeleteProfile(ctx, chatsOnly.ID, 7)
	if !errors.As(err, &referenced) || referenced.Global || !slices.Equal(referenced.ChatIDs, []int64{-1003}) {
		t.Fatalf("error = %v (%+v), want one chat and no global", err, referenced)
	}

	for _, id := range []adminconfig.InteractionProfile{both.ID, chatsOnly.ID} {
		if _, found, _ := svc.GetProfile(ctx, id); !found {
			t.Fatalf("a refused delete removed %q", id)
		}
	}

	// An unreferenced profile deletes, and so does a missing one report not found.
	if err := svc.DeleteProfile(ctx, unused.ID, 7); err != nil {
		t.Fatalf("delete unused: %v", err)
	}
	if err := svc.DeleteProfile(ctx, unused.ID, 7); !errors.Is(err, adminconfig.ErrProfileNotFound) {
		t.Fatalf("second delete = %v, want ErrProfileNotFound", err)
	}
}

func TestDeleteProfileIsAllowedAfterTheReferencesAreUnassigned(t *testing.T) {
	ctx := context.Background()
	svc, store, recorder := profileService(t)
	profile := createProfile(t, svc, adminconfig.ProfileTalkLow, "Lively")

	referenceGlobally(t, store, profile.ID)
	referenceFromChat(t, store, -1001, profile.ID)
	if err := svc.DeleteProfile(ctx, profile.ID, 7); err == nil {
		t.Fatal("delete succeeded while referenced")
	}

	if err := svc.SetGlobalSetting(ctx, "default_interaction_profile", "talk_low", 7); err != nil {
		t.Fatalf("unassign global: %v", err)
	}
	var referenced adminconfig.ErrProfileReferenced
	if err := svc.DeleteProfile(ctx, profile.ID, 7); !errors.As(err, &referenced) || referenced.Global || len(referenced.ChatIDs) != 1 {
		t.Fatalf("with the chat still assigned: %v", err)
	}

	if err := svc.ClearChatOverride(ctx, -1001, "interaction_profile", 7); err != nil {
		t.Fatalf("unassign chat: %v", err)
	}
	recorder.take()
	if err := svc.DeleteProfile(ctx, profile.ID, 7); err != nil {
		t.Fatalf("delete after unassigning: %v", err)
	}
	if _, found, _ := svc.GetProfile(ctx, profile.ID); found {
		t.Fatal("the profile is still stored")
	}
}

func TestProfileWritesRecordOneAuditEventEach(t *testing.T) {
	ctx := context.Background()
	svc, _, recorder := profileService(t)

	created := createProfile(t, svc, adminconfig.ProfileReactionsLow, "Lively")
	event := onlyEvent(t, recorder)
	if event.Action != audit.ActionProfileCreate || event.Scope != audit.ScopeGlobal || event.ChatID != 0 ||
		event.Target != string(created.ID) || event.OldValue != "" || event.NewValue != "Lively; react on, reply off; thresholds 0.35/1" || event.ActorID != 7 {
		t.Fatalf("create event = %+v", event)
	}

	edit := created
	edit.Name, edit.AllowReply, edit.ReplyThreshold = "Chatty", true, 0.6
	if _, err := svc.UpdateProfile(ctx, edit, created.Revision, 8); err != nil {
		t.Fatal(err)
	}
	event = onlyEvent(t, recorder)
	if event.Action != audit.ActionProfileUpdate || event.Target != string(created.ID) || event.ActorID != 8 ||
		event.OldValue != "Lively; react on, reply off; thresholds 0.35/1" || event.NewValue != "Chatty; react on, reply on; thresholds 0.35/0.6" {
		t.Fatalf("update event = %+v", event)
	}

	if err := svc.DeleteProfile(ctx, created.ID, 9); err != nil {
		t.Fatal(err)
	}
	event = onlyEvent(t, recorder)
	if event.Action != audit.ActionProfileDelete || event.Target != string(created.ID) || event.ActorID != 9 ||
		event.OldValue != "Chatty; react on, reply on; thresholds 0.35/0.6" || event.NewValue != "" {
		t.Fatalf("delete event = %+v", event)
	}
}

func TestProfileWritesThatChangeNothingRecordNothing(t *testing.T) {
	ctx := context.Background()
	svc, store, recorder := profileService(t)
	created := createProfile(t, svc, adminconfig.ProfileTalkLow, "Lively")
	recorder.take()

	// Same content: no write, no revision bump, no author change, no event.
	same := created
	same.UpdatedBy, same.Revision = 99, 42
	saved, err := svc.UpdateProfile(ctx, same, created.Revision, 99)
	if err != nil {
		t.Fatal(err)
	}
	if saved != created {
		t.Fatalf("a no-op update changed the profile: %+v -> %+v", created, saved)
	}
	noEvents(t, recorder)

	// Refused writes record nothing either.
	bad := created
	bad.ReplyThreshold = 5
	_, _ = svc.UpdateProfile(ctx, bad, created.Revision, 7)
	_, _ = svc.UpdateProfile(ctx, created, created.Revision+5, 7)
	_, _ = svc.CreateProfile(ctx, adminconfig.ProfileTalkLow, "lively", 7)
	referenceGlobally(t, store, created.ID)
	_ = svc.DeleteProfile(ctx, created.ID, 7)
	noEvents(t, recorder)
}

func TestProfileAuditFailureDoesNotUndoTheChange(t *testing.T) {
	ctx := context.Background()
	svc, _, recorder := profileService(t)
	recorder.err = errors.New("audit database unavailable")

	created := createProfile(t, svc, adminconfig.ProfileTalkLow, "Lively")
	if _, found, _ := svc.GetProfile(ctx, created.ID); !found {
		t.Fatal("the profile was not stored")
	}
}

func TestProfileWritesNotifyTheCatalogHook(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := profileService(t)
	catalog := interactivity.NewCatalog(
		interactivityStoreSource{svc}, nil)
	var reloads int
	svc.OnProfilesChanged(func(ctx context.Context) error {
		reloads++

		return catalog.Reload(ctx)
	})

	created := createProfile(t, svc, adminconfig.ProfileTalkLow, "Lively")
	if reloads != 1 {
		t.Fatalf("reloads after create = %d, want 1", reloads)
	}
	got, ok := catalog.Lookup(created.ID)
	if !ok || got.DisplayName != "Lively" || got.ReplyThreshold != 0.45 {
		t.Fatalf("catalog after create = %+v, %v", got, ok)
	}

	edit := created
	edit.Name, edit.ReplyThreshold = "Calmer", 0.8
	if _, err := svc.UpdateProfile(ctx, edit, created.Revision, 7); err != nil {
		t.Fatal(err)
	}
	if got, _ := catalog.Lookup(created.ID); got.DisplayName != "Calmer" || got.ReplyThreshold != 0.8 {
		t.Fatalf("catalog after update = %+v", got)
	}

	// A no-op update and a refused write do not reload.
	stored, _, _ := svc.GetProfile(ctx, created.ID)
	_, _ = svc.UpdateProfile(ctx, stored, stored.Revision, 7)
	_, _ = svc.UpdateProfile(ctx, stored, stored.Revision+1, 7)
	if reloads != 2 {
		t.Fatalf("reloads = %d, want 2 (create, update)", reloads)
	}

	if err := svc.DeleteProfile(ctx, created.ID, 7); err != nil {
		t.Fatal(err)
	}
	if _, ok := catalog.Lookup(created.ID); ok {
		t.Fatal("the deleted profile still resolves")
	}
	if got := len(catalog.List()); got != len(interactivity.Profiles()) {
		t.Fatalf("List has %d profiles after the delete, want only the built-ins", got)
	}
}

// interactivityStoreSource adapts the service's profile list to the catalog.
type interactivityStoreSource struct{ svc *adminconfig.Service }

func (s interactivityStoreSource) ListCustomProfiles(ctx context.Context) ([]adminconfig.CustomProfile, error) {
	return s.svc.ListProfiles(ctx)
}

func TestProfileHookFailureDoesNotUndoTheChange(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := profileService(t)
	var logs strings.Builder
	svc.SetLogger(slogToBuilder(&logs))
	svc.OnProfilesChanged(func(context.Context) error { return errors.New("reload failed") })

	created := createProfile(t, svc, adminconfig.ProfileTalkLow, "Lively")
	if _, found, _ := svc.GetProfile(ctx, created.ID); !found {
		t.Fatal("the profile was not stored")
	}
	if !strings.Contains(logs.String(), "level=ERROR") || strings.Contains(logs.String(), "Lively") {
		t.Fatalf("expected a value-free error log, got %q", logs.String())
	}
}

// Creating and deleting under the write lock serialize: whatever order the
// goroutines run in, a profile is either created and still stored, or refused,
// and the catalog table never holds a half-deleted profile.
func TestProfileCreateAndDeleteSerializeUnderTheLock(t *testing.T) {
	ctx := context.Background()
	svc, store, _ := profileService(t)

	seed := createProfile(t, svc, adminconfig.ProfileTalkLow, "Seed")
	base := createProfile(t, svc, adminconfig.ProfileTalkHigh, "Base")

	const workers = 8
	var wg sync.WaitGroup
	created := make(chan adminconfig.CustomProfile, workers*4)
	for w := range workers {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := range 4 {
				profile, err := svc.CreateProfile(ctx, base.ID, fmt.Sprintf("Worker %d-%d", w, i), 7)
				if err != nil {
					t.Errorf("create: %v", err)

					return
				}
				created <- profile
			}
		}()
		go func() {
			defer wg.Done()
			for range 4 {
				// Racing deletes of the same profile: exactly one wins.
				_ = svc.DeleteProfile(ctx, seed.ID, 7)
				// Copying from a profile that may just have been deleted
				// fails cleanly instead of storing a half-copy.
				if _, err := svc.CreateProfile(ctx, seed.ID, fmt.Sprintf("Copy %d", w), 7); err != nil &&
					!errors.Is(err, adminconfig.ErrProfileNotFound) && !errors.Is(err, adminconfig.ErrProfileNameTaken) {
					t.Errorf("copy: %v", err)
				}
			}
		}()
	}
	wg.Wait()
	close(created)

	stored, err := svc.ListProfiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[adminconfig.InteractionProfile]bool{}
	names := map[string]bool{}
	for _, p := range stored {
		if ids[p.ID] || names[strings.ToLower(p.Name)] {
			t.Fatalf("duplicate profile in the catalog: %+v", p)
		}
		ids[p.ID], names[strings.ToLower(p.Name)] = true, true
		if err := p.Validate(); err != nil {
			t.Fatalf("stored profile %+v is invalid: %v", p, err)
		}
	}
	for profile := range created {
		if !ids[profile.ID] {
			t.Fatalf("created profile %q is missing from the catalog", profile.ID)
		}
	}
	if ids[seed.ID] {
		t.Fatal("the seed profile survived its deletes")
	}

	var rows int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM interaction_profiles`).Scan(&rows); err != nil || rows != len(stored) {
		t.Fatalf("table rows = %d (%v), listed %d", rows, err, len(stored))
	}
}

// A setting write that points at a profile and a delete of that profile
// serialize on the same lock: the delete either sees the reference and is
// refused, or runs first and the reference is never created over a gone
// profile by the delete itself.
func TestDeleteSeesAReferenceWrittenUnderTheLock(t *testing.T) {
	ctx := context.Background()
	svc, store, _ := profileService(t)
	profile := createProfile(t, svc, adminconfig.ProfileTalkLow, "Lively")
	referenceGlobally(t, store, profile.ID)

	const attempts = 20
	var wg sync.WaitGroup
	results := make(chan error, attempts)
	for range attempts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- svc.DeleteProfile(ctx, profile.ID, 7)
		}()
	}
	wg.Wait()
	close(results)

	for err := range results {
		var referenced adminconfig.ErrProfileReferenced
		if !errors.As(err, &referenced) || !referenced.Global {
			t.Fatalf("a referenced profile was deleted or failed oddly: %v", err)
		}
	}
	if _, found, _ := svc.GetProfile(ctx, profile.ID); !found {
		t.Fatal("the referenced profile is gone")
	}
}

func slogToBuilder(b *strings.Builder) *slog.Logger {
	return slog.New(slog.NewTextHandler(b, nil))
}

// cancelAfterWriteStore cancels the request context right after a profile
// write commits, the way a client that disconnects mid-request does.
type cancelAfterWriteStore struct {
	*Store
	cancel func()
}

func (s *cancelAfterWriteStore) InsertCustomProfile(ctx context.Context, p adminconfig.CustomProfile) error {
	err := s.Store.InsertCustomProfile(ctx, p)
	s.cancel()

	return err
}

func (s *cancelAfterWriteStore) UpdateCustomProfile(ctx context.Context, p adminconfig.CustomProfile, expected int64) error {
	err := s.Store.UpdateCustomProfile(ctx, p, expected)
	s.cancel()

	return err
}

func (s *cancelAfterWriteStore) DeleteCustomProfile(ctx context.Context, id adminconfig.InteractionProfile) error {
	err := s.Store.DeleteCustomProfile(ctx, id)
	s.cancel()

	return err
}

// A committed profile write finishes whatever happens to the request: it
// returns success, records its audit event and reloads the catalog.
func TestProfileWritesFinishAfterTheRequestIsCanceled(t *testing.T) {
	store := openTestStore(t)
	recorder := &eventRecorder{}

	var cancel func()
	wrapped := &cancelAfterWriteStore{Store: store, cancel: func() { cancel() }}
	svc := adminconfig.NewService(wrapped, adminconfig.BuiltinTemplates{}, nil)
	svc.SetAuditRecorder(recorder)
	svc.SetBuiltinProfileSource(interactivity.BuiltinProfileDefinition)
	catalog := interactivity.NewCatalog(interactivityStoreSource{svc}, nil)
	svc.OnProfilesChanged(catalog.Reload)

	// each runs one write on a context its store wrapper cancels at commit.
	each := func(t *testing.T, write func(ctx context.Context) error) {
		t.Helper()

		ctx, stop := context.WithCancel(context.Background())
		cancel = stop
		defer stop()

		if err := write(ctx); err != nil {
			t.Fatalf("a committed write returned an error: %v", err)
		}
		if ctx.Err() == nil {
			t.Fatal("the test did not cancel the request")
		}
	}

	var created adminconfig.CustomProfile
	each(t, func(ctx context.Context) error {
		var err error
		created, err = svc.CreateProfile(ctx, adminconfig.ProfileTalkLow, "Lively", 7)

		return err
	})
	if created.ID == "" || created.Revision != 1 || created.Name != "Lively" {
		t.Fatalf("created = %+v", created)
	}
	if event := onlyEvent(t, recorder); event.Action != audit.ActionProfileCreate || event.Target != string(created.ID) {
		t.Fatalf("create event = %+v", event)
	}
	if got, ok := catalog.Lookup(created.ID); !ok || got.ReplyThreshold != 0.45 {
		t.Fatalf("catalog after create = %+v, %v", got, ok)
	}

	each(t, func(ctx context.Context) error {
		edit := created
		edit.ReplyThreshold = 0.9
		updated, err := svc.UpdateProfile(ctx, edit, created.Revision, 7)
		if err == nil && (updated.Revision != 2 || updated.ReplyThreshold != 0.9) {
			t.Errorf("updated = %+v", updated)
		}

		return err
	})
	if event := onlyEvent(t, recorder); event.Action != audit.ActionProfileUpdate || !strings.Contains(event.NewValue, "0.35/0.9") {
		t.Fatalf("update event = %+v", event)
	}
	if got, _ := catalog.Lookup(created.ID); got.ReplyThreshold != 0.9 {
		t.Fatalf("catalog after update = %+v", got)
	}

	each(t, func(ctx context.Context) error { return svc.DeleteProfile(ctx, created.ID, 7) })
	if event := onlyEvent(t, recorder); event.Action != audit.ActionProfileDelete || event.Target != string(created.ID) {
		t.Fatalf("delete event = %+v", event)
	}
	if _, ok := catalog.Lookup(created.ID); ok {
		t.Fatal("the deleted profile still resolves after the canceled request")
	}
}

func TestProfileReloadIsRetriedOnceAndReportedWhenItKeepsFailing(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := profileService(t)
	var logs strings.Builder
	svc.SetLogger(slogToBuilder(&logs))

	var attempts int
	svc.OnProfilesChanged(func(context.Context) error {
		attempts++
		if attempts == 1 {
			return errors.New("transient")
		}

		return nil
	})
	var reported []error
	svc.OnProfilesReloadFailed(func(err error) { reported = append(reported, err) })

	createProfile(t, svc, adminconfig.ProfileTalkLow, "Lively")
	if attempts != 2 || len(reported) != 0 || strings.Contains(logs.String(), "ERROR") {
		t.Fatalf("a transient failure: %d attempts, reported %v, logs %q", attempts, reported, logs.String())
	}

	attempts = 0
	svc.OnProfilesChanged(func(context.Context) error {
		attempts++

		return errors.New("store down")
	})
	profile, err := svc.CreateProfile(ctx, adminconfig.ProfileTalkLow, "Second", 7)
	if err != nil || profile.ID == "" {
		t.Fatalf("a failing reload must not fail the write: %+v, %v", profile, err)
	}
	if attempts != 2 || len(reported) != 1 || !strings.Contains(logs.String(), "level=ERROR") || strings.Contains(logs.String(), "Second") {
		t.Fatalf("a persistent failure: %d attempts, reported %v, logs %q", attempts, reported, logs.String())
	}
}
