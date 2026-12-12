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

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/audit"
	"telegram-ollama-reply-bot/internal/interactivity"
)

// eventRecorder collects the events the configuration service reports.
type eventRecorder struct {
	mu     sync.Mutex
	events []audit.Event
	err    error
	// sources holds the source each event's context carried.
	sources []audit.Source
}

func (r *eventRecorder) Record(ctx context.Context, event audit.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.err != nil {
		return r.err
	}
	source, _ := audit.SourceFrom(ctx)
	r.sources = append(r.sources, source)
	r.events = append(r.events, event)

	return nil
}

// take returns the events recorded since the last call.
func (r *eventRecorder) take() []audit.Event {
	r.mu.Lock()
	defer r.mu.Unlock()

	events := r.events
	r.events, r.sources = nil, nil

	return events
}

func auditedService(t *testing.T) (*adminconfig.Service, *Store, *eventRecorder) {
	t.Helper()

	store := openTestStore(t)
	svc := adminconfig.NewService(store, adminconfig.BuiltinTemplates{
		adminconfig.PromptFeatureChat: "builtin chat",
	}, nil)
	recorder := &eventRecorder{}
	svc.SetAuditRecorder(recorder)

	return svc, store, recorder
}

// onlyEvent fails the test unless exactly one event was recorded.
func onlyEvent(t *testing.T, recorder *eventRecorder) audit.Event {
	t.Helper()

	events := recorder.take()
	if len(events) != 1 {
		t.Fatalf("recorded %d events, want exactly 1: %+v", len(events), events)
	}

	return events[0]
}

func noEvents(t *testing.T, recorder *eventRecorder) {
	t.Helper()

	if events := recorder.take(); len(events) != 0 {
		t.Fatalf("recorded %d events, want none: %+v", len(events), events)
	}
}

func TestSetGlobalSettingRecordsOneEventAndSkipsANoOp(t *testing.T) {
	ctx := context.Background()
	svc, store, recorder := auditedService(t)

	if err := svc.SetGlobalSetting(ctx, "language", "German", 7); err != nil {
		t.Fatal(err)
	}
	event := onlyEvent(t, recorder)
	want := audit.Event{
		ActorID: 7, Action: audit.ActionSettingSet, Scope: audit.ScopeGlobal, Target: "language",
		OldValue: "Russian", NewValue: "German",
	}
	if event != want {
		t.Fatalf("event = %+v, want %+v", event, want)
	}

	// The same value from another administrator changes nothing: no event, and
	// the stored updated_by stays with the administrator who made the change.
	if err := svc.SetGlobalSetting(ctx, "language", "German", 8); err != nil {
		t.Fatal(err)
	}
	noEvents(t, recorder)
	global, err := store.GetGlobalSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if global.UpdatedBy != 7 {
		t.Fatalf("updated_by = %d after a no-op write, want 7", global.UpdatedBy)
	}
}

func TestClearGlobalSettingRecordsAClearOnlyWhenSet(t *testing.T) {
	ctx := context.Background()
	svc, _, recorder := auditedService(t)

	if err := svc.ClearGlobalSetting(ctx, "chat_model", 7); err != nil {
		t.Fatal(err)
	}
	noEvents(t, recorder)

	if err := svc.SetGlobalSetting(ctx, "chat_model", "model-a", 7); err != nil {
		t.Fatal(err)
	}
	recorder.take()

	if err := svc.ClearGlobalSetting(ctx, "chat_model", 7); err != nil {
		t.Fatal(err)
	}
	event := onlyEvent(t, recorder)
	if event.Action != audit.ActionSettingClear || event.Target != "chat_model" || event.OldValue != "model-a" || event.NewValue != "" {
		t.Fatalf("clear event = %+v", event)
	}
}

