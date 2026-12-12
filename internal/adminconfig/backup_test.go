package adminconfig

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func backupService(store *stubStore) *Service {
	svc := NewService(store, BuiltinTemplates{}, nil)
	svc.clock = func() time.Time { return time.Date(2026, 12, 12, 10, 30, 15, 999, time.UTC) }

	return svc
}

func seededBackupStore() *stubStore {
	return &stubStore{
		global: GlobalSettings{
			CharacterName: "kit", Language: "German", ChatModel: "m1", DecisionInstructions: "line one\nline two",
			KeepToolHistory: true,
		},
		chatRows: []ChatSettings{
			{ChatID: -200, Language: "French", WebSearchEnabled: BoolPointer(false), UpdatedBy: 99},
			{ChatID: -100, ChatModel: "m2", InteractionProfile: ProfileTalkLow},
			{ChatID: -300}, // a row whose fields all inherit
		},
		prompts: map[string]string{
			"chat:0":           "global chat {{.Context}}",
			"summarize:0":      "global sum",
			"chat:-100":        "chat prompt",
			"legacy_feature:0": "left over from an older version",
		},
		policy:    AccessPolicyAllowAll,
		whitelist: []int64{-500, -400},
	}
}

func TestExportSnapshotReadsTheWholeConfigurationInCanonicalForm(t *testing.T) {
	svc := backupService(seededBackupStore())

	snap, err := svc.ExportSnapshot(context.Background())
	if err != nil {
		t.Fatalf("export: %v", err)
	}

	if snap.Schema != SnapshotSchema || !snap.ExportedAt.Equal(time.Date(2026, 12, 12, 10, 30, 15, 0, time.UTC)) {
		t.Errorf("schema/exported_at = %d / %s", snap.Schema, snap.ExportedAt)
	}
	if len(snap.Global) != len(GlobalFieldSpecs()) {
		t.Errorf("global holds %d fields, want all %d", len(snap.Global), len(GlobalFieldSpecs()))
	}
	for field, want := range map[string]string{
		"character_name": "kit", "language": "German", "chat_model": "m1", "summarize_model": "",
		"decision_instructions": "line one\nline two",
		// An empty stored value of a field that cannot be empty reads as its default.
		"gender": "neutral", "url_fetch_policy": "known_only", "default_interaction_profile": "non_interactive",
		"history_window": "15",
	} {
		if got := snap.Global[field]; got != want {
			t.Errorf("global %s = %q, want %q", field, got, want)
		}
	}

	wantChats := []SnapshotChat{
		{ChatID: -200, Settings: map[string]string{"language": "French", "web_search_enabled": "false"}},
		{ChatID: -100, Settings: map[string]string{"chat_model": "m2", "interaction_profile": "talk_low"}},
	}
	if !reflect.DeepEqual(snap.Chats, wantChats) {
		t.Errorf("chats = %+v, want %+v (sorted by chat id, rows without an override left out)", snap.Chats, wantChats)
	}

	wantPrompts := []SnapshotPrompt{
		{Scope: "global", Feature: PromptFeatureChat, Body: "global chat {{.Context}}"},
		{Scope: "global", Feature: PromptFeatureSummarize, Body: "global sum"},
		{Scope: "chat", ChatID: -100, Feature: PromptFeatureChat, Body: "chat prompt"},
	}
	if !reflect.DeepEqual(snap.Prompts, wantPrompts) {
		t.Errorf("prompts = %+v, want %+v (unknown features are not exported)", snap.Prompts, wantPrompts)
	}

	if snap.Access.Policy != AccessPolicyAllowAll || !reflect.DeepEqual(snap.Access.Allowlist, []int64{-500, -400}) {
		t.Errorf("access = %+v", snap.Access)
	}
	if len(snap.CustomProfiles) != 0 {
		t.Errorf("custom profiles = %v, want none", snap.CustomProfiles)
	}
}

