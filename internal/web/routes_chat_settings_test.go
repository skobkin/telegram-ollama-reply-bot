package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

const groupSettings = "/chats/-1001000000001/settings"

func TestChatSettingsMarkInheritedAndOverridden(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	if err := env.service.SetGlobalSetting(context.Background(), "character_name", "Fox", testAdminID); err != nil {
		t.Fatal(err)
	}

	env.setChat(groupChatID, "language", "French")

	rec := env.getPage(groupSettings)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	body := rec.Body.String()

	language, ok := elementByID(t, body, "f-language")
	if !ok || !strings.Contains(language, "Overridden") || strings.Contains(language, "Inherited") {
		t.Errorf("language is not marked overridden: %q", language)
	}

	name, ok := elementByID(t, body, "f-character_name")
	if !ok || !strings.Contains(name, "Inherited") || strings.Contains(name, "Overridden") || !strings.Contains(name, "Global value: Fox") {
		t.Errorf("character name is not marked inherited with the global value: %q", name)
	}

	// An inherited text control shows the value it inherits, an override its own.
	if !strings.Contains(body, `name="f.language" value="French"`) || !strings.Contains(body, `name="f.character_name" value="Fox"`) {
		t.Errorf("controls do not show the effective values")
	}

	// Every field offers "use the global value", and the page carries the baseline.
	if !strings.Contains(body, `name="clear.language"`) || !strings.Contains(body, `name="beforeset.language" value="1"`) || !strings.Contains(body, `name="beforeset.character_name" value="0"`) {
		t.Errorf("the baseline or the use-global control is missing")
	}

	// The tri-state offers inherit, labelled with the global value.
	if auto, _ := elementByID(t, body, "f-auto_summary_enabled"); !strings.Contains(auto, "Inherit (") {
		t.Errorf("tri-state lacks the inherit option: %q", auto)
	}

	// Chat scope never lists the global-only or prompt fields.
	for _, absent := range []string{"f-history_window", "f-decision_instructions", "f-fetch_timeout"} {
		if strings.Contains(body, `id="`+absent+`"`) {
			t.Errorf("chat form shows %s", absent)
		}
	}

	if !strings.Contains(body, `href="/chats/-1001000000001"`) || !strings.Contains(body, "Gophers Club") {
		t.Errorf("no way back to the chat")
	}
}

func TestChatSettingsHidePreviewFieldsWhilePreviewsAreOff(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	ctx := context.Background()

	if err := env.service.SetGlobalSetting(ctx, "show_reply_previews", "false", testAdminID); err != nil {
		t.Fatal(err)
	}

	off := env.getPage(groupSettings).Body.String()
	if strings.Contains(off, `id="f-preview_mode"`) || strings.Contains(off, `id="f-keep_tool_history"`) {
		t.Errorf("preview fields shown while previews are off")
	}

	if err := env.service.SetGlobalSetting(ctx, "show_reply_previews", "true", testAdminID); err != nil {
		t.Fatal(err)
	}

	on := env.getPage(groupSettings).Body.String()
	if !strings.Contains(on, `id="f-preview_mode"`) {
		t.Errorf("preview mode missing while previews are on")
	}
}

// reviewChat posts an edited form and returns the review page.
func reviewChat(t *testing.T, env *settingsEnv, edit func(url.Values)) *httpRecorder {
	t.Helper()

	form := browserForm(t, env.getPage(groupSettings).Body.String())
	edit(form)

	return env.postForm(groupSettings+"/review", form)
}