func TestMultilineSettingIsRecordedAsFingerprintsOnly(t *testing.T) {
	ctx := context.Background()
	svc, _, recorder := auditedService(t)

	first, second := "be kind\nbe brief", "never mention\nthe secret plan"
	for _, body := range []string{first, second} {
		if err := svc.SetGlobalSetting(ctx, "decision_instructions", body, 7); err != nil {
			t.Fatal(err)
		}
	}
	events := recorder.take()
	if len(events) != 2 {
		t.Fatalf("events = %+v, want 2", events)
	}
	if events[0].OldValue != "" || events[0].NewValue != audit.Summarize(first) {
		t.Errorf("first event = %+v", events[0])
	}
	if events[1].OldValue != audit.Summarize(first) || events[1].NewValue != audit.Summarize(second) {
		t.Errorf("second event = %+v", events[1])
	}
	for _, event := range events {
		for _, text := range []string{"kind", "brief", "secret", "plan"} {
			if strings.Contains(event.OldValue+event.NewValue+event.Detail, text) {
				t.Errorf("event holds instruction text %q: %+v", text, event)
			}
		}
	}

	if err := svc.SetChatSetting(ctx, -1001, "decision_instructions", first, 7); err != nil {
		t.Fatal(err)
	}
	if event := onlyEvent(t, recorder); event.NewValue != audit.Summarize(first) || event.Action != audit.ActionChatOverrideSet {
		t.Errorf("chat instructions event = %+v", event)
	}
}

func TestChatOverridesRecordOneEventPerChangeAndSkipNoOps(t *testing.T) {
	ctx := context.Background()
	svc, store, recorder := auditedService(t)

	if err := svc.SetChatSetting(ctx, -1001, "language", "French", 7); err != nil {
		t.Fatal(err)
	}
	event := onlyEvent(t, recorder)
	want := audit.Event{
		ActorID: 7, Action: audit.ActionChatOverrideSet, Scope: audit.ScopeChat, ChatID: -1001,
		Target: "language", NewValue: "French",
	}
	if event != want {
		t.Fatalf("event = %+v, want %+v", event, want)
	}

	if err := svc.SetChatSetting(ctx, -1001, "language", "French", 8); err != nil {
		t.Fatal(err)
	}
	noEvents(t, recorder)
	chat, _, err := store.GetChatSettings(ctx, -1001)
	if err != nil {
		t.Fatal(err)
	}
	if chat.UpdatedBy != 7 {
		t.Fatalf("chat updated_by = %d after a no-op write, want 7", chat.UpdatedBy)
	}

	if err := svc.SetChatSetting(ctx, -1001, "language", "Spanish", 7); err != nil {
		t.Fatal(err)
	}
	if event := onlyEvent(t, recorder); event.OldValue != "French" || event.NewValue != "Spanish" {
		t.Fatalf("change event = %+v", event)
	}

	if err := svc.ClearChatOverride(ctx, -1001, "language", 7); err != nil {
		t.Fatal(err)
	}
	event = onlyEvent(t, recorder)
	if event.Action != audit.ActionChatOverrideClear || event.OldValue != "Spanish" || event.NewValue != "" || event.ChatID != -1001 {
		t.Fatalf("clear event = %+v", event)
	}

	// Clearing a field that is not overridden changes nothing.
	if err := svc.ClearChatOverride(ctx, -1001, "language", 7); err != nil {
		t.Fatal(err)
	}
	if err := svc.ClearChatOverride(ctx, -5, "gender", 7); err != nil {
		t.Fatal(err)
	}
	noEvents(t, recorder)
}