func TestExportIsByteIdenticalApartFromTheExportTime(t *testing.T) {
	store := seededBackupStore()
	svc := backupService(store)

	first, err := svc.ExportSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	svc.clock = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }
	second, err := svc.ExportSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if first.ExportedAt.Equal(second.ExportedAt) {
		t.Fatal("test setup: the export times must differ")
	}
	first.ExportedAt, second.ExportedAt = time.Time{}, time.Time{}

	a, err := EncodeSnapshot(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := EncodeSnapshot(second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Errorf("exports differ:\n%s\n%s", a, b)
	}
}

func TestEncodedSnapshotNeverCarriesAdminAuditFields(t *testing.T) {
	svc := backupService(seededBackupStore())
	snap, err := svc.ExportSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	encoded, err := EncodeSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}

	text := string(encoded)
	for _, forbidden := range []string{"updated_by", "updated_at", "added_by", "added_at", "99"} {
		if strings.Contains(text, forbidden) {
			t.Errorf("the payload contains %q: %s", forbidden, text)
		}
	}
}

func TestEncodeWritesEmptyListsNotNull(t *testing.T) {
	encoded, err := EncodeSnapshot(Snapshot{Schema: SnapshotSchema})
	if err != nil {
		t.Fatal(err)
	}

	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"chats", "prompts", "custom_profiles"} {
		if string(decoded[key]) != "[]" {
			t.Errorf("%s = %s, want []", key, decoded[key])
		}
	}
	if string(decoded["global"]) != "{}" {
		t.Errorf("global = %s, want {}", decoded["global"])
	}
	if !strings.Contains(string(decoded["access"]), `"allowlist":[]`) {
		t.Errorf("access = %s", decoded["access"])
	}
}