func TestChatSaveWritesOverridesOnlyForChangedFields(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	env.setChat(groupChatID, "language", "French")

	review := reviewChat(t, env, func(f url.Values) {
		f.Set("f.character_name", "Cat")
		f.Set("f.auto_summary_enabled", "true")
	})
	if review.Code != http.StatusOK {
		t.Fatalf("review status = %d, body %s", review.Code, review.Body.String())
	}

	body := review.Body.String()
	for _, want := range []string{"Character name", "Auto summary", "inherited (", "Cat", `action="` + groupSettings + `/save"`} {
		if !strings.Contains(body, want) {
			t.Errorf("review lacks %q", want)
		}
	}

	if n := countOf(body, `name="f.`); n != 2 {
		t.Errorf("review carries %d changes, want 2", n)
	}

	// Reviewing stores nothing.
	if env.groupChat().CharacterName != "" {
		t.Fatalf("review stored the change")
	}

	save := env.postForm(groupSettings+"/save", reviewForm(t, body))
	if save.Code != http.StatusSeeOther || save.Header().Get("Location") != groupSettings {
		t.Fatalf("save = %d to %q", save.Code, save.Header().Get("Location"))
	}

	got := env.groupChat()
	if got.CharacterName != "Cat" || got.AutoSummaryEnabled == nil || !*got.AutoSummaryEnabled {
		t.Errorf("changes not stored: %+v", got)
	}

	if got.Language != "French" {
		t.Errorf("an untouched override changed: %q", got.Language)
	}

	// Nothing else became an override: inherited fields stay inherited.
	if got.Gender != "" || got.ChatModel != "" || got.HasInteractivity || got.KeepToolHistory != nil || got.URLFetchPolicy != "" {
		t.Errorf("a field that was not edited got an override: %+v", got)
	}

	if !strings.Contains(env.getPage(groupSettings).Body.String(), "Saved 2 settings.") {
		t.Errorf("no confirmation after saving")
	}
}

func TestChatUntouchedInheritedFieldsNeverBecomeOverrides(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	form := browserForm(t, env.getPage(groupSettings).Body.String())

	rec := env.postForm(groupSettings+"/review", form)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != groupSettings {
		t.Fatalf("review of an untouched form = %d", rec.Code)
	}

	rec = env.postForm(groupSettings+"/save", form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save of an untouched form = %d", rec.Code)
	}

	if got := env.groupChat(); got != (adminconfig.ChatSettings{}) {
		t.Errorf("an untouched form created overrides: %+v", got)
	}
}

func TestChatUseGlobalClearsTheOverride(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	env.setChat(groupChatID, "language", "French")
	env.setChat(groupChatID, "gender", "female")
	env.setChat(groupChatID, "url_fetch_policy", string(adminconfig.URLFetchUnrestricted))

	review := reviewChat(t, env, func(f url.Values) {
		f.Set("clear.language", "1")
		f.Set("f.gender", "") // an emptied text means the global value too
		f.Set("f.url_fetch_policy", "")
	})
	if review.Code != http.StatusOK {
		t.Fatalf("review status = %d, body %s", review.Code, review.Body.String())
	}

	body := review.Body.String()
	if n := countOf(body, "global value ("); n != 3 {
		t.Errorf("review shows %d use-global changes, want 3", n)
	}

	if rec := env.postForm(groupSettings+"/save", reviewForm(t, body)); rec.Code != http.StatusSeeOther {
		t.Fatalf("save = %d", rec.Code)
	}

	got := env.groupChat()
	if got.Language != "" || got.Gender != "" || got.URLFetchPolicy != "" {
		t.Errorf("overrides survived: %+v", got)
	}
}

func TestChatTriStateInheritClearsTheOverride(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	env.setChat(groupChatID, "auto_summary_enabled", "true")

	review := reviewChat(t, env, func(f url.Values) { f.Set("f.auto_summary_enabled", "inherit") })
	if review.Code != http.StatusOK {
		t.Fatalf("review status = %d", review.Code)
	}

	if rec := env.postForm(groupSettings+"/save", reviewForm(t, review.Body.String())); rec.Code != http.StatusSeeOther {
		t.Fatalf("save = %d", rec.Code)
	}

	if env.groupChat().AutoSummaryEnabled != nil {
		t.Errorf("the tri-state override survived inherit")
	}
}

