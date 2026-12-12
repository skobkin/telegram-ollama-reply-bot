package adminconfig

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// profileBackupStore is the backup test store plus an in-memory custom profile
// catalog, written by ReplaceConfiguration like the SQLite store does.
type profileBackupStore struct {
	*stubStore
	profiles []CustomProfile
}

func (s *profileBackupStore) ListCustomProfiles(context.Context) ([]CustomProfile, error) {
	return append([]CustomProfile(nil), s.profiles...), nil
}

func (s *profileBackupStore) GetCustomProfile(_ context.Context, id InteractionProfile) (CustomProfile, bool, error) {
	for _, profile := range s.profiles {
		if profile.ID == id {
			return profile, true, nil
		}
	}

	return CustomProfile{}, false, nil
}

func (s *profileBackupStore) InsertCustomProfile(context.Context, CustomProfile) error {
	return errors.New("not used")
}

func (s *profileBackupStore) UpdateCustomProfile(context.Context, CustomProfile, int64) error {
	return errors.New("not used")
}

func (s *profileBackupStore) DeleteCustomProfile(context.Context, InteractionProfile) error {
	return errors.New("not used")
}

func (s *profileBackupStore) ProfileReferences(context.Context, InteractionProfile) (bool, []int64, error) {
	return false, nil, errors.New("not used")
}

func (s *profileBackupStore) ReplaceConfiguration(ctx context.Context, replacement ConfigurationReplacement, actorID int64) error {
	if err := s.stubStore.ReplaceConfiguration(ctx, replacement, actorID); err != nil {
		return err
	}
	s.profiles = append([]CustomProfile(nil), replacement.Profiles...)

	return nil
}

const (
	livelyProfileID = "custom:0000000a"
	calmProfileID   = "custom:0000000b"
)

func storedProfile(id InteractionProfile, name string) CustomProfile {
	return CustomProfile{
		ID: id, Name: name, AllowReact: true, AllowReply: false,
		ReactionThreshold: 0.35, ReplyThreshold: 0.45, RelevanceWeight: 0.4, ContributionWeight: 0.6,
		IntrusionPenalty: 0.25, ReactionSuitabilityMin: 0.5, ReplySuitabilityMin: 0.55, MaxIntrusion: 0.8,
		// Bookkeeping a backup must not carry.
		Revision: 7, UpdatedBy: 99,
	}
}

func profileBackupService(profiles ...CustomProfile) (*Service, *profileBackupStore) {
	store := &profileBackupStore{stubStore: seededBackupStore(), profiles: profiles}

	return backupService(store.stubStore).withStore(store), store
}

// withStore points a test service at another store.
func (s *Service) withStore(store Store) *Service {
	s.store = store

	return s
}

func TestExportCarriesCustomProfilesWithoutBookkeeping(t *testing.T) {
	svc, _ := profileBackupService(storedProfile(livelyProfileID, "Lively"), storedProfile(calmProfileID, "Calm"))

	snap, err := svc.ExportSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if len(snap.CustomProfiles) != 2 || snap.CustomProfiles[0].ID != livelyProfileID || snap.CustomProfiles[1].ID != calmProfileID {
		t.Fatalf("profiles = %+v, want both, in ID order", snap.CustomProfiles)
	}
	if got := snap.CustomProfiles[0]; got.Name != "Lively" || !got.AllowReact || got.AllowReply || got.ReplySuitabilityMin != 0.55 {
		t.Errorf("profile = %+v", got)
	}

	encoded, err := EncodeSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"revision", "updated_by", "updated_at", "created_at", "99"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Errorf("the payload contains %q: %s", forbidden, encoded)
		}
	}
}

// goldenPre8Payload is a payload as the version before custom profiles wrote
// it: schema 1 with an empty custom_profiles list. It must keep importing.
const goldenPre8Payload = `{"schema":1,"app_version":"v0.35.0","exported_at":"2026-12-12T10:00:00Z","global":{"language":"German"},"chats":[{"chat_id":-100,"settings":{"interaction_profile":"talk_low"}}],"prompts":[],"access":{"policy":"allowlist","allowlist":[-5]},"custom_profiles":[]}`