func TestEncodeDoesNotEscapeHTMLInPrompts(t *testing.T) {
	encoded, err := EncodeSnapshot(Snapshot{Schema: SnapshotSchema, Prompts: []SnapshotPrompt{{Scope: "global", Feature: PromptFeatureChat, Body: "<b>&</b>"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), "<b>&</b>") {
		t.Errorf("payload escapes HTML: %s", encoded)
	}
}

func TestSnapshotRoundTripsThroughEncodeAndDecode(t *testing.T) {
	svc := backupService(seededBackupStore())
	snap, err := svc.ExportSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	encoded, err := EncodeSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeSnapshot(encoded)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	if !reflect.DeepEqual(decoded, snap) {
		t.Errorf("decoded snapshot differs:\n%+v\n%+v", decoded, snap)
	}
}

func TestDecodeSnapshotRefusesWhatItDoesNotKnow(t *testing.T) {
	valid := `{"schema":1,"app_version":"v","exported_at":"2026-12-12T10:00:00Z","global":{},"chats":[],"prompts":[],"access":{"policy":"allowlist","allowlist":[]},"custom_profiles":[]}`
	if _, err := DecodeSnapshot([]byte(valid)); err != nil {
		t.Fatalf("a valid payload must decode: %v", err)
	}

	for name, payload := range map[string]string{
		"unknown top-level field": strings.Replace(valid, `"global":{}`, `"global":{},"extra":1`, 1),
		"unknown chat field":      strings.Replace(valid, `"chats":[]`, `"chats":[{"chat_id":1,"settings":{},"updated_by":5}]`, 1),
		"unknown prompt field":    strings.Replace(valid, `"prompts":[]`, `"prompts":[{"scope":"global","chat_id":0,"feature":"chat","body":"x","updated_by":5}]`, 1),
		"unknown access field":    strings.Replace(valid, `"allowlist":[]`, `"allowlist":[],"added_by":1`, 1),
		"trailing data":           valid + `{}`,
		"not json":                `not json`,
		"wrong field type":        strings.Replace(valid, `"global":{}`, `"global":[]`, 1),
		"bad time":                strings.Replace(valid, `2026-12-12T10:00:00Z`, `yesterday`, 1),
	} {
		if _, err := DecodeSnapshot([]byte(payload)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}

	for _, schema := range []string{"2", "0", "99"} {
		_, err := DecodeSnapshot([]byte(strings.Replace(valid, `"schema":1`, `"schema":`+schema, 1)))
		if !errors.Is(err, ErrSnapshotSchema) {
			t.Errorf("schema %s: err = %v, want ErrSnapshotSchema", schema, err)
		}
	}
	if _, err := DecodeSnapshot([]byte(`{}`)); !errors.Is(err, ErrSnapshotSchema) {
		t.Errorf("a payload without a schema: err = %v, want ErrSnapshotSchema", err)
	}
}

func TestEveryGlobalFieldHasACanonicalDefault(t *testing.T) {
	specs := globalSpecsByName()
	for name := range freshGlobalDefaults {
		if _, ok := specs[name]; !ok {
			t.Errorf("default for %q, which is not a global field", name)
		}
	}

	for _, spec := range GlobalFieldSpecs() {
		value := GlobalFieldDefault(spec)
		if spec.Clearable {
			if value != "" {
				t.Errorf("%s is clearable, so its default must be empty, got %q", spec.Name, value)
			}

			continue
		}

		if value == "" {
			if spec.Kind != KindList {
				t.Errorf("%s has no default", spec.Name)
			}

			continue
		}
		canonical, err := spec.ParseAndValidate(value)
		if err != nil || canonical != value {
			t.Errorf("%s: default %q is not canonical (%q, %v)", spec.Name, value, canonical, err)
		}
	}
}

func validSnapshot(t *testing.T) Snapshot {
	t.Helper()

	snap, err := backupService(seededBackupStore()).ExportSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	return snap
}

func TestValidateSnapshotAcceptsAnExport(t *testing.T) {
	svc := backupService(seededBackupStore())

	if err := svc.ValidateSnapshot(validSnapshot(t)); err != nil {
		t.Errorf("an export must validate: %v", err)
	}
	if err := svc.ValidateSnapshot(Snapshot{Schema: 1, Access: SnapshotAccess{Policy: AccessPolicyAllowlist}}); err != nil {
		t.Errorf("a minimal snapshot (everything default) must validate: %v", err)
	}
}

func TestValidateSnapshotListsEveryFailure(t *testing.T) {
	svc := backupService(seededBackupStore())
	snap := validSnapshot(t)

	snap.Schema = 7
	snap.Global["nope"] = "x"
	snap.Global["language"] = "  "
	snap.Global["history_window"] = "9999"
	snap.Global["default_interactivity_mode"] = "chatty"
	snap.Global["chat_model"] = "" // clearable: stays valid
	snap.Chats = append(snap.Chats,
		SnapshotChat{ChatID: 0, Settings: map[string]string{}},
		SnapshotChat{ChatID: -100, Settings: map[string]string{"interaction_profile": "wild", "bogus": "1", "chat_model": ""}},
	)
	snap.Prompts = append(snap.Prompts,
		SnapshotPrompt{Scope: "global", ChatID: 0, Feature: PromptFeatureChat, Body: "dup"},
		SnapshotPrompt{Scope: "global", ChatID: 5, Feature: PromptFeatureSummarize, Body: "x"},
		SnapshotPrompt{Scope: "chat", ChatID: 0, Feature: PromptFeatureSummarize, Body: "x"},
		SnapshotPrompt{Scope: "planet", ChatID: 1, Feature: PromptFeatureSummarize, Body: "x"},
		SnapshotPrompt{Scope: "global", Feature: "poetry", Body: "x"},
		SnapshotPrompt{Scope: "global", Feature: PromptFeatureImageRecognition, Body: "  "},
		SnapshotPrompt{Scope: "chat", ChatID: -7, Feature: PromptFeatureImageRecognition, Body: "{{ broken"},
		SnapshotPrompt{Scope: "chat", ChatID: -8, Feature: PromptFeatureImageRecognition, Body: strings.Repeat("x", PromptBodyLimit+1)},
	)
	snap.Access = SnapshotAccess{Policy: "open", Allowlist: []int64{5, 0, 5}}
	snap.CustomProfiles = []SnapshotProfile{{ID: "custom:zz", Name: "Bad id"}}

	err := svc.ValidateSnapshot(snap)
	var invalid *SnapshotInvalidError
	if !errors.As(err, &invalid) {
		t.Fatalf("err = %v, want *SnapshotInvalidError", err)
	}

	type key struct {
		section string
		chatID  int64
		name    string
	}
	got := map[key]bool{}
	for _, problem := range invalid.Problems {
		got[key{problem.Section, problem.ChatID, problem.Name}] = true
		if problem.Message == "" {
			t.Errorf("problem without a message: %+v", problem)
		}
	}

	for _, want := range []key{
		{ProblemSnapshot, 0, "schema"},
		{ProblemCustomProfiles, 0, "custom:zz"},
		{ProblemGlobal, 0, "nope"},
		{ProblemGlobal, 0, "language"},
		{ProblemGlobal, 0, "history_window"},
		{ProblemGlobal, 0, "default_interactivity_mode"},
		{ProblemChat, 0, "chat_id"},
		{ProblemChat, -100, "chat_id"}, // duplicate
		{ProblemChat, -100, "interaction_profile"},
		{ProblemChat, -100, "bogus"},
		{ProblemChat, -100, "chat_model"}, // a chat override cannot be empty
		{ProblemPrompt, 5, "summarize"},
		{ProblemPrompt, 0, "summarize"},
		{ProblemPrompt, 1, "summarize"},
		{ProblemPrompt, 0, "poetry"},
		{ProblemPrompt, 0, "image_recognition"},
		{ProblemPrompt, -7, "image_recognition"},
		{ProblemPrompt, -8, "image_recognition"},
		{ProblemPrompt, 0, "chat"}, // duplicate of the exported global chat prompt
		{ProblemAccess, 0, "policy"},
		{ProblemAccess, 0, "allowlist"},
		{ProblemAccess, 5, "allowlist"},
	} {
		if !got[want] {
			t.Errorf("missing problem %+v; have %+v", want, invalid.Problems)
		}
	}
	if got[key{ProblemGlobal, 0, "chat_model"}] {
		t.Error("an empty clearable global field must stay valid")
	}
	if invalid.Error() == "" || !strings.HasPrefix(invalid.Error(), "invalid snapshot: ") {
		t.Errorf("error text = %q", invalid.Error())
	}
}

func TestValidateSnapshotCapsTheProblemList(t *testing.T) {
	svc := backupService(&stubStore{})
	snap := Snapshot{Schema: 1, Access: SnapshotAccess{Policy: AccessPolicyAllowlist}, Global: map[string]string{}}
	for i := range 450 {
		snap.Global["unknown_"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+string(rune('a'+i/26))] = "v"
	}

	var invalid *SnapshotInvalidError
	if err := svc.ValidateSnapshot(snap); !errors.As(err, &invalid) {
		t.Fatalf("err = %v", err)
	}
	if len(invalid.Problems) != maxSnapshotProblems || invalid.More != len(snap.Global)-maxSnapshotProblems {
		t.Errorf("listed %d, more %d, for %d failures", len(invalid.Problems), invalid.More, len(snap.Global))
	}
	if !strings.Contains(invalid.Error(), "and ") {
		t.Errorf("error text does not mention the rest: %q", invalid.Error())
	}
}

func TestValidateSnapshotClipsEchoedText(t *testing.T) {
	svc := backupService(&stubStore{})
	long := strings.Repeat("é", 1000)
	snap := Snapshot{Schema: 1, Access: SnapshotAccess{Policy: AccessPolicy(long)}, Global: map[string]string{long: "x"}}

	var invalid *SnapshotInvalidError
	if err := svc.ValidateSnapshot(snap); !errors.As(err, &invalid) {
		t.Fatalf("err = %v", err)
	}
	for _, problem := range invalid.Problems {
		if len(problem.Name) > maxProblemText+3 || len(problem.Message) > maxProblemText+3 {
			t.Errorf("unclipped problem: %d / %d bytes", len(problem.Name), len(problem.Message))
		}
	}
}

func TestValidateSnapshotUsesThePromptValidator(t *testing.T) {
	svc := NewService(&stubStore{}, nil, func(_ PromptFeature, body string) error {
		if strings.Contains(body, "FORBIDDEN") {
			return errors.New("uses a forbidden field")
		}

		return nil
	})
	snap := Snapshot{Schema: 1, Access: SnapshotAccess{Policy: AccessPolicyAllowlist}, Prompts: []SnapshotPrompt{
		{Scope: "global", Feature: PromptFeatureChat, Body: "fine"},
		{Scope: "global", Feature: PromptFeatureSummarize, Body: "FORBIDDEN"},
	}}

	var invalid *SnapshotInvalidError
	if err := svc.ValidateSnapshot(snap); !errors.As(err, &invalid) || len(invalid.Problems) != 1 || invalid.Problems[0].Name != "summarize" {
		t.Errorf("err = %v, want one problem on summarize", err)
	}
}

func TestDiffSnapshotListsEveryKindOfChange(t *testing.T) {
	current := Snapshot{
		Schema: 1,
		Global: map[string]string{"language": "German", "chat_model": "m1", "gender": "female", "summarize_model": "s1"},
		Chats: []SnapshotChat{
			{ChatID: -1, Settings: map[string]string{"language": "French", "chat_model": "a"}},
			{ChatID: -2, Settings: map[string]string{"gender": "male"}},
			{ChatID: -4, Settings: map[string]string{}},
		},
		Prompts: []SnapshotPrompt{
			{Scope: "global", Feature: PromptFeatureChat, Body: "one\ntwo"},
			{Scope: "global", Feature: PromptFeatureSummarize, Body: "same"},
			{Scope: "chat", ChatID: -1, Feature: PromptFeatureChat, Body: "gone\n"},
		},
		Access: SnapshotAccess{Policy: AccessPolicyAllowlist, Allowlist: []int64{-10, -20}},
	}
	incoming := Snapshot{
		Schema: 1,
		Global: map[string]string{"language": "French", "chat_model": "m1", "web_search_enabled": "false", "default_preview_mode": "all_tools", "character_name": "bot"},
		Chats: []SnapshotChat{
			{ChatID: -1, Settings: map[string]string{"language": "Spanish", "web_search_enabled": "true"}},
			{ChatID: -3, Settings: map[string]string{"chat_model": "n"}},
			{ChatID: -4, Settings: map[string]string{}},
		},
		Prompts: []SnapshotPrompt{
			{Scope: "global", Feature: PromptFeatureChat, Body: "one\ntwo\nthree"},
			{Scope: "global", Feature: PromptFeatureSummarize, Body: "same"},
			{Scope: "chat", ChatID: -3, Feature: PromptFeatureImageRecognition, Body: "new"},
		},
		Access: SnapshotAccess{Policy: AccessPolicyAllowAll, Allowlist: []int64{-20, -30}},
	}

	got := DiffSnapshot(current, incoming)

	want := []SnapshotChange{
		{Section: SectionGlobal, Name: "language", Kind: ChangeChanged, Before: "German", After: "French"},
		{Section: SectionGlobal, Name: "gender", Kind: ChangeReset, Before: "female", After: "neutral"},
		{Section: SectionGlobal, Name: "default_preview_mode", Kind: ChangeSet, Before: "tools", After: "all_tools"},
		{Section: SectionGlobal, Name: "web_search_enabled", Kind: ChangeSet, Before: "true", After: "false"},
		{Section: SectionGlobal, Name: "summarize_model", Kind: ChangeReset, Before: "s1", After: ""},
		{Section: SectionChat, ChatID: -3, Name: "chat_model", Kind: ChangeAdded, After: "n"},
		{Section: SectionChat, ChatID: -2, Name: "gender", Kind: ChangeRemoved, Before: "male"},
		{Section: SectionChat, ChatID: -1, Name: "language", Kind: ChangeChanged, Before: "French", After: "Spanish"},
		{Section: SectionChat, ChatID: -1, Name: "web_search_enabled", Kind: ChangeAdded, After: "true"},
		{Section: SectionChat, ChatID: -1, Name: "chat_model", Kind: ChangeRemoved, Before: "a"},
		{Section: SectionPrompt, Name: "chat", Kind: ChangeChanged, BeforeLines: 2, AfterLines: 3},
		{Section: SectionPrompt, ChatID: -3, Name: "image_recognition", Kind: ChangeAdded, AfterLines: 1},
		{Section: SectionPrompt, ChatID: -1, Name: "chat", Kind: ChangeRemoved, BeforeLines: 1},
		{Section: SectionPolicy, Name: "access_policy", Kind: ChangeChanged, Before: "allowlist", After: "allow_all"},
		{Section: SectionAllowlist, ChatID: -30, Kind: ChangeAdded},
		{Section: SectionAllowlist, ChatID: -10, Kind: ChangeRemoved},
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("changes differ:\n got %+v\nwant %+v", got, want)
	}
}

func TestDiffSnapshotOfIdenticalConfigurationsIsEmpty(t *testing.T) {
	snap := validSnapshot(t)
	other := validSnapshot(t)
	other.ExportedAt = other.ExportedAt.Add(time.Hour)
	other.AppVersion = "other"

	if changes := DiffSnapshot(snap, other); len(changes) != 0 {
		t.Errorf("changes = %+v, want none", changes)
	}
}

func TestDiffSnapshotCountsDefaultsAsUnchanged(t *testing.T) {
	// A file that spells a default out and one that omits it describe the
	// same configuration.
	spelled := Snapshot{Schema: 1, Global: map[string]string{"language": "Russian", "history_window": "15", "chat_model": ""}}
	omitted := Snapshot{Schema: 1}
	spelled.Access.Policy, omitted.Access.Policy = AccessPolicyAllowlist, AccessPolicyAllowlist

	if changes := DiffSnapshot(spelled, omitted); len(changes) != 0 {
		t.Errorf("changes = %+v, want none", changes)
	}
}

func TestFingerprintFollowsTheConfiguration(t *testing.T) {
	ctx := context.Background()
	store := seededBackupStore()
	svc := backupService(store)

	base, err := svc.Fingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	svc.clock = func() time.Time { return time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC) }
	if again, _ := svc.Fingerprint(ctx); again != base {
		t.Error("the fingerprint must not depend on the clock")
	}
	if len(base) != 64 {
		t.Errorf("fingerprint %q is not a SHA-256 hex digest", base)
	}

	mutations := map[string]func(){
		"global setting": func() { store.global.Language = "Spanish" },
		"chat override":  func() { store.chatRows[1].ChatModel = "other" },
		"prompt":         func() { store.prompts["chat:0"] = "changed" },
		"policy":         func() { store.policy = AccessPolicyAllowlist },
		"allowlist":      func() { store.whitelist = append(store.whitelist, -999) },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			fresh := seededBackupStore()
			*store = *fresh
			svc := backupService(store)
			before, _ := svc.Fingerprint(ctx)

			mutate()
			after, err := svc.Fingerprint(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if after == before {
				t.Errorf("a %s change must change the fingerprint", name)
			}
		})
	}
}

func TestFingerprintIgnoresRowsThatInheritEverything(t *testing.T) {
	ctx := context.Background()
	store := seededBackupStore()
	svc := backupService(store)
	before, _ := svc.Fingerprint(ctx)

	store.chatRows = append(store.chatRows, ChatSettings{ChatID: -777, UpdatedBy: 5})
	after, _ := svc.Fingerprint(ctx)
	if before != after {
		t.Error("a chat row with no override must not change the fingerprint")
	}
}

type hookCall struct {
	field, value string
	actor        int64
}

func hookRecorder(svc *Service) *[]hookCall {
	var calls []hookCall
	svc.OnGlobalSettingChanged(func(_ context.Context, field, value string, actorID int64) {
		calls = append(calls, hookCall{field, value, actorID})
	})

	return &calls
}

func TestReplaceConfigurationWritesOnceAndNotifiesOnlyChangedGlobalFields(t *testing.T) {
	ctx := context.Background()
	store := seededBackupStore()
	svc := backupService(store)
	calls := hookRecorder(svc)

	fingerprint, err := svc.Fingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := svc.ExportSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	snap.Global["language"] = "French"    // changed
	delete(snap.Global, "chat_model")     // reset to ""
	delete(snap.Global, "history_window") // already the default: not a change
	snap.Global["character_name"] = "kit" // same
	snap.Global["log_level"] = "debug"    // changed runtime field
	snap.Access.Allowlist = []int64{-1}   // not a global field
	snap.Chats = nil                      // not a global field

	if err := svc.ReplaceConfiguration(ctx, snap, fingerprint, 42); err != nil {
		t.Fatalf("replace: %v", err)
	}

	if len(store.replaced) != 1 {
		t.Fatalf("store replaced %d times, want once", len(store.replaced))
	}
	replacement := store.replaced[0]
	if len(replacement.Global) != len(GlobalFieldSpecs()) {
		t.Errorf("the replacement holds %d global fields, want every one of %d", len(replacement.Global), len(GlobalFieldSpecs()))
	}
	if replacement.Global["chat_model"] != "" || replacement.Global["history_window"] != "15" || replacement.Global["language"] != "French" {
		t.Errorf("replacement global = %+v", replacement.Global)
	}
	if replacement.AccessPolicy != AccessPolicyAllowAll || !reflect.DeepEqual(replacement.Allowlist, []int64{-1}) || len(replacement.Chats) != 0 {
		t.Errorf("replacement = %+v", replacement)
	}

	want := []hookCall{{"language", "French", 42}, {"chat_model", "", 42}, {"log_level", "debug", 42}}
	if !reflect.DeepEqual(*calls, want) {
		t.Errorf("hook calls = %+v, want %+v", *calls, want)
	}
}

func TestReplaceConfigurationWithTheSameStateFiresNoHooks(t *testing.T) {
	ctx := context.Background()
	svc := backupService(seededBackupStore())
	calls := hookRecorder(svc)

	fingerprint, _ := svc.Fingerprint(ctx)
	snap, _ := svc.ExportSnapshot(ctx)

	if err := svc.ReplaceConfiguration(ctx, snap, fingerprint, 42); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("hook calls = %+v, want none", *calls)
	}
}

