package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

func modelsDeps(lists map[string][]string) func(*Deps) {
	return func(d *Deps) { d.Models = &fakeModels{lists: lists} }
}

var chatModels = map[string][]string{"chat_model": {"llama-3", "qwen-2"}, "systemone_model": {"tiny"}}

func TestModelPickerMarksTheStoredModel(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, modelsDeps(chatModels))

	env.setGlobal("chat_model", "qwen-2")
	env.setGlobal("systemone_model", "retired-model")

	body := env.settingsPage().Body.String()

	if chat := fieldBlock(t, body, "chat_model"); !strings.Contains(chat, `<option value="qwen-2" selected>qwen-2</option>`) || strings.Contains(chat, "not in the backend") {
		t.Errorf("a listed stored model is not the selection:\n%s", chat)
	}

	// A stored model the backend does not list stays selectable and says so.
	one := fieldBlock(t, body, "systemone_model")
	if !strings.Contains(one, `<option value="retired-model" selected>retired-model (not in the backend&#39;s list)</option>`) {
		t.Errorf("an unlisted stored model is not kept:\n%s", one)
	}

	// Left alone, the form changes nothing.
	form := browserForm(t, body)
	if got := form.Get("f.systemone_model"); got != "retired-model" {
		t.Fatalf("the form posts %q for the unlisted model", got)
	}

	if rec := env.postForm("/global/settings/review", form); rec.Code != http.StatusSeeOther {
		t.Errorf("review of an untouched picker form = %d, want the nothing-to-review redirect", rec.Code)
	}
}

func TestModelPickerSavesAChosenUnsetAndTypedModel(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, modelsDeps(chatModels))
	env.setGlobal("chat_model", "llama-3")
	env.setGlobal("systemone_model", "tiny")

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.chat_model", unsetChoice)
	form.Set("f.systemone_model", otherChoice)
	form.Set("fo.systemone_model", " custom-1 ")

	review := env.postForm("/global/settings/review", form)
	if review.Code != http.StatusOK || !strings.Contains(review.Body.String(), "custom-1") {
		t.Fatalf("review = %d", review.Code)
	}

	if !strings.Contains(review.Body.String(), `<div class="scroll-x">`) {
		t.Error("the review table is not wrapped in .scroll-x")
	}

	if save := env.postForm("/global/settings/save", reviewForm(t, review.Body.String())); save.Code != http.StatusSeeOther {
		t.Fatalf("save = %d, body %s", save.Code, save.Body.String())
	}

	if got := env.global(); got.ChatModel != "" || got.SystemOneModel != "custom-1" {
		t.Errorf("stored chat_model = %q, systemone_model = %q", got.ChatModel, got.SystemOneModel)
	}
}

func TestModelPickerOtherWithoutANameRerendersWithTheError(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, modelsDeps(chatModels))
	env.setGlobal("chat_model", "llama-3")

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.chat_model", otherChoice)

	for _, path := range []string{"/global/settings/review", "/global/settings/save"} {
		rec := env.postForm(path, form)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d, want the form again", path, rec.Code)
		}

		chat := fieldBlock(t, rec.Body.String(), "chat_model")
		for _, want := range []string{"Enter a model name.", `<option value="__other__" selected>Other…</option>`, `aria-invalid="true"`} {
			if !strings.Contains(chat, want) {
				t.Errorf("%s: the field lacks %q:\n%s", path, want, chat)
			}
		}

		if strings.Contains(chat, `<option value="llama-3" selected>`) {
			t.Errorf("%s: the stored model is still selected next to Other", path)
		}
	}

	if got := env.global().ChatModel; got != "llama-3" {
		t.Errorf("a refused form changed chat_model to %q", got)
	}
}

// Review, "Edit again", review, save: the picker shows what the review held.
func TestModelPickerRoundTripsThroughReviewAndEditAgain(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, modelsDeps(chatModels))
	env.setGlobal("chat_model", "llama-3")
	env.setGlobal("systemone_model", "tiny")

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.chat_model", otherChoice)
	form.Set("fo.chat_model", "my-own")
	form.Set("f.systemone_model", unsetChoice)

	review := env.postForm("/global/settings/review", form)
	if review.Code != http.StatusOK {
		t.Fatalf("review = %d", review.Code)
	}

	edit := env.postForm("/global/settings/edit", reviewForm(t, review.Body.String()))
	if edit.Code != http.StatusOK {
		t.Fatalf("edit again = %d", edit.Code)
	}

	body := edit.Body.String()
	if chat := fieldBlock(t, body, "chat_model"); !strings.Contains(chat, `<option value="my-own" selected>my-own (not in the backend&#39;s list)</option>`) {
		t.Errorf("edit again lost the typed model:\n%s", chat)
	}

	if one := fieldBlock(t, body, "systemone_model"); !strings.Contains(one, `<option value="__unset__" selected>`) {
		t.Errorf("edit again lost the unset choice:\n%s", one)
	}

	again := env.postForm("/global/settings/review", browserForm(t, body))
	if again.Code != http.StatusOK {
		t.Fatalf("second review = %d", again.Code)
	}

	if save := env.postForm("/global/settings/save", reviewForm(t, again.Body.String())); save.Code != http.StatusSeeOther {
		t.Fatalf("save = %d", save.Code)
	}

	if got := env.global(); got.ChatModel != "my-own" || got.SystemOneModel != "" {
		t.Errorf("stored chat_model = %q, systemone_model = %q", got.ChatModel, got.SystemOneModel)
	}
}