func TestBatchRecordsOneEventPerAppliedChange(t *testing.T) {
	ctx := context.Background()
	svc, _, recorder := auditedService(t)

	changes := []adminconfig.SettingChange{
		{Field: "character_name", Value: "kit", Before: adminconfig.StoredValue{Value: defaultCharacterName(t, svc)}},
		{Field: "language", Value: "German", Before: adminconfig.StoredValue{Value: "Russian"}},
		{Field: "chat_model", Value: "model-a"},
	}
	if err := svc.ApplyGlobalChanges(ctx, changes, 7); err != nil {
		t.Fatal(err)
	}
	events := recorder.take()
	if len(events) != 3 {
		t.Fatalf("a batch of 3 changes recorded %d events: %+v", len(events), events)
	}
	for _, event := range events {
		if event.Action != audit.ActionSettingSet || event.Scope != audit.ScopeGlobal || event.ActorID != 7 {
			t.Errorf("event = %+v", event)
		}
	}
	if events[1].Target != "language" || events[1].OldValue != "Russian" || events[1].NewValue != "German" {
		t.Errorf("language event = %+v", events[1])
	}

	// A batch of unchanged values records and writes nothing; a mixed batch
	// records only what changed.
	if err := svc.ApplyGlobalChanges(ctx, []adminconfig.SettingChange{
		{Field: "language", Value: "German", Before: adminconfig.StoredValue{Value: "German"}},
		{Field: "chat_model", Value: "model-b", Before: adminconfig.StoredValue{Value: "model-a"}},
	}, 7); err != nil {
		t.Fatal(err)
	}
	if event := onlyEvent(t, recorder); event.Target != "chat_model" || event.OldValue != "model-a" || event.NewValue != "model-b" {
		t.Errorf("mixed batch event = %+v", event)
	}

	if err := svc.ApplyChatChanges(ctx, -1001, []adminconfig.SettingChange{
		{Field: "language", Value: "French"},
		{Field: "gender", Value: "female"},
	}, 7); err != nil {
		t.Fatal(err)
	}
	chatEvents := recorder.take()
	if len(chatEvents) != 2 || chatEvents[0].Action != audit.ActionChatOverrideSet || chatEvents[0].ChatID != -1001 {
		t.Fatalf("chat batch events = %+v", chatEvents)
	}

	if err := svc.ApplyChatChanges(ctx, -1001, []adminconfig.SettingChange{
		{Field: "language", Clear: true, Before: adminconfig.StoredValue{Set: true, Value: "French"}},
		{Field: "gender", Clear: true, Before: adminconfig.StoredValue{Set: true, Value: "female"}},
		{Field: "chat_model", Clear: true},
	}, 7); err != nil {
		t.Fatal(err)
	}
	cleared := recorder.take()
	if len(cleared) != 2 || cleared[0].Action != audit.ActionChatOverrideClear || cleared[0].OldValue != "French" {
		t.Fatalf("chat clear batch events = %+v", cleared)
	}
}

func defaultCharacterName(t *testing.T, svc *adminconfig.Service) string {
	t.Helper()

	snap, err := svc.ExportSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	return snap.Global["character_name"]
}

func TestChatResetsRecordOneEventWithCounts(t *testing.T) {
	ctx := context.Background()
	svc, store, recorder := auditedService(t)

	// Nothing to reset: nothing is written or recorded.
	if err := svc.ClearAllChatOverrides(ctx, -1001, 7); err != nil {
		t.Fatal(err)
	}
	if err := svc.ClearChatSettingsKeepingInstructions(ctx, -1001, 7); err != nil {
		t.Fatal(err)
	}
	noEvents(t, recorder)

	seed := func() {
		for field, value := range map[string]string{"language": "French", "gender": "female", "decision_instructions": "chat rule"} {
			if err := svc.SetChatSetting(ctx, -1001, field, value, 7); err != nil {
				t.Fatal(err)
			}
		}
		recorder.take()
	}

	seed()
	if err := svc.ClearChatSettingsKeepingInstructions(ctx, -1001, 7); err != nil {
		t.Fatal(err)
	}
	event := onlyEvent(t, recorder)
	if event.Action != audit.ActionChatResetSettings || event.Scope != audit.ScopeChat || event.ChatID != -1001 || event.Detail != "overrides cleared: 2" {
		t.Fatalf("reset-settings event = %+v", event)
	}
	chat, _, _ := store.GetChatSettings(ctx, -1001)
	if chat.DecisionInstructions != "chat rule" {
		t.Fatalf("the instructions must survive: %+v", chat)
	}

	// Only the instructions are left: reset-settings has nothing to do, a full
	// reset clears them.
	if err := svc.ClearChatSettingsKeepingInstructions(ctx, -1001, 7); err != nil {
		t.Fatal(err)
	}
	noEvents(t, recorder)

	if err := svc.ClearAllChatOverrides(ctx, -1001, 7); err != nil {
		t.Fatal(err)
	}
	event = onlyEvent(t, recorder)
	if event.Action != audit.ActionChatResetAll || event.Detail != "overrides cleared: 1" {
		t.Fatalf("reset-all event = %+v", event)
	}

	seed()
	if err := svc.ClearAllChatOverrides(ctx, -1001, 7); err != nil {
		t.Fatal(err)
	}
	if event := onlyEvent(t, recorder); event.Detail != "overrides cleared: 3" {
		t.Fatalf("reset-all event = %+v", event)
	}
}