func TestReplaceConfigurationRefusesAStaleReview(t *testing.T) {
	ctx := context.Background()

	changes := map[string]func(svc *Service, store *stubStore) error{
		"policy": func(svc *Service, _ *stubStore) error { return svc.SetAccessPolicy(ctx, AccessPolicyAllowlist, 7) },
		"allowlist": func(svc *Service, _ *stubStore) error {
			return svc.SetAllowlist(ctx, -1234, true, 7)
		},
		"prompt": func(svc *Service, _ *stubStore) error {
			return svc.SetPrompt(ctx, PromptFeatureChat, 0, "edited meanwhile", 7)
		},
		"global setting": func(_ *Service, store *stubStore) error {
			store.global.Language = "Italian"

			return nil
		},
	}

	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			store := seededBackupStore()
			svc := backupService(store)
			calls := hookRecorder(svc)

			fingerprint, _ := svc.Fingerprint(ctx)
			incoming, _ := svc.ExportSnapshot(ctx)
			incoming.Global["language"] = "Dutch"

			if err := change(svc, store); err != nil {
				t.Fatal(err)
			}

			err := svc.ReplaceConfiguration(ctx, incoming, fingerprint, 42)
			if !errors.Is(err, ErrSnapshotStale) {
				t.Fatalf("err = %v, want ErrSnapshotStale", err)
			}
			if len(store.replaced) != 0 || len(*calls) != 0 {
				t.Errorf("a stale replace wrote %d times and fired %d hooks", len(store.replaced), len(*calls))
			}
		})
	}
}

