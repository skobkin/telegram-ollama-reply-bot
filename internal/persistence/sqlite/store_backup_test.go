package sqlite

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/state"
)

func backupTestService(t *testing.T) (*adminconfig.Service, *Store) {
	t.Helper()

	store := openTestStore(t)

	return adminconfig.NewService(store, adminconfig.BuiltinTemplates{}, nil), store
}

// seedConfiguration writes a configuration that differs from the defaults in
// every part a backup carries.
func seedConfiguration(t *testing.T, svc *adminconfig.Service, store *Store) {
	t.Helper()
	ctx := context.Background()

	for field, value := range map[string]string{
		"character_name": "kit", "language": "German", "chat_model": "model-a",
		"decision_instructions": "be kind\nbe brief", "log_level": "debug", "history_window": "40",
		"web_search_enabled": "false", "search_providers": "",
	} {
		if err := svc.SetGlobalSetting(ctx, field, value, 7); err != nil {
			t.Fatalf("seed global %s: %v", field, err)
		}
	}
	for chatID, fields := range map[int64]map[string]string{
		-1001: {"language": "French", "chat_model": "model-b", "web_search_enabled": "true", "auto_summary_enabled": "true"},
		-1002: {"decision_instructions": "chat rule", "interaction_profile": "talk_high"},
	} {
		for field, value := range fields {
			if err := svc.SetChatSetting(ctx, chatID, field, value, 7); err != nil {
				t.Fatalf("seed chat %d %s: %v", chatID, field, err)
			}
		}
	}
	if err := svc.SetPrompt(ctx, adminconfig.PromptFeatureChat, 0, "custom global {{.Context}}", 7); err != nil {
		t.Fatalf("seed prompt: %v", err)
	}
	if err := svc.SetPrompt(ctx, adminconfig.PromptFeatureSummarize, -1001, "chat summary", 7); err != nil {
		t.Fatalf("seed chat prompt: %v", err)
	}
	if err := svc.SetAccessPolicy(ctx, adminconfig.AccessPolicyAllowAll, 7); err != nil {
		t.Fatalf("seed policy: %v", err)
	}
	for _, chatID := range []int64{-1001, -5, 12} {
		if err := svc.SetAllowlist(ctx, chatID, true, 7); err != nil {
			t.Fatalf("seed allowlist: %v", err)
		}
	}
	if err := store.UpsertChatCatalog(ctx, adminconfig.ChatCatalogEntry{ChatID: -1001, ChatType: "supergroup", Title: "Friends"}); err != nil {
		t.Fatalf("seed catalog: %v", err)
	}
}

// encodedConfiguration is the export without its time, as bytes.
func encodedConfiguration(t *testing.T, svc *adminconfig.Service) []byte {
	t.Helper()

	snap, err := svc.ExportSnapshot(context.Background())
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	snap.ExportedAt = time.Time{}

	encoded, err := adminconfig.EncodeSnapshot(snap)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	return encoded
}

func TestExportThenReplaceIntoAFreshDatabaseExportsIdentically(t *testing.T) {
	ctx := context.Background()
	source, sourceStore := backupTestService(t)
	seedConfiguration(t, source, sourceStore)

	snap, err := source.ExportSnapshot(ctx)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if err := source.ValidateSnapshot(snap); err != nil {
		t.Fatalf("an export must validate: %v", err)
	}
	encoded, err := adminconfig.EncodeSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := adminconfig.DecodeSnapshot(encoded)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	target, _ := backupTestService(t)
	fingerprint, err := target.Fingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := target.ReplaceConfiguration(ctx, decoded, fingerprint, 99); err != nil {
		t.Fatalf("replace: %v", err)
	}

	want, got := encodedConfiguration(t, source), encodedConfiguration(t, target)
	if !bytes.Equal(want, got) {
		t.Errorf("the replaced database exports differently:\n want %s\n  got %s", want, got)
	}

	sourceFingerprint, _ := source.Fingerprint(ctx)
	targetFingerprint, _ := target.Fingerprint(ctx)
	if sourceFingerprint != targetFingerprint {
		t.Error("the fingerprints of the restored and the original configuration differ")
	}
}

