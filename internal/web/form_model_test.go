package web

import (
	"net/url"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// modelPost is what the model picker posts for a field.
func modelPost(choice, orig, before string, beforeSet string) url.Values {
	form := url.Values{
		"f.chat_model": {choice}, "orig.chat_model": {orig}, "before.chat_model": {before},
		// The picker always posts the "Other..." input, even empty.
		"fo.chat_model": {""},
	}
	if beforeSet != "" {
		form.Set("beforeset.chat_model", beforeSet)
	}

	return form
}

func globalModelViews(stored string) []sectionView {
	settings := adminconfig.GlobalSettings{ChatModel: stored}

	return buildSections(true, globalFieldValues(settings), settings, adminconfig.Deployment{})
}

func parseModel(t *testing.T, views []sectionView, form url.Values, global bool) []adminconfig.SettingChange {
	t.Helper()

	changes, err := parseChanges(postRequest(t, form), views, global)
	if err != nil {
		t.Fatalf("parseChanges: %v", err)
	}

	return changes
}

func TestModelPickerUnsetClearsAGlobalModel(t *testing.T) {
	t.Parallel()

	changes := parseModel(t, globalModelViews("llama"), modelPost(unsetChoice, "llama", "llama", ""), true)

	want := adminconfig.SettingChange{Field: "chat_model", Clear: true, Before: adminconfig.StoredValue{Set: true, Value: "llama"}}
	if len(changes) != 1 || changes[0] != want {
		t.Fatalf("changes = %+v, want one clear", changes)
	}
}

func TestModelPickerLeftUnsetIsNoChange(t *testing.T) {
	t.Parallel()

	if changes := parseModel(t, globalModelViews(""), modelPost(unsetChoice, "", "", ""), true); len(changes) != 0 {
		t.Fatalf("changes = %+v, want none", changes)
	}
}

func TestModelPickerKeepsTheStoredModel(t *testing.T) {
	t.Parallel()

	if changes := parseModel(t, globalModelViews("llama"), modelPost("llama", "llama", "llama", ""), true); len(changes) != 0 {
		t.Fatalf("changes = %+v, want none", changes)
	}
}

func TestModelPickerOtherTakesTheTypedName(t *testing.T) {
	t.Parallel()

	form := modelPost(otherChoice, "llama", "llama", "")
	form.Set("fo.chat_model", "  my-model ")

	changes := parseModel(t, globalModelViews("llama"), form, true)
	if len(changes) != 1 || changes[0].Value != "my-model" || changes[0].Clear {
		t.Fatalf("changes = %+v, want a change to my-model", changes)
	}

	// The same name typed as the stored one is no change.
	same := modelPost(otherChoice, "llama", "llama", "")
	same.Set("fo.chat_model", "llama")

	if changes := parseModel(t, globalModelViews("llama"), same, true); len(changes) != 0 {
		t.Fatalf("changes = %+v, want none", changes)
	}
}

func TestModelPickerOtherWithoutAnyNameIsAValidationError(t *testing.T) {
	t.Parallel()

	views := globalModelViews("llama")

	for name, other := range map[string]url.Values{"missing": nil, "blank": {"fo.chat_model": {"  "}}} {
		form := modelPost(otherChoice, "llama", "llama", "")

		for k, v := range other {
			form[k] = v
		}

		changes := parseModel(t, views, form, true)
		if len(changes) != 1 {
			t.Fatalf("%s: changes = %+v, want one to report", name, changes)
		}

		failures := validateChanges(views, changes)
		if got := failures["chat_model"]; got != "Enter a model name." {
			t.Errorf("%s: failure = %q, want the model name prompt", name, got)
		}
	}
}

// The reserved choices can never be stored, however they arrive.
func TestReservedModelChoicesAreNeverStored(t *testing.T) {
	t.Parallel()

	views := globalModelViews("")

	for _, typed := range []string{unsetChoice, otherChoice, " " + unsetChoice, otherChoice + " ", "\t" + otherChoice + "\n"} {
		form := modelPost(otherChoice, "", "", "")
		form.Set("fo.chat_model", typed)

		changes := parseModel(t, views, form, true)
		if len(changes) != 1 || changes[0].Clear {
			t.Fatalf("typed %q: changes = %+v", typed, changes)
		}

		if failures := validateChanges(views, changes); failures["chat_model"] == "" {
			t.Errorf("typed %q was accepted as a model name", typed)
		}
	}

	// A change that carries one (a forged review post) fails the same way.
	for _, value := range []string{unsetChoice, otherChoice, " " + otherChoice, unsetChoice + " "} {
		failures := validateChanges(views, []adminconfig.SettingChange{{Field: "chat_model", Value: value}})
		if failures["chat_model"] == "" {
			t.Errorf("a change to %q passed validation", value)
		}
	}
}

func TestModelPickerInChatScope(t *testing.T) {
	t.Parallel()

	settings := adminconfig.GlobalSettings{}
	views := buildSections(false, chatValues(map[string]string{"chat_model": "llama"}), settings, adminconfig.Deployment{})

	// Back to "Use the global value": the override goes.
	changes := parseModel(t, views, modelPost(unsetChoice, "llama", "llama", "1"), false)
	if len(changes) != 1 || !changes[0].Clear {
		t.Fatalf("unset with an override: %+v, want a clear", changes)
	}

	// Inheriting and left inheriting: nothing.
	if changes := parseModel(t, views, modelPost(unsetChoice, "", "", "0"), false); len(changes) != 0 {
		t.Fatalf("unset without an override: %+v, want none", changes)
	}

	// Inheriting, then a model chosen: a new override.
	changes = parseModel(t, views, modelPost("qwen", "", "", "0"), false)
	if len(changes) != 1 || changes[0].Value != "qwen" || changes[0].Before.Set {
		t.Fatalf("a model over an inheriting chat: %+v, want an override", changes)
	}
}

// A reserved choice posted with whitespace around it (a forged picker post)
// is the choice, not a model name.
func TestWhitespaceWrappedReservedChoicesAreTheChoices(t *testing.T) {
	t.Parallel()

	views := globalModelViews("llama")

	changes := parseModel(t, views, modelPost(" __unset__ ", "llama", "llama", ""), true)
	if len(changes) != 1 || !changes[0].Clear {
		t.Errorf("a padded unset choice: %+v, want a clear", changes)
	}

	changes = parseModel(t, views, modelPost(" __other__", "llama", "llama", ""), true)
	if len(changes) != 1 || validateChanges(views, changes)["chat_model"] != "Enter a model name." {
		t.Errorf("a padded other choice: %+v, want the model name prompt", changes)
	}
}

// The plain text input shown when the backend lists no models has no reserved
// choices: a reserved word typed there is a refused name, not a clear.
func TestReservedChoicesTypedIntoTheTextInputAreRefused(t *testing.T) {
	t.Parallel()

	views := globalModelViews("llama")

	for _, typed := range []string{unsetChoice, otherChoice, " " + unsetChoice} {
		form := url.Values{"f.chat_model": {typed}, "orig.chat_model": {"llama"}, "before.chat_model": {"llama"}}

		changes := parseModel(t, views, form, true)
		if len(changes) != 1 || changes[0].Clear {
			t.Fatalf("typed %q: %+v, want a (refused) value change, not a clear", typed, changes)
		}

		if got := validateChanges(views, changes)["chat_model"]; got == "" {
			t.Errorf("typed %q was accepted", typed)
		}
	}
}

// A reserved value that reached the store by other means is never offered as
// a model: the picker shows it as not set, with no second reserved option.
func TestModelOptionsNeverOfferAStoredReservedValue(t *testing.T) {
	t.Parallel()

	for _, stored := range []string{unsetChoice, otherChoice, " " + unsetChoice} {
		f := fieldView{
			Spec: adminconfig.FieldSpec{Name: "chat_model", Kind: adminconfig.KindString}, Global: true,
			Models: []string{"a"}, Current: stored,
		}

		var values []string

		selected := 0

		for _, o := range f.ModelOptions() {
			values = append(values, o.Value)

			if o.Selected {
				selected++
				if o.Value != unsetChoice {
					t.Errorf("stored %q: %q is selected, want the unset choice", stored, o.Value)
				}
			}
		}

		if strings.Join(values, ",") != "__unset__,a,__other__" || selected != 1 {
			t.Errorf("stored %q: options = %v, %d selected", stored, values, selected)
		}
	}
}