func TestChatSaveRefusesAFieldChangedMeanwhile(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	env.setChat(groupChatID, "language", "French")

	form := browserForm(t, env.getPage(groupSettings).Body.String())
	form.Set("f.language", "Spanish")
	form.Set("f.character_name", "Cat")

	review := env.postForm(groupSettings+"/review", form)
	if review.Code != http.StatusOK {
		t.Fatalf("review status = %d", review.Code)
	}

	// Another admin (or the Telegram menu) edits the language and sets a name
	// meanwhile.
	env.setChat(groupChatID, "language", "German")
	env.setChat(groupChatID, "gender", "male")

	save := env.postForm(groupSettings+"/save", reviewForm(t, review.Body.String()))
	if save.Code != http.StatusConflict {
		t.Fatalf("stale save = %d, want 409", save.Code)
	}

	body := save.Body.String()
	if !strings.Contains(body, "Changed by someone else meanwhile") || !strings.Contains(body, "German") {
		t.Errorf("the stale review does not name the field and its current value")
	}

	got := env.groupChat()
	if got.Language != "German" || got.CharacterName != "" {
		t.Errorf("a refused save wrote something: %+v", got)
	}

	// Saving the refreshed review replaces the other value knowingly, and
	// still leaves the field edited elsewhere alone.
	again := env.postForm(groupSettings+"/save", reviewForm(t, body))
	if again.Code != http.StatusSeeOther {
		t.Fatalf("second save = %d, body %s", again.Code, again.Body.String())
	}

	got = env.groupChat()
	if got.Language != "Spanish" || got.CharacterName != "Cat" || got.Gender != "male" {
		t.Errorf("after the confirmed save: %+v", got)
	}
}

func TestChatStaleSaveDropsChangesThatBecameNoOps(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	form := browserForm(t, env.getPage(groupSettings).Body.String())
	form.Set("f.language", "French")
	form.Set("f.gender", "female")

	review := env.postForm(groupSettings+"/review", form)

	env.setChat(groupChatID, "language", "French") // the same value, set elsewhere

	save := env.postForm(groupSettings+"/save", reviewForm(t, review.Body.String()))
	if save.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", save.Code)
	}

	if n := countOf(save.Body.String(), `name="f.`); n != 1 {
		t.Errorf("the stale review keeps %d changes, want only the gender", n)
	}

	// When everything became a no-op, there is nothing left to confirm.
	env2 := newChatEnv(t)

	form = browserForm(t, env2.getPage(groupSettings).Body.String())
	form.Set("f.language", "French")
	review = env2.postForm(groupSettings+"/review", form)
	env2.setChat(groupChatID, "language", "French")

	save = env2.postForm(groupSettings+"/save", reviewForm(t, review.Body.String()))
	if save.Code != http.StatusSeeOther {
		t.Errorf("all-no-op stale save = %d, want a redirect", save.Code)
	}
}

func TestChatStaleClearOfAnOverrideRemovedMeanwhile(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	env.setChat(groupChatID, "language", "French")

	review := reviewChat(t, env, func(f url.Values) { f.Set("clear.language", "1") })

	if err := env.service.ClearChatOverride(context.Background(), groupChatID, "language", testAdminID); err != nil {
		t.Fatal(err)
	}

	save := env.postForm(groupSettings+"/save", reviewForm(t, review.Body.String()))
	if save.Code != http.StatusSeeOther {
		t.Errorf("save after the override was removed elsewhere = %d, want a redirect (nothing left)", save.Code)
	}
}

func TestChatInvalidValueRerendersTheFormWithTheError(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	form := browserForm(t, env.getPage(groupSettings).Body.String())
	form.Set("f.url_fetch_policy", "bogus")
	form.Set("f.character_name", "Cat")

	for _, path := range []string{"/review", "/save"} {
		rec := env.postForm(groupSettings+path, form)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, rec.Code)
		}

		body := rec.Body.String()
		if text, found := elementByID(t, body, "err-url_fetch_policy"); !found || text == "" {
			t.Errorf("%s: no error under the field", path)
		}

		if !strings.Contains(body, `value="Cat"`) {
			t.Errorf("%s: the edit of the other field was lost", path)
		}
	}

	if env.groupChat().CharacterName != "" {
		t.Errorf("an invalid batch stored something")
	}
}