func TestPromptWritesRecordFingerprintsAndSkipNoOps(t *testing.T) {
	ctx := context.Background()
	svc, store, recorder := auditedService(t)
	feature := adminconfig.PromptFeatureChat

	// A fresh database already stores a global default prompt.
	initial, _, err := store.GetPromptTemplate(ctx, feature, 0)
	if err != nil {
		t.Fatal(err)
	}

	first, second := "first secret prompt {{.Context}}", "second secret prompt\n{{.Context}}"
	if err := svc.SetPrompt(ctx, feature, 0, first, 7); err != nil {
		t.Fatal(err)
	}
	event := onlyEvent(t, recorder)
	want := audit.Event{
		ActorID: 7, Action: audit.ActionPromptSet, Scope: audit.ScopeGlobal, Target: string(feature),
		OldValue: audit.Summarize(initial), NewValue: audit.Summarize(first),
	}
	if event != want {
		t.Fatalf("event = %+v, want %+v", event, want)
	}

	// The same body again: no event, no write (updated_by stays).
	if err := svc.SetPrompt(ctx, feature, 0, first, 8); err != nil {
		t.Fatal(err)
	}
	noEvents(t, recorder)
	templates, err := store.ListPromptTemplates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, template := range templates {
		if template.Feature == feature && template.ScopeType == adminconfig.SnapshotScopeGlobal && template.UpdatedBy != 7 {
			t.Fatalf("updated_by = %d after a no-op prompt write, want 7", template.UpdatedBy)
		}
	}

	if err := svc.SetPromptIfUnchanged(ctx, feature, 0, first, second, 7); err != nil {
		t.Fatal(err)
	}
	event = onlyEvent(t, recorder)
	if event.OldValue != audit.Summarize(first) || event.NewValue != audit.Summarize(second) {
		t.Fatalf("change event = %+v", event)
	}
	if err := svc.SetPromptIfUnchanged(ctx, feature, 0, second, second, 7); err != nil {
		t.Fatal(err)
	}
	noEvents(t, recorder)
	if err := svc.SetPromptIfUnchanged(ctx, feature, 0, first, "third", 7); !errors.Is(err, adminconfig.ErrPromptChanged) {
		t.Fatalf("stale write = %v, want ErrPromptChanged", err)
	}
	noEvents(t, recorder)

	if err := svc.SetPrompt(ctx, feature, -1001, "chat prompt", 7); err != nil {
		t.Fatal(err)
	}
	if event := onlyEvent(t, recorder); event.Scope != audit.ScopeChat || event.ChatID != -1001 || event.OldValue != "" {
		t.Fatalf("chat prompt event = %+v", event)
	}

	if err := svc.ResetChatPrompt(ctx, feature, -1001, 7); err != nil {
		t.Fatal(err)
	}
	event = onlyEvent(t, recorder)
	if event.Action != audit.ActionPromptReset || event.Scope != audit.ScopeChat || event.OldValue != audit.Summarize("chat prompt") || event.NewValue != "" {
		t.Fatalf("chat reset event = %+v", event)
	}
	if err := svc.ResetChatPrompt(ctx, feature, -1001, 7); err != nil {
		t.Fatal(err)
	}
	noEvents(t, recorder)

	if err := svc.RestoreBuiltinGlobalPrompt(ctx, feature, 7); err != nil {
		t.Fatal(err)
	}
	event = onlyEvent(t, recorder)
	if event.Action != audit.ActionPromptReset || event.Scope != audit.ScopeGlobal || event.OldValue != audit.Summarize(second) {
		t.Fatalf("global restore event = %+v", event)
	}
	if err := svc.RestoreBuiltinGlobalPrompt(ctx, feature, 7); err != nil {
		t.Fatal(err)
	}
	noEvents(t, recorder)
}