func TestModelPickerStillCatchesAFieldChangedMeanwhile(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, modelsDeps(chatModels))
	env.setGlobal("chat_model", "llama-3")

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.chat_model", "qwen-2")

	review := env.postForm("/global/settings/review", form)
	if review.Code != http.StatusOK {
		t.Fatalf("review = %d", review.Code)
	}

	env.setGlobal("chat_model", "elsewhere")

	save := env.postForm("/global/settings/save", reviewForm(t, review.Body.String()))
	if save.Code != http.StatusConflict || !strings.Contains(save.Body.String(), "Changed by someone else meanwhile") {
		t.Fatalf("stale save = %d, want the review again", save.Code)
	}

	if got := env.global().ChatModel; got != "elsewhere" {
		t.Errorf("a stale save wrote %q", got)
	}

	// An untouched picker is not caught by someone else's change.
	untouched := browserForm(t, env.settingsPage().Body.String())

	env.setGlobal("chat_model", "again-elsewhere")

	if rec := env.postForm("/global/settings/save", untouched); rec.Code != http.StatusSeeOther || env.global().ChatModel != "again-elsewhere" {
		t.Errorf("an untouched picker overwrote a change (%d, %q)", rec.Code, env.global().ChatModel)
	}
}

func TestChatModelPickerUsesTheGlobalValueAsItsUnsetChoice(t *testing.T) {
	t.Parallel()

	env := newChatEnvWith(t, modelsDeps(chatModels))
	env.setGlobal("chat_model", "llama-3")

	body := env.getPage(groupSettings).Body.String()

	chat := fieldBlock(t, body, "chat_model")
	if !strings.Contains(chat, `<option value="__unset__" selected>Use the global value (llama-3)</option>`) || strings.Contains(chat, `name="clear.chat_model"`) {
		t.Errorf("the chat picker does not start on the global value:\n%s", chat)
	}

	// Left alone: nothing, so no override appears.
	if rec := env.postForm(groupSettings+"/review", browserForm(t, body)); rec.Code != http.StatusSeeOther {
		t.Fatalf("review of an untouched form = %d", rec.Code)
	}

	// Choosing the global model explicitly is a real override.
	form := browserForm(t, body)
	form.Set("f.chat_model", "llama-3")

	review := env.postForm(groupSettings+"/review", form)
	if review.Code != http.StatusOK {
		t.Fatalf("review = %d", review.Code)
	}

	if save := env.postForm(groupSettings+"/save", reviewForm(t, review.Body.String())); save.Code != http.StatusSeeOther {
		t.Fatalf("save = %d", save.Code)
	}

	if got := env.groupChat().ChatModel; got != "llama-3" {
		t.Fatalf("override = %q, want llama-3", got)
	}

	// Back to the global value removes it.
	body = env.getPage(groupSettings).Body.String()
	if !strings.Contains(fieldBlock(t, body, "chat_model"), `<option value="llama-3" selected>`) {
		t.Errorf("the override is not the selection")
	}

	form = browserForm(t, body)
	form.Set("f.chat_model", unsetChoice)

	review = env.postForm(groupSettings+"/review", form)
	if save := env.postForm(groupSettings+"/save", reviewForm(t, review.Body.String())); save.Code != http.StatusSeeOther {
		t.Fatalf("save = %d, body %s", save.Code, save.Body.String())
	}

	if got := env.groupChat().ChatModel; got != "" {
		t.Errorf("override = %q after choosing the global value", got)
	}
}

func TestChatModelFallbackKeepsTheUseGlobalCheckbox(t *testing.T) {
	t.Parallel()

	env := newChatEnvWith(t, func(d *Deps) {
		d.Models = &fakeModels{failed: map[string]bool{"chat_model": true}}
	})
	env.setGlobal("chat_model", "llama-3")

	chat := fieldBlock(t, env.getPage(groupSettings).Body.String(), "chat_model")
	for _, want := range []string{`<input type="text" id="in-chat_model"`, "Model list unavailable", `name="clear.chat_model"`, "Global value: llama-3"} {
		if !strings.Contains(chat, want) {
			t.Errorf("the chat fallback lacks %q:\n%s", want, chat)
		}
	}
}

func TestModelFallbackTextCannotStoreAReservedChoice(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)
	env.setGlobal("chat_model", "llama-3")

	// "Other..." typed with a reserved name: refused, nothing stored.
	for _, typed := range []string{unsetChoice, otherChoice} {
		form := browserForm(t, env.settingsPage().Body.String())
		form.Set("f.chat_model", otherChoice)
		form.Set("fo.chat_model", typed)

		rec := env.postForm("/global/settings/save", form)
		if rec.Code != http.StatusOK || env.global().ChatModel != "llama-3" {
			t.Errorf("typed %q: save = %d, stored %q", typed, rec.Code, env.global().ChatModel)
		}
	}

	// A crafted post cannot smuggle one in either, padded or not.
	for _, value := range []string{"__other__", " __other__", "__unset__ ", "  __unset__\t"} {
		crafted := url.Values{
			"f.chat_model": {value}, "orig.chat_model": {"llama-3"}, "before.chat_model": {"llama-3"},
		}

		for _, path := range []string{"/global/settings/review", "/global/settings/save"} {
			rec := env.postForm(path, crafted)
			if got := env.global().ChatModel; got == "__other__" || got == "__unset__" {
				t.Errorf("crafted %q to %s = %d stored %q", value, path, rec.Code, got)
			}
		}
	}
}

func TestModelOptionsDeduplicateAndSkipEmptyNames(t *testing.T) {
	t.Parallel()

	f := fieldView{
		Spec: adminconfig.FieldSpec{Name: "chat_model", Kind: adminconfig.KindString}, Global: true,
		Models: []string{"a", "", "a", "b"}, Current: "b",
	}

	var got []string
	for _, o := range f.ModelOptions() {
		got = append(got, o.Value)
	}

	if strings.Join(got, ",") != "__unset__,a,b,__other__" {
		t.Errorf("options = %v", got)
	}
}