func TestReplaceConfigurationWritesNothingForAnInvalidSnapshot(t *testing.T) {
	ctx := context.Background()
	store := seededBackupStore()
	svc := backupService(store)
	calls := hookRecorder(svc)

	fingerprint, _ := svc.Fingerprint(ctx)
	snap, _ := svc.ExportSnapshot(ctx)
	snap.Global["language"] = "French"
	snap.Global["bogus"] = "1"
	snap.Access.Policy = "open"

	var invalid *SnapshotInvalidError
	if err := svc.ReplaceConfiguration(ctx, snap, fingerprint, 42); !errors.As(err, &invalid) || len(invalid.Problems) != 2 {
		t.Fatalf("err = %v, want both problems", err)
	}
	if len(store.replaced) != 0 || len(*calls) != 0 {
		t.Errorf("an invalid snapshot wrote %d times and fired %d hooks", len(store.replaced), len(*calls))
	}
}

func TestReplaceConfigurationStoreFailureFiresNoHooks(t *testing.T) {
	ctx := context.Background()
	store := seededBackupStore()
	svc := backupService(store)
	calls := hookRecorder(svc)

	fingerprint, _ := svc.Fingerprint(ctx)
	snap, _ := svc.ExportSnapshot(ctx)
	snap.Global["language"] = "French"
	store.replaceErr = errors.New("disk full")

	if err := svc.ReplaceConfiguration(ctx, snap, fingerprint, 42); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err = %v, want the store failure", err)
	}
	if len(*calls) != 0 {
		t.Errorf("hook calls after a failed write: %+v", *calls)
	}
}