func TestAnEmptyCustomProfilesFileStillImports(t *testing.T) {
	ctx := context.Background()
	svc, store := profileBackupService(storedProfile(livelyProfileID, "Lively"))

	snap, err := DecodeSnapshot([]byte(goldenPre8Payload))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(snap.CustomProfiles) != 0 {
		t.Fatalf("profiles = %+v", snap.CustomProfiles)
	}
	if err := svc.ValidateSnapshot(snap); err != nil {
		t.Fatalf("validate: %v", err)
	}

	fingerprint, err := svc.Fingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ReplaceConfiguration(ctx, snap, fingerprint, 7); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if len(store.profiles) != 0 {
		t.Errorf("an empty list leaves profiles %+v, want none: the file is the whole configuration", store.profiles)
	}
}

func TestEncodedProfilesMatchTheGoldenPayload(t *testing.T) {
	encoded, err := EncodeSnapshot(Snapshot{
		Schema: SnapshotSchema,
		CustomProfiles: []SnapshotProfile{{
			ID: livelyProfileID, Name: "Lively", AllowReact: true, ReactionThreshold: 0.35, ReplyThreshold: 0.45,
			RelevanceWeight: 0.4, ContributionWeight: 0.6, IntrusionPenalty: 0.25,
			ReactionSuitabilityMin: 0.5, ReplySuitabilityMin: 0.55, MaxIntrusion: 0.8,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	const want = `{"schema":1,"app_version":"","exported_at":"0001-01-01T00:00:00Z","global":{},"chats":[],"prompts":[],"access":{"policy":"","allowlist":[]},` +
		`"custom_profiles":[{"id":"custom:0000000a","name":"Lively","allow_react":true,"allow_reply":false,"reaction_threshold":0.35,"reply_threshold":0.45,` +
		`"relevance_weight":0.4,"contribution_weight":0.6,"intrusion_penalty":0.25,"reaction_suitability_min":0.5,"reply_suitability_min":0.55,"max_intrusion":0.8}]}`
	if string(encoded) != want {
		t.Fatalf("payload:\n got %s\nwant %s", encoded, want)
	}

	decoded, err := DecodeSnapshot(encoded)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(decoded.CustomProfiles) != 1 || decoded.CustomProfiles[0].Name != "Lively" {
		t.Errorf("decoded = %+v", decoded.CustomProfiles)
	}

	withExtra := strings.Replace(want, `"name":"Lively"`, `"name":"Lively","revision":3`, 1)
	if _, err := DecodeSnapshot([]byte(withExtra)); err == nil {
		t.Error("an unknown profile field must be refused")
	}
}

func problemsOf(t *testing.T, err error) []SnapshotProblem {
	t.Helper()

	var invalid *SnapshotInvalidError
	if !errors.As(err, &invalid) {
		t.Fatalf("err = %v, want *SnapshotInvalidError", err)
	}

	return invalid.Problems
}

func hasProblem(problems []SnapshotProblem, section string, chatID int64, name, contains string) bool {
	for _, problem := range problems {
		if problem.Section == section && problem.ChatID == chatID && problem.Name == name && strings.Contains(problem.Message, contains) {
			return true
		}
	}

	return false
}

func TestValidateSnapshotRequiresEveryReferencedCustomProfile(t *testing.T) {
	svc, _ := profileBackupService()

	snap := Snapshot{
		Schema: SnapshotSchema, Access: SnapshotAccess{Policy: AccessPolicyAllowlist},
		Global: map[string]string{"default_interaction_profile": livelyProfileID},
		Chats: []SnapshotChat{
			{ChatID: -1, Settings: map[string]string{"interaction_profile": calmProfileID}},
			{ChatID: -2, Settings: map[string]string{"interaction_profile": "talk_low"}},
		},
		CustomProfiles: []SnapshotProfile{snapshotProfileOf(storedProfile(livelyProfileID, "Lively"))},
	}

	problems := problemsOf(t, svc.ValidateSnapshot(snap))
	if len(problems) != 1 || !hasProblem(problems, ProblemChat, -1, "interaction_profile", calmProfileID) {
		t.Fatalf("problems = %+v, want only the chat -1 reference to the missing profile", problems)
	}

	// A global reference to a profile the file lacks is refused too.
	snap.CustomProfiles = nil
	problems = problemsOf(t, svc.ValidateSnapshot(snap))
	if !hasProblem(problems, ProblemGlobal, 0, "default_interaction_profile", livelyProfileID) ||
		!hasProblem(problems, ProblemChat, -1, "interaction_profile", calmProfileID) {
		t.Fatalf("problems = %+v", problems)
	}

	// Present in the file: valid, including a profile nothing refers to.
	snap.CustomProfiles = []SnapshotProfile{
		snapshotProfileOf(storedProfile(livelyProfileID, "Lively")),
		snapshotProfileOf(storedProfile(calmProfileID, "Calm")),
		snapshotProfileOf(storedProfile("custom:0000000c", "Unused")),
	}
	if err := svc.ValidateSnapshot(snap); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

func TestValidateSnapshotChecksTheProfilesLikeTheEditor(t *testing.T) {
	svc, _ := profileBackupService()

	bad := func(mutate func(p *SnapshotProfile)) SnapshotProfile {
		profile := snapshotProfileOf(storedProfile(calmProfileID, "Calm"))
		mutate(&profile)

		return profile
	}
	snap := Snapshot{
		Schema: SnapshotSchema, Access: SnapshotAccess{Policy: AccessPolicyAllowlist},
		CustomProfiles: []SnapshotProfile{
			snapshotProfileOf(storedProfile(livelyProfileID, "Lively")),
			snapshotProfileOf(storedProfile(livelyProfileID, "Twice")),                         // duplicate ID
			bad(func(p *SnapshotProfile) { p.ID = "talk_low" }),                                // not a custom ID
			bad(func(p *SnapshotProfile) { p.ID = "custom:0000000d"; p.Name = "LIVELY" }),      // name taken, ignoring case
			bad(func(p *SnapshotProfile) { p.ID = "custom:0000000e"; p.Name = "Talk (high)" }), // a built-in's name
			bad(func(p *SnapshotProfile) { p.ID = "custom:0000000f"; p.Name = " " }),           // blank name
			bad(func(p *SnapshotProfile) { p.ID = "custom:00000010"; p.ReplyThreshold = 1.5 }), // out of range
			bad(func(p *SnapshotProfile) { p.ID = "custom:00000011"; p.RelevanceWeight = 0.9 }),
			bad(func(p *SnapshotProfile) { p.ID = "custom:00000012"; p.ReactionThreshold = 0.9; p.ReplyThreshold = 0.1 }),
		},
	}

	problems := problemsOf(t, svc.ValidateSnapshot(snap))
	for _, want := range []struct{ name, contains string }{
		{livelyProfileID, "more than once"},
		{"talk_low", "profile id"},
		{"custom:0000000d", "used by another"},
		{"custom:0000000e", "taken"},
		{"custom:0000000f", "name"},
		{"custom:00000010", "reply_threshold"},
		{"custom:00000011", "sum to 1"},
		{"custom:00000012", "reaction threshold"},
	} {
		if !hasProblem(problems, ProblemCustomProfiles, 0, want.name, want.contains) {
			t.Errorf("missing problem %+v in %+v", want, problems)
		}
	}
}

func TestDiffSnapshotListsProfileAddsChangesAndRemovals(t *testing.T) {
	lively := snapshotProfileOf(storedProfile(livelyProfileID, "Lively"))
	calm := snapshotProfileOf(storedProfile(calmProfileID, "Calm"))
	gone := snapshotProfileOf(storedProfile("custom:0000000c", "Gone"))

	tuned := lively
	tuned.MaxIntrusion = 0.7 // a change a thresholds-only summary would hide
	renamed := calm
	renamed.Name = "Quiet"

	current := Snapshot{Schema: 1, CustomProfiles: []SnapshotProfile{lively, calm, gone}}
	incoming := Snapshot{Schema: 1, CustomProfiles: []SnapshotProfile{tuned, renamed, snapshotProfileOf(storedProfile("custom:0000000d", "New"))}}

	var got []SnapshotChange
	for _, change := range DiffSnapshot(current, incoming) {
		if change.Section == SectionProfile {
			got = append(got, change)
		}
	}

	if len(got) != 4 {
		t.Fatalf("profile changes = %+v", got)
	}
	want := []struct {
		id   InteractionProfile
		kind SnapshotChangeKind
		name string
	}{
		{livelyProfileID, ChangeChanged, "Lively"},
		{calmProfileID, ChangeChanged, "Quiet"},
		{"custom:0000000c", ChangeRemoved, "Gone"},
		{"custom:0000000d", ChangeAdded, "New"},
	}
	for i, w := range want {
		if got[i].ProfileID != w.id || got[i].Kind != w.kind || got[i].Name != w.name {
			t.Errorf("change %d = %+v, want %+v", i, got[i], w)
		}
	}
	if got[0].Before == got[0].After {
		t.Errorf("a changed coefficient must show in the summary: %q", got[0].After)
	}

	if len(DiffSnapshot(current, current)) != 0 {
		t.Error("identical profile sets must not differ")
	}
}

func TestFingerprintFollowsTheCustomProfiles(t *testing.T) {
	ctx := context.Background()
	svc, store := profileBackupService(storedProfile(livelyProfileID, "Lively"))

	before, err := svc.Fingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Bookkeeping alone does not change it.
	store.profiles[0].Revision, store.profiles[0].UpdatedBy = 12, 5
	if got, _ := svc.Fingerprint(ctx); got != before {
		t.Error("revision and author must not change the fingerprint")
	}

	store.profiles[0].MaxIntrusion = 0.7
	if got, _ := svc.Fingerprint(ctx); got == before {
		t.Error("a profile coefficient must change the fingerprint")
	}
}

func TestReplaceConfigurationWritesTheProfilesAndReloadsTheCatalogBeforeTheHooks(t *testing.T) {
	ctx := context.Background()
	svc, store := profileBackupService(storedProfile(calmProfileID, "Calm"))

	var order []string
	svc.OnProfilesChanged(func(context.Context) error {
		order = append(order, "profiles")

		return nil
	})
	svc.OnGlobalSettingChanged(func(_ context.Context, field, _ string, _ int64) {
		order = append(order, field)
	})

	fingerprint, err := svc.Fingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := svc.ExportSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snap.CustomProfiles = []SnapshotProfile{snapshotProfileOf(storedProfile(livelyProfileID, "Lively"))}
	snap.Global["default_interaction_profile"] = livelyProfileID
	snap.Chats = []SnapshotChat{{ChatID: -7, Settings: map[string]string{"interaction_profile": livelyProfileID}}}

	if err := svc.ReplaceConfiguration(ctx, snap, fingerprint, 42); err != nil {
		t.Fatalf("replace: %v", err)
	}

	if len(store.profiles) != 1 || store.profiles[0].ID != livelyProfileID {
		t.Fatalf("stored profiles = %+v, want Lively only (Calm is not in the file)", store.profiles)
	}
	if got := store.replaced[0].Profiles; len(got) != 1 || got[0].Name != "Lively" {
		t.Errorf("replacement profiles = %+v", got)
	}
	if want := []string{"profiles", "default_interaction_profile"}; !reflect.DeepEqual(order, want) {
		t.Errorf("order = %v, want %v: the catalog must reload before a hook looks a profile up", order, want)
	}
}

func TestReplaceConfigurationRefusesAMissingProfileWithoutWriting(t *testing.T) {
	ctx := context.Background()
	svc, store := profileBackupService()

	fingerprint, _ := svc.Fingerprint(ctx)
	snap, _ := svc.ExportSnapshot(ctx)
	snap.Global["default_interaction_profile"] = livelyProfileID

	problems := problemsOf(t, svc.ReplaceConfiguration(ctx, snap, fingerprint, 42))
	if !hasProblem(problems, ProblemGlobal, 0, "default_interaction_profile", livelyProfileID) {
		t.Fatalf("problems = %+v", problems)
	}
	if len(store.replaced) != 0 {
		t.Error("nothing may be written")
	}
}

func TestImportDetailCountsTheProfiles(t *testing.T) {
	snap := Snapshot{CustomProfiles: []SnapshotProfile{{ID: livelyProfileID}, {ID: calmProfileID}}}

	if got, want := importDetail(3, snap), "global fields changed: 3; snapshot holds 0 chats with overrides, 0 prompts, 0 allowlist entries, 2 custom profiles"; got != want {
		t.Errorf("detail = %q, want %q", got, want)
	}
}

// nameCollisions are pairs the editor treats as one name (strings.EqualFold)
// or as two, including the ones strings.ToLower gets the other way round.
var nameCollisions = []struct {
	a, b string
	same bool
}{
	{"Lively", "LIVELY", true},
	{"İzmir", "Izmir", false}, // ToLower folds them together, EqualFold does not
	{"ſilent", "Silent", true},
	{"σ", "ς", true}, // ToLower keeps them apart, EqualFold folds them
	{"Kelvin", "Kelvin", true},
	{"Calm", "Quiet", false},
}

func TestProfileNameKeyAgreesWithTheEditorsComparison(t *testing.T) {
	for _, tc := range nameCollisions {
		if got := ProfileNamesEqual(tc.a, tc.b); got != tc.same {
			t.Errorf("ProfileNamesEqual(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.same)
		}
		if got := profileNameKey(tc.a) == profileNameKey(tc.b); got != tc.same {
			t.Errorf("profileNameKey(%q) == profileNameKey(%q) is %v, the editor says %v", tc.a, tc.b, got, tc.same)
		}
	}
}

func TestBackupAndEditorRefuseTheSameNameCollisions(t *testing.T) {
	ctx := context.Background()

	for _, tc := range nameCollisions {
		first := storedProfile(livelyProfileID, tc.a)
		svc, _ := profileBackupService(first)

		// The editor's check.
		store := &profileBackupStore{stubStore: seededBackupStore(), profiles: []CustomProfile{first}}
		editorRefuses := errors.Is(svc.ensureProfileNameFree(ctx, store, calmProfileID, tc.b), ErrProfileNameTaken)

		// The backup validator's check.
		snap := Snapshot{
			Schema: SnapshotSchema, Access: SnapshotAccess{Policy: AccessPolicyAllowlist},
			CustomProfiles: []SnapshotProfile{
				snapshotProfileOf(first),
				snapshotProfileOf(storedProfile(calmProfileID, tc.b)),
			},
		}
		backupRefuses := svc.ValidateSnapshot(snap) != nil

		if editorRefuses != tc.same || backupRefuses != tc.same {
			t.Errorf("%q vs %q: editor refuses %v, backup refuses %v, want both %v", tc.a, tc.b, editorRefuses, backupRefuses, tc.same)
		}
	}
}

func TestProfileSummaryShowsDifferencesPastFourDigits(t *testing.T) {
	a := snapshotProfileOf(storedProfile(livelyProfileID, "Lively"))
	b := a
	b.IntrusionPenalty = a.IntrusionPenalty + 0.00001

	if a.Summary() == b.Summary() {
		t.Fatalf("a changed coefficient prints alike: %q", a.Summary())
	}
}