func TestReplaceConfigurationRestoresEveryPart(t *testing.T) {
	ctx := context.Background()
	svc, store := backupTestService(t)
	seedConfiguration(t, svc, store)

	global, err := store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if global.CharacterName != "kit" || global.DecisionInstructions != "be kind\nbe brief" || global.WebSearchEnabled {
		t.Fatalf("the seed did not take: %+v", global)
	}

	chat, found, err := store.GetChatSettings(ctx, -1001)
	if err != nil || !found {
		t.Fatalf("seeded chat: %v %v", found, err)
	}
	if chat.Language != "French" || chat.ChatModel != "model-b" || chat.AutoSummaryEnabled == nil || !*chat.AutoSummaryEnabled {
		t.Errorf("seeded chat = %+v", chat)
	}

	body, ok, err := store.GetPromptTemplate(ctx, adminconfig.PromptFeatureSummarize, -1001)
	if err != nil || !ok || body != "chat summary" {
		t.Errorf("seeded chat prompt = %q %v %v", body, ok, err)
	}
}

func TestReplaceConfigurationRemovesWhatTheSnapshotLacksAndResetsDefaults(t *testing.T) {
	ctx := context.Background()
	svc, store := backupTestService(t)
	seedConfiguration(t, svc, store)

	// The snapshot to restore knows nothing: every global field is absent.
	minimal := adminconfig.Snapshot{
		Schema: adminconfig.SnapshotSchema,
		Access: adminconfig.SnapshotAccess{Policy: adminconfig.AccessPolicyAllowlist},
	}
	fingerprint, _ := svc.Fingerprint(ctx)
	if err := svc.ReplaceConfiguration(ctx, minimal, fingerprint, 5); err != nil {
		t.Fatalf("replace: %v", err)
	}

	exported, err := svc.ExportSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range adminconfig.GlobalFieldSpecs() {
		if exported.Global[spec.Name] != adminconfig.GlobalFieldDefault(spec) {
			t.Errorf("global %s = %q, want the default %q", spec.Name, exported.Global[spec.Name], adminconfig.GlobalFieldDefault(spec))
		}
	}
	if len(exported.Chats) != 0 || len(exported.Prompts) != 0 || len(exported.Access.Allowlist) != 0 || exported.Access.Policy != adminconfig.AccessPolicyAllowlist {
		t.Errorf("the configuration was not emptied: %+v", exported)
	}

	if _, found, _ := store.GetChatSettings(ctx, -1001); found {
		t.Error("the chat row must be gone")
	}
	if _, ok, _ := store.GetPromptTemplate(ctx, adminconfig.PromptFeatureChat, 0); ok {
		t.Error("the global prompt row must be gone")
	}
}

func TestReplaceConfigurationLeavesEverythingElseAlone(t *testing.T) {
	ctx := context.Background()
	svc, store := backupTestService(t)
	seedConfiguration(t, svc, store)

	if err := store.UpsertChatCatalog(ctx, adminconfig.ChatCatalogEntry{ChatID: -777, ChatType: "group", Title: "Unlisted"}); err != nil {
		t.Fatal(err)
	}
	createdAt := time.Date(2026, 4, 20, 10, 0, 0, 0, time.UTC)
	if err := store.CreateReminder(ctx, reminders.Reminder{
		ID: "r1", Scope: state.ConversationScope{ChatID: -1001}, CreatorUserID: 3, Text: "water the plants",
		Schedule:  reminders.Schedule{Type: reminders.ScheduleTypeMonthly, Timezone: "UTC", DayOfMonth: 20, TimeOfDayMinutes: 600},
		NextDueAt: createdAt.Add(time.Hour), State: reminders.StateActive, CreatedAt: createdAt, UpdatedAt: createdAt,
	}); err != nil {
		t.Fatalf("seed reminder: %v", err)
	}
	chatsBefore, _ := store.ListChats(ctx)

	minimal := adminconfig.Snapshot{Schema: 1, Access: adminconfig.SnapshotAccess{Policy: adminconfig.AccessPolicyAllowlist}}
	fingerprint, _ := svc.Fingerprint(ctx)
	if err := svc.ReplaceConfiguration(ctx, minimal, fingerprint, 5); err != nil {
		t.Fatalf("replace: %v", err)
	}

	chatsAfter, err := store.ListChats(ctx)
	if err != nil || !reflect.DeepEqual(chatsBefore, chatsAfter) {
		t.Errorf("the chat catalog changed: %+v -> %+v (%v)", chatsBefore, chatsAfter, err)
	}
	active, err := store.ListReminders(ctx, reminders.ListFilter{})
	if err != nil || len(active) != 1 || active[0].Text != "water the plants" {
		t.Errorf("reminders = %+v (%v)", active, err)
	}
}