func TestReplaceConfigurationCanonicalizesValuesBeforeWriting(t *testing.T) {
	ctx := context.Background()
	store := seededBackupStore()
	svc := backupService(store)

	fingerprint, _ := svc.Fingerprint(ctx)
	snap, _ := svc.ExportSnapshot(ctx)
	snap.Global["web_search_enabled"] = " FALSE "
	snap.Global["tool_loop_max_iterations"] = " 7 "
	snap.Access.Allowlist = []int64{-3, -9, -5}
	snap.Chats = []SnapshotChat{
		{ChatID: -5, Settings: map[string]string{"web_search_enabled": "False"}},
		{ChatID: -9, Settings: map[string]string{"language": "  Dutch "}},
		{ChatID: -7, Settings: map[string]string{}},
	}

	if err := svc.ReplaceConfiguration(ctx, snap, fingerprint, 42); err != nil {
		t.Fatalf("replace: %v", err)
	}

	got := store.replaced[0]
	if got.Global["web_search_enabled"] != "false" || got.Global["tool_loop_max_iterations"] != "7" {
		t.Errorf("values were not canonicalized: %+v", got.Global)
	}
	if !reflect.DeepEqual(got.Allowlist, []int64{-9, -5, -3}) {
		t.Errorf("allowlist = %v", got.Allowlist)
	}
	wantChats := []ChatOverrides{
		{ChatID: -9, Settings: map[string]string{"language": "Dutch"}},
		{ChatID: -5, Settings: map[string]string{"web_search_enabled": "false"}},
	}
	if !reflect.DeepEqual(got.Chats, wantChats) {
		t.Errorf("chats = %+v, want %+v (chats without an override are not written)", got.Chats, wantChats)
	}
}

// Export, fingerprint and replace run under the service write lock, so a
// write cannot land between a fingerprint check and the replace.
func TestSnapshotOperationsTakeTheServiceWriteLock(t *testing.T) {
	ctx := context.Background()
	operations := map[string]func(*Service) error{
		"ExportSnapshot": func(s *Service) error {
			_, err := s.ExportSnapshot(ctx)

			return err
		},
		"Fingerprint": func(s *Service) error {
			_, err := s.Fingerprint(ctx)

			return err
		},
		"ReplaceConfiguration": func(s *Service) error {
			snap := Snapshot{Schema: 1, Access: SnapshotAccess{Policy: AccessPolicyAllowlist}}

			return s.ReplaceConfiguration(ctx, snap, "stale", 7)
		},
	}

	for name, run := range operations {
		t.Run(name, func(t *testing.T) {
			svc := backupService(&stubStore{})

			svc.writeMu.Lock()

			done := make(chan error, 1)
			go func() { done <- run(svc) }()

			select {
			case <-done:
				svc.writeMu.Unlock()
				t.Fatalf("%s finished while the write lock was held", name)
			case <-time.After(50 * time.Millisecond):
			}

			svc.writeMu.Unlock()
			<-done
		})
	}
}