func TestChatEditAgainKeepsTheChanges(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	review := reviewChat(t, env, func(f url.Values) { f.Set("f.character_name", "Cat") })

	rec := env.postForm(groupSettings+"/edit", reviewForm(t, review.Body.String()))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `name="f.character_name" value="Cat"`) {
		t.Fatalf("edit again = %d, change not kept", rec.Code)
	}
}

// Choosing "inherit" on a tri-state is a clear. "Edit again" from its review
// must show the inherit choice again, not an empty group (which posted nothing
// and made the change vanish).
func TestChatEditAgainKeepsTheInheritChoiceOfATriState(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	env.setChat(groupChatID, "auto_summary_enabled", "true")

	review := reviewChat(t, env, func(f url.Values) { f.Set("f.auto_summary_enabled", inheritValue) })
	if review.Code != http.StatusOK || !strings.Contains(review.Body.String(), "global value (") {
		t.Fatalf("review = %d, want the review of a use-global change", review.Code)
	}

	edit := env.postForm(groupSettings+"/edit", reviewForm(t, review.Body.String()))
	if edit.Code != http.StatusOK {
		t.Fatalf("edit again = %d", edit.Code)
	}

	auto := fieldBlock(t, edit.Body.String(), "auto_summary_enabled")
	if !strings.Contains(auto, `value="inherit" checked`) {
		t.Fatalf("the inherit choice is not selected again: %q", auto)
	}

	// Resubmitting the form without touching it still reviews the change.
	again := env.postForm(groupSettings+"/review", browserForm(t, edit.Body.String()))
	if again.Code != http.StatusOK || !strings.Contains(again.Body.String(), "global value (") {
		t.Fatalf("second review = %d, the change vanished", again.Code)
	}

	save := env.postForm(groupSettings+"/save", reviewForm(t, again.Body.String()))
	if save.Code != http.StatusSeeOther {
		t.Fatalf("save = %d", save.Code)
	}

	if got := env.groupChat().AutoSummaryEnabled; got != nil {
		t.Errorf("the override is still %v after saving the inherit choice", *got)
	}
}

// "Use the global value" ticked on a field keeps the field's value on "Edit
// again": unticking it then is no change, not an emptied field.
func TestChatEditAgainAfterAClearKeepsTheControlValue(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	env.setChat(groupChatID, "language", "French")

	review := reviewChat(t, env, func(f url.Values) { f.Set("clear.language", "1") })

	edit := env.postForm(groupSettings+"/edit", reviewForm(t, review.Body.String()))
	body := edit.Body.String()

	if edit.Code != http.StatusOK || !strings.Contains(body, `name="f.language" value="French"`) {
		t.Fatalf("edit again = %d, the control value was blanked", edit.Code)
	}

	if !strings.Contains(body, `name="clear.language" value="1" checked`) {
		t.Fatalf("the use-global tick was not kept")
	}

	form := browserForm(t, body)
	form.Del("clear.language")

	if rec := env.postForm(groupSettings+"/review", form); rec.Code != http.StatusSeeOther {
		t.Errorf("unticking the clear gave %d, want no change (a redirect), not a different change", rec.Code)
	}
}

func TestChatSettingsMalformedFormIsRefused(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	rec := env.postForm(groupSettings+"/save", url.Values{"f.character_name": {"Cat"}})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("a form without baselines = %d, want 400", rec.Code)
	}

	if env.groupChat().CharacterName != "" {
		t.Errorf("a malformed form stored something")
	}
}

func TestChatSettingsWriteAsTheSessionUser(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	review := reviewChat(t, env, func(f url.Values) { f.Set("f.character_name", "Cat") })
	env.postForm(groupSettings+"/save", reviewForm(t, review.Body.String()))

	// Chat saves fire no global hook.
	if hooks := env.hooks(); len(hooks) != 0 {
		t.Errorf("a chat save fired global hooks: %+v", hooks)
	}
}