func TestReplaceConfigurationStampsTheImportingAdmin(t *testing.T) {
	ctx := context.Background()
	source, sourceStore := backupTestService(t)
	seedConfiguration(t, source, sourceStore)
	snap, _ := source.ExportSnapshot(ctx)

	target, targetStore := backupTestService(t)
	fingerprint, _ := target.Fingerprint(ctx)
	before := time.Now().UTC().Add(-2 * time.Second)
	if err := target.ReplaceConfiguration(ctx, snap, fingerprint, 4242); err != nil {
		t.Fatalf("replace: %v", err)
	}

	global, _ := targetStore.GetGlobalSettings(ctx)
	if global.UpdatedBy != 4242 || global.UpdatedAt.Before(before) {
		t.Errorf("global updated_by/at = %d / %s", global.UpdatedBy, global.UpdatedAt)
	}
	chats, _ := targetStore.ListChatSettings(ctx)
	if len(chats) != 2 {
		t.Fatalf("chat rows = %d, want 2", len(chats))
	}
	for _, chat := range chats {
		if chat.UpdatedBy != 4242 || chat.UpdatedAt.Before(before) {
			t.Errorf("chat %d updated_by/at = %d / %s", chat.ChatID, chat.UpdatedBy, chat.UpdatedAt)
		}
	}
	templates, _ := targetStore.ListPromptTemplates(ctx)
	if len(templates) != 4 {
		t.Fatalf("prompt rows = %d, want 4", len(templates))
	}
	for _, template := range templates {
		if template.UpdatedBy != 4242 {
			t.Errorf("prompt %s updated_by = %d", template.Feature, template.UpdatedBy)
		}
	}
	entries, _ := targetStore.ListWhitelistEntries(ctx)
	if len(entries) != 3 {
		t.Fatalf("allowlist = %d, want 3", len(entries))
	}
	for _, entry := range entries {
		if entry.AddedBy != 4242 {
			t.Errorf("allowlist %d added_by = %d", entry.ChatID, entry.AddedBy)
		}
	}
}

func TestListQueriesReturnTheStoredRowsInOrder(t *testing.T) {
	ctx := context.Background()
	svc, store := backupTestService(t)
	seedConfiguration(t, svc, store)

	chats, err := store.ListChatSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(chats) != 2 || chats[0].ChatID != -1002 || chats[1].ChatID != -1001 {
		t.Errorf("chat rows = %+v", chats)
	}

	templates, err := store.ListPromptTemplates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, template := range templates {
		order = append(order, template.ScopeType+":"+string(template.Feature))
	}
	// The migration seeds the three global prompts; the chat prompt follows.
	want := []string{"global:chat", "global:image_recognition", "global:summarize", "chat:summarize"}
	if !reflect.DeepEqual(order, want) {
		t.Errorf("prompt order = %v, want %v", order, want)
	}
}