func TestAccessChangesRecordOneEventAndSkipNoOps(t *testing.T) {
	ctx := context.Background()
	svc, store, recorder := auditedService(t)

	// The default policy is allowlist.
	if err := svc.SetAccessPolicy(ctx, adminconfig.AccessPolicyAllowlist, 7); err != nil {
		t.Fatal(err)
	}
	noEvents(t, recorder)

	if err := svc.SetAccessPolicy(ctx, adminconfig.AccessPolicyAllowAll, 7); err != nil {
		t.Fatal(err)
	}
	event := onlyEvent(t, recorder)
	want := audit.Event{
		ActorID: 7, Action: audit.ActionAccessPolicy, Scope: audit.ScopeGlobal, Target: "access_policy",
		OldValue: "allowlist", NewValue: "allow_all",
	}
	if event != want {
		t.Fatalf("policy event = %+v, want %+v", event, want)
	}
	if err := svc.SetAccessPolicy(ctx, adminconfig.AccessPolicyAllowAll, 8); err != nil {
		t.Fatal(err)
	}
	noEvents(t, recorder)
	if global, _ := store.GetGlobalSettings(ctx); global.UpdatedBy != 7 {
		t.Fatalf("updated_by = %d after a no-op policy write, want 7", global.UpdatedBy)
	}

	if err := svc.SetAllowlist(ctx, -1001, true, 7); err != nil {
		t.Fatal(err)
	}
	event = onlyEvent(t, recorder)
	if event.Action != audit.ActionAccessAllowlistAdd || event.Scope != audit.ScopeChat || event.ChatID != -1001 || event.ActorID != 7 {
		t.Fatalf("add event = %+v", event)
	}
	// Adding a listed chat again must not refresh its audit fields.
	if err := svc.SetAllowlist(ctx, -1001, true, 8); err != nil {
		t.Fatal(err)
	}
	noEvents(t, recorder)
	entries, err := store.ListWhitelistEntries(ctx)
	if err != nil || len(entries) != 1 || entries[0].AddedBy != 7 {
		t.Fatalf("entries after a repeated add = %+v, %v", entries, err)
	}

	if err := svc.SetAllowlist(ctx, -1001, false, 7); err != nil {
		t.Fatal(err)
	}
	if event := onlyEvent(t, recorder); event.Action != audit.ActionAccessAllowlistDrop || event.ChatID != -1001 {
		t.Fatalf("remove event = %+v", event)
	}
	if err := svc.SetAllowlist(ctx, -1001, false, 7); err != nil {
		t.Fatal(err)
	}
	noEvents(t, recorder)
}

func TestReplaceConfigurationRecordsOneImportEventWithCounts(t *testing.T) {
	ctx := context.Background()
	svc, store, recorder := auditedService(t)
	seedConfiguration(t, svc, store)
	recorder.take()

	snap, err := svc.ExportSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snap.Global["language"] = "Italian"
	fingerprint, err := svc.Fingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if err := svc.ReplaceConfiguration(ctx, snap, fingerprint, 7); err != nil {
		t.Fatal(err)
	}
	event := onlyEvent(t, recorder)
	if event.Action != audit.ActionBackupImport || event.Scope != audit.ScopeGlobal || event.ActorID != 7 {
		t.Fatalf("import event = %+v", event)
	}
	wantDetail := fmt.Sprintf("global fields changed: 1; snapshot holds 2 chats with overrides, %d prompts, 3 allowlist entries, 0 custom profiles", len(snap.Prompts))
	if event.Detail != wantDetail {
		t.Fatalf("detail = %q, want %q", event.Detail, wantDetail)
	}

	// A stale fingerprint writes and records nothing.
	if err := svc.ReplaceConfiguration(ctx, snap, "stale", 7); !errors.Is(err, adminconfig.ErrSnapshotStale) {
		t.Fatalf("stale import = %v", err)
	}
	noEvents(t, recorder)
}

func TestARecorderFailureNeitherFailsNorUndoesTheChange(t *testing.T) {
	ctx := context.Background()
	svc, store, recorder := auditedService(t)
	recorder.err = errors.New("audit database unavailable: secret-value-7")

	var logs strings.Builder
	svc.SetLogger(slog.New(slog.NewTextHandler(&logs, nil)))

	if err := svc.SetGlobalSetting(ctx, "language", "German", 424242); err != nil {
		t.Fatalf("an audit failure must not fail the change: %v", err)
	}
	global, err := store.GetGlobalSettings(ctx)
	if err != nil || global.Language != "German" {
		t.Fatalf("the change must stand: %+v, %v", global, err)
	}

	logged := logs.String()
	if !strings.Contains(logged, "level=ERROR") || !strings.Contains(logged, "action=setting.set") ||
		!strings.Contains(logged, "reason=store_error") {
		t.Fatalf("expected an error log naming the action, got %q", logged)
	}
	for _, leaked := range []string{"German", "Russian", "424242", "secret-value-7", "language"} {
		if strings.Contains(logged, leaked) {
			t.Errorf("the audit failure log leaks %q: %q", leaked, logged)
		}
	}
}

