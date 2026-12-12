package adminconfig

import (
	"slices"
	"strings"
	"testing"
)

type fakeProfileCatalog []EnumOption

func (c fakeProfileCatalog) CustomProfileOptions() []EnumOption { return c }

// withProfileCatalog installs a label source for one test. The registry is
// process-wide, so these tests do not run in parallel.
func withProfileCatalog(t *testing.T, options ...EnumOption) {
	t.Helper()

	RegisterProfileCatalog(fakeProfileCatalog(options))
	t.Cleanup(func() { RegisterProfileCatalog(nil) })
}

func profileSpec(t *testing.T, global bool) FieldSpec {
	t.Helper()

	name, specs := "interaction_profile", ChatFieldSpecs()
	if global {
		name, specs = "default_interaction_profile", GlobalFieldSpecs()
	}
	for _, spec := range specs {
		if spec.Name == name {
			return spec
		}
	}

	t.Fatalf("no spec %s", name)

	return FieldSpec{}
}

func TestProfileEnumOptionsListBuiltinsThenCustomProfilesByName(t *testing.T) {
	withProfileCatalog(t,
		EnumOption{Value: "custom:0000000a", Label: "Alpha"},
		EnumOption{Value: "custom:0000000b", Label: "Zebra"},
	)

	options := ProfileEnumOptions()
	builtin := InteractionProfileEnumOptions()
	if len(options) != len(builtin)+2 {
		t.Fatalf("%d options, want %d", len(options), len(builtin)+2)
	}
	if !slices.Equal(options[:len(builtin)], builtin) {
		t.Fatalf("the built-in profiles do not come first in their order: %v", options)
	}
	if options[len(builtin)].Label != "Alpha" || options[len(builtin)+1].Label != "Zebra" {
		t.Fatalf("custom profiles = %v", options[len(builtin):])
	}

	// The settings fields keep the built-in list: the Telegram menu offers
	// the custom profiles through its own picker.
	if got := len(profileSpec(t, false).Enum); got != len(builtin) {
		t.Fatalf("the chat field lists %d options, want the %d built-ins", got, len(builtin))
	}
}

func TestProfileEnumOptionsWithoutACatalogAreTheBuiltins(t *testing.T) {
	if !slices.Equal(ProfileEnumOptions(), InteractionProfileEnumOptions()) {
		t.Fatal("without a catalog only the built-in profiles are offered")
	}
}

func TestDisplayValueNamesACustomProfile(t *testing.T) {
	withProfileCatalog(t, EnumOption{Value: "custom:0000000a", Label: "Alpha"})

	for _, global := range []bool{true, false} {
		spec := profileSpec(t, global)

		if got := DisplayValue(spec, "custom:0000000a"); got != "Alpha" {
			t.Errorf("%s: a custom profile shows %q, want its name", spec.Name, got)
		}
		if got := DisplayValue(spec, "custom:0000000f"); got != DeletedProfileLabel {
			t.Errorf("%s: a missing custom profile shows %q, want %q", spec.Name, got, DeletedProfileLabel)
		}
		if got := DisplayValue(spec, string(ProfileTalkLow)); got != "Talk (low)" {
			t.Errorf("%s: a built-in profile shows %q", spec.Name, got)
		}
		if got := DisplayValue(spec, ""); got != "Non-interactive" {
			t.Errorf("%s: an empty profile shows %q", spec.Name, got)
		}
	}
}

func TestDisplayValueOfACustomProfileWithoutACatalogIsDeleted(t *testing.T) {
	if got := DisplayValue(profileSpec(t, true), "custom:0000000a"); got != DeletedProfileLabel {
		t.Fatalf("shows %q", got)
	}
}

func TestInteractionProfileLabelResolvesCustomProfiles(t *testing.T) {
	withProfileCatalog(t, EnumOption{Value: "custom:0000000a", Label: "Alpha"})

	if got := InteractionProfileLabel("custom:0000000a"); got != "Alpha" {
		t.Errorf("label = %q", got)
	}
	if got := InteractionProfileLabel("custom:0000000b"); got != DeletedProfileLabel {
		t.Errorf("label of a missing profile = %q", got)
	}
	if got := InteractionProfileLabel("something"); got != "something" {
		t.Errorf("an unknown value keeps its text, got %q", got)
	}
}

func TestProfileFieldsAcceptTheShapeOfACustomProfileID(t *testing.T) {
	for _, global := range []bool{true, false} {
		spec := profileSpec(t, global)

		if got, err := spec.ParseAndValidate("custom:0123abcd"); err != nil || got != "custom:0123abcd" {
			t.Errorf("%s: custom ID = %q, %v", spec.Name, got, err)
		}
		for _, bad := range []string{"custom:", "custom:0123ABCD", "custom:0123abc", "custom:0123abcdef", "custom:0123abcg", " custom:0123abcd"} {
			if _, err := spec.ParseAndValidate(bad); err == nil {
				t.Errorf("%s: %q accepted", spec.Name, bad)
			}
		}
	}

	// Only the profile fields do: no other enum takes a custom ID.
	for _, spec := range GlobalFieldSpecs() {
		if spec.Kind == KindEnum && !IsProfileField(spec.Name) {
			if _, err := spec.ParseAndValidate("custom:0123abcd"); err == nil {
				t.Errorf("%s accepts a custom profile ID", spec.Name)
			}
		}
	}
}

// The service checks existence; the shape check alone must not let a backup
// carry a reference its file cannot resolve.
func TestBackupValidationRefusesCustomProfileReferences(t *testing.T) {
	svc := backupService(seededBackupStore())
	snap := validSnapshot(t)
	snap.Global["default_interaction_profile"] = "custom:0123abcd"
	snap.Chats = append(snap.Chats, SnapshotChat{ChatID: -100, Settings: map[string]string{"interaction_profile": "custom:0123abcd"}})

	err := svc.ValidateSnapshot(snap)
	if err == nil || strings.Count(err.Error(), "custom profile") < 2 {
		t.Fatalf("a snapshot referring to a custom profile validated or failed oddly: %v", err)
	}
}