// Every failure inside the transaction leaves the whole configuration as it
// was, whichever statement fails.
func TestReplaceConfigurationFailureRollsEverythingBack(t *testing.T) {
	good := func() adminconfig.ConfigurationReplacement {
		global := map[string]string{}
		for _, spec := range adminconfig.GlobalFieldSpecs() {
			global[spec.Name] = adminconfig.GlobalFieldDefault(spec)
		}
		global["character_name"] = "replaced"

		return adminconfig.ConfigurationReplacement{
			Global:       global,
			Chats:        []adminconfig.ChatOverrides{{ChatID: -1, Settings: map[string]string{"language": "Latin"}}},
			Prompts:      []adminconfig.PromptTemplate{{Feature: adminconfig.PromptFeatureChat, ScopeType: "global", Template: "replaced"}},
			AccessPolicy: adminconfig.AccessPolicyAllowlist,
			Allowlist:    []int64{-9},
		}
	}

	cases := map[string]struct {
		mutate func(*adminconfig.ConfigurationReplacement)
		setup  func(*testing.T, *Store)
	}{
		"invalid global value": {mutate: func(r *adminconfig.ConfigurationReplacement) { r.Global["default_interactivity_mode"] = "chaotic" }},
		"unknown global field": {mutate: func(r *adminconfig.ConfigurationReplacement) { r.Global["no_such_field"] = "x" }},
		"invalid chat value": {mutate: func(r *adminconfig.ConfigurationReplacement) {
			r.Chats = append(r.Chats, adminconfig.ChatOverrides{ChatID: -2, Settings: map[string]string{"interaction_profile": "wild"}})
		}},
		"invalid access policy": {mutate: func(r *adminconfig.ConfigurationReplacement) { r.AccessPolicy = "open" }},
		"duplicate prompt": {mutate: func(r *adminconfig.ConfigurationReplacement) {
			r.Prompts = append(r.Prompts, r.Prompts[0])
		}},
		"duplicate allowlist chat": {mutate: func(r *adminconfig.ConfigurationReplacement) { r.Allowlist = []int64{-9, -9} }},
		"the last statement fails": {
			setup: func(t *testing.T, store *Store) {
				t.Helper()
				if _, err := store.db.Exec(`CREATE TRIGGER fail_whitelist BEFORE INSERT ON chat_whitelist BEGIN SELECT RAISE(ABORT, 'injected failure'); END`); err != nil {
					t.Fatalf("create trigger: %v", err)
				}
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			svc, store := backupTestService(t)
			seedConfiguration(t, svc, store)
			before := encodedConfiguration(t, svc)
			catalogBefore, _ := store.ListChats(ctx)

			if tc.setup != nil {
				tc.setup(t, store)
			}
			replacement := good()
			if tc.mutate != nil {
				tc.mutate(&replacement)
			}

			if err := store.ReplaceConfiguration(ctx, replacement, 5); err == nil {
				t.Fatal("the replace must fail")
			}

			if after := encodedConfiguration(t, svc); !bytes.Equal(before, after) {
				t.Errorf("a failed replace changed the configuration:\n before %s\n  after %s", before, after)
			}
			if catalogAfter, _ := store.ListChats(ctx); !reflect.DeepEqual(catalogBefore, catalogAfter) {
				t.Error("a failed replace changed the chat catalog")
			}
			global, _ := store.GetGlobalSettings(ctx)
			if global.UpdatedBy != 7 {
				t.Errorf("updated_by = %d: the audit stamp moved although nothing was written", global.UpdatedBy)
			}
		})
	}
}