// Every exported write method of the service that changes configuration is
// listed here and must record at least one event. A new write method must be
// audited and added to the list.
func TestEveryConfigurationWriteIsAudited(t *testing.T) {
	ctx := context.Background()
	svc, store, recorder := auditedService(t)
	seedConfiguration(t, svc, store)
	recorder.take()

	// Stored state to change from: the seed set chat -1001 and -1002, a global
	// prompt, a chat prompt, the allow_all policy and three allowlist chats;
	// each reset gets a chat of its own.
	for _, chatID := range []int64{-2001, -2002} {
		if err := svc.SetChatSetting(ctx, chatID, "language", "French", 1); err != nil {
			t.Fatal(err)
		}
		if err := svc.SetChatSetting(ctx, chatID, "decision_instructions", "rule", 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.SetPrompt(ctx, adminconfig.PromptFeatureSummarize, -3001, "to edit", 1); err != nil {
		t.Fatal(err)
	}
	recorder.take()

	svc.SetBuiltinProfileSource(interactivity.BuiltinProfileDefinition)
	// newProfile creates the profile an update or delete acts on; its own
	// event is not the one under test.
	newProfile := func(name string) adminconfig.CustomProfile {
		profile, err := svc.CreateProfile(ctx, adminconfig.ProfileTalkLow, name, 1)
		if err != nil {
			t.Fatal(err)
		}
		recorder.take()

		return profile
	}
	writes := map[string]func() error{
		"SetGlobalSetting":                     func() error { return svc.SetGlobalSetting(ctx, "language", "Latin", 1) },
		"ClearGlobalSetting":                   func() error { return svc.ClearGlobalSetting(ctx, "chat_model", 1) },
		"SetChatSetting":                       func() error { return svc.SetChatSetting(ctx, -1001, "language", "Latin", 1) },
		"ClearChatOverride":                    func() error { return svc.ClearChatOverride(ctx, -1001, "chat_model", 1) },
		"ClearChatSettingsKeepingInstructions": func() error { return svc.ClearChatSettingsKeepingInstructions(ctx, -2001, 1) },
		"ClearAllChatOverrides":                func() error { return svc.ClearAllChatOverrides(ctx, -2002, 1) },
		"ApplyGlobalChanges": func() error {
			return svc.ApplyGlobalChanges(ctx, []adminconfig.SettingChange{{Field: "gender", Value: "male", Before: adminconfig.StoredValue{Value: globalValue(t, store, "gender")}}}, 1)
		},
		"ApplyChatChanges": func() error {
			return svc.ApplyChatChanges(ctx, -1001, []adminconfig.SettingChange{{Field: "gender", Value: "male"}}, 1)
		},
		"SetPrompt": func() error { return svc.SetPrompt(ctx, adminconfig.PromptFeatureChat, 0, "other {{.Context}}", 1) },
		"SetPromptIfUnchanged": func() error {
			return svc.SetPromptIfUnchanged(ctx, adminconfig.PromptFeatureSummarize, -3001, "to edit", "again", 1)
		},
		"ResetChatPrompt":            func() error { return svc.ResetChatPrompt(ctx, adminconfig.PromptFeatureSummarize, -1001, 1) },
		"RestoreBuiltinGlobalPrompt": func() error { return svc.RestoreBuiltinGlobalPrompt(ctx, adminconfig.PromptFeatureChat, 1) },
		"SetAccessPolicy":            func() error { return svc.SetAccessPolicy(ctx, adminconfig.AccessPolicyAllowlist, 1) },
		"SetAllowlist":               func() error { return svc.SetAllowlist(ctx, 12, false, 1) },
		"CreateProfile": func() error {
			_, err := svc.CreateProfile(ctx, adminconfig.ProfileTalkLow, "Audited create", 1)

			return err
		},
		"UpdateProfile": func() error {
			edit := newProfile("Audited update")
			edit.ReplyThreshold = 0.9
			_, err := svc.UpdateProfile(ctx, edit, edit.Revision, 1)

			return err
		},
		"DeleteProfile": func() error { return svc.DeleteProfile(ctx, newProfile("Audited delete").ID, 1) },
	}

	names := make([]string, 0, len(writes))
	for name := range writes {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if err := writes[name](); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if events := recorder.take(); len(events) == 0 {
			t.Errorf("%s changed the configuration but recorded nothing", name)
		}
	}
}

func globalValue(t *testing.T, store *Store, field string) string {
	t.Helper()

	global, err := store.GetGlobalSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	return adminconfig.GlobalFieldValue(global, field)
}