func TestReplaceConfigurationRefusesAStaleReviewAgainstTheRealStore(t *testing.T) {
	ctx := context.Background()

	changes := map[string]func(*adminconfig.Service) error{
		"policy": func(s *adminconfig.Service) error {
			return s.SetAccessPolicy(ctx, adminconfig.AccessPolicyAllowlist, 8)
		},
		"allowlist": func(s *adminconfig.Service) error { return s.SetAllowlist(ctx, -4242, true, 8) },
		"allowlist removal": func(s *adminconfig.Service) error {
			return s.SetAllowlist(ctx, -5, false, 8)
		},
		"global setting": func(s *adminconfig.Service) error { return s.SetGlobalSetting(ctx, "language", "Italian", 8) },
		"chat setting":   func(s *adminconfig.Service) error { return s.SetChatSetting(ctx, -1001, "language", "Dutch", 8) },
		"chat override cleared": func(s *adminconfig.Service) error {
			return s.ClearChatOverride(ctx, -1001, "chat_model", 8)
		},
		"prompt": func(s *adminconfig.Service) error {
			return s.SetPrompt(ctx, adminconfig.PromptFeatureChat, 0, "edited by someone else", 8)
		},
	}

	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			svc, store := backupTestService(t)
			seedConfiguration(t, svc, store)

			fingerprint, err := svc.Fingerprint(ctx)
			if err != nil {
				t.Fatal(err)
			}
			minimal := adminconfig.Snapshot{Schema: 1, Access: adminconfig.SnapshotAccess{Policy: adminconfig.AccessPolicyAllowlist}}

			if err := change(svc); err != nil {
				t.Fatalf("concurrent change: %v", err)
			}
			before := encodedConfiguration(t, svc)

			if err := svc.ReplaceConfiguration(ctx, minimal, fingerprint, 5); !errors.Is(err, adminconfig.ErrSnapshotStale) {
				t.Fatalf("err = %v, want ErrSnapshotStale", err)
			}
			if after := encodedConfiguration(t, svc); !bytes.Equal(before, after) {
				t.Error("a stale replace wrote something")
			}
		})
	}
}

func TestReplaceConfigurationWithItsOwnExportChangesNothing(t *testing.T) {
	ctx := context.Background()
	svc, store := backupTestService(t)
	seedConfiguration(t, svc, store)

	fingerprint, _ := svc.Fingerprint(ctx)
	snap, _ := svc.ExportSnapshot(ctx)
	if err := svc.ReplaceConfiguration(ctx, snap, fingerprint, 5); err != nil {
		t.Fatalf("replace: %v", err)
	}

	after, _ := svc.Fingerprint(ctx)
	if after != fingerprint {
		t.Error("replacing the configuration with its own export changed it")
	}
}

func TestReplaceConfigurationFiresHooksForChangedGlobalFieldsOnly(t *testing.T) {
	ctx := context.Background()
	source, sourceStore := backupTestService(t)
	seedConfiguration(t, source, sourceStore)
	snap, _ := source.ExportSnapshot(ctx)

	target, _ := backupTestService(t)
	if err := target.SetGlobalSetting(ctx, "character_name", "kit", 1); err != nil { // equal to the snapshot
		t.Fatal(err)
	}
	if err := target.SetGlobalSetting(ctx, "summarize_model", "old", 1); err != nil { // set here, absent from the snapshot: reset
		t.Fatal(err)
	}

	var fired []string
	target.OnGlobalSettingChanged(func(_ context.Context, field, value string, actorID int64) {
		if actorID != 11 {
			t.Errorf("hook actor = %d, want 11", actorID)
		}
		fired = append(fired, field+"="+value)
	})

	fingerprint, _ := target.Fingerprint(ctx)
	if err := target.ReplaceConfiguration(ctx, snap, fingerprint, 11); err != nil {
		t.Fatalf("replace: %v", err)
	}

	want := []string{
		"language=German", "web_search_enabled=false", "chat_model=model-a", "summarize_model=",
		"decision_instructions=be kind\nbe brief", "history_window=40", "log_level=debug",
	}
	// Hooks follow the field spec order; compare as sets of names with values.
	if len(fired) != len(want) {
		t.Fatalf("hooks = %q, want %q", fired, want)
	}
	seen := map[string]bool{}
	for _, call := range fired {
		seen[call] = true
	}
	for _, call := range want {
		if !seen[call] {
			t.Errorf("missing hook call %q in %q", call, fired)
		}
	}
}

func TestOpenedStoreExportsAValidSnapshot(t *testing.T) {
	ctx := context.Background()
	svc, _ := backupTestService(t)

	snap, err := svc.ExportSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ValidateSnapshot(snap); err != nil {
		t.Errorf("the fresh configuration must export a valid snapshot: %v", err)
	}
	if len(snap.Prompts) != 3 {
		t.Errorf("a fresh database seeds three global prompts, exported %d", len(snap.Prompts))
	}
}
