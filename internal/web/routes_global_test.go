package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

const settingsPath = "/global/settings"

func countOf(body, needle string) int { return strings.Count(body, needle) }

// visibleGlobalFields lists every global field the form must show, once.
func visibleGlobalFields(d adminconfig.Deployment, settings adminconfig.GlobalSettings) []string {
	seen := map[string]bool{}

	var names []string

	for _, sec := range adminconfig.Sections() {
		for _, name := range sec.Global {
			if seen[name] || d.FieldHidden(name, true, settings) {
				continue
			}

			seen[name] = true
			names = append(names, name)
		}
	}

	return names
}

func TestGlobalSettingsShowsEveryVisibleFieldOnce(t *testing.T) {
	t.Parallel()

	deployment := adminconfig.Deployment{HideWebSearch: true}
	env := newSettingsEnv(t, func(d *Deps) { d.Deployment = deployment })

	rec := env.settingsPage()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	body := rec.Body.String()

	names := visibleGlobalFields(deployment, env.global())
	if len(names) < 30 {
		t.Fatalf("catalogue lists %d visible fields, expected the full set", len(names))
	}

	for _, name := range names {
		if n := countOf(body, `name="orig.`+name+`"`); n != 1 {
			t.Errorf("field %s has %d controls, want exactly 1", name, n)
		}

		if n := countOf(body, `id="f-`+name+`"`); n != 1 {
			t.Errorf("field %s has %d anchors, want 1", name, n)
		}
	}

	// Hidden by the deployment: absent, whatever the stored value.
	for _, name := range []string{"web_search_enabled", "search_providers"} {
		if strings.Contains(body, `"f.`+name+`"`) || strings.Contains(body, `id="f-`+name+`"`) {
			t.Errorf("hidden field %s is rendered", name)
		}
	}

	// Listed in two sections: one control, one link to it.
	if n := countOf(body, `name="f.systemone_model"`); n != 1 {
		t.Errorf("systemone_model has %d inputs, want 1", n)
	}

	if !strings.Contains(body, `href="#f-systemone_model"`) {
		t.Errorf("the second listing of systemone_model does not link to the first")
	}

	// The decision instructions belong to the prompts page.
	if strings.Contains(body, "decision_instructions") {
		t.Errorf("decision instructions are on the settings form")
	}

	if !strings.Contains(body, `href="#s-md"`) || !strings.Contains(body, `id="s-tg"`) {
		t.Errorf("anchor navigation is incomplete")
	}
}

func TestGlobalSettingsRequiresSignIn(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	rec := env.get(settingsPath)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("anonymous GET = %d, want redirect to sign-in", rec.Code)
	}
}

func TestReviewListsOnlyChangedFields(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.character_name", "Fox")
	form.Set("f.history_window", "20")

	rec := env.postForm("/global/settings/review", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("review status = %d, body %s", rec.Code, rec.Body.String())
	}

	body := rec.Body.String()
	for _, want := range []string{"Character name", "History window", "Fox", "20 messages"} {
		if !strings.Contains(body, want) {
			t.Errorf("review lacks %q", want)
		}
	}

	if n := countOf(body, `name="f.`); n != 2 {
		t.Errorf("review carries %d changes, want 2", n)
	}

	if !strings.Contains(body, `action="/global/settings/save"`) {
		t.Errorf("review does not post to the save")
	}

	// Reviewing stores nothing.
	if got := env.global().CharacterName; got == "Fox" {
		t.Errorf("review stored the change")
	}
}

func TestReviewWithoutChangesGoesBackWithAFlash(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())

	rec := env.postForm("/global/settings/review", form)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != settingsPath {
		t.Fatalf("status %d location %q, want redirect to the form", rec.Code, rec.Header().Get("Location"))
	}

	if !strings.Contains(env.settingsPage().Body.String(), "Nothing changed") {
		t.Errorf("no flash after an empty review")
	}
}

func TestSaveWritesThroughTheServiceAsTheSessionUser(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.character_name", "Fox")
	form.Set("f.fetch_timeout", "20s")
	form["f.show_reply_previews"] = []string{"false", "true"}
	form.Set("f.default_interactivity_mode", string(adminconfig.InteractivityMentionsOnly))

	review := env.postForm("/global/settings/review", form)
	if review.Code != http.StatusOK {
		t.Fatalf("review status = %d", review.Code)
	}

	// What the review page posts back is what is saved.
	save := env.postForm("/global/settings/save", reviewForm(t, review.Body.String()))
	if save.Code != http.StatusSeeOther {
		t.Fatalf("save status = %d, body %s", save.Code, save.Body.String())
	}

	global := env.global()
	if global.CharacterName != "Fox" || !global.ShowReplyPreviews || global.DefaultInteractivityMode != adminconfig.InteractivityMentionsOnly {
		t.Errorf("settings not stored: %+v", global)
	}

	if got := adminconfig.GlobalFieldValue(global, "fetch_timeout"); got != "20s" {
		t.Errorf("fetch_timeout = %q", got)
	}

	hooks := env.hooks()
	if len(hooks) != 4 {
		t.Fatalf("hook fired %d times, want once per changed field: %+v", len(hooks), hooks)
	}

	for _, h := range hooks {
		if h.Actor != testAdminID {
			t.Errorf("%s written by actor %d, want the session user %d", h.Field, h.Actor, testAdminID)
		}
	}

	if !strings.Contains(env.settingsPage().Body.String(), "Saved 4 settings.") {
		t.Errorf("no confirmation after saving")
	}
}

func TestInvalidValueReRendersWithTheErrorAndStoresNothing(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.history_window", "9999")
	form.Set("f.character_name", "Fox")

	rec := env.postForm("/global/settings/review", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want the form again", rec.Code)
	}

	body := rec.Body.String()
	if !strings.Contains(body, `id="err-history_window"`) || !strings.Contains(body, "outside the range") {
		t.Errorf("the error is not next to the field: %s", body)
	}

	// The valid edit survives, so the admin does not retype it.
	if !strings.Contains(body, `name="f.character_name" value="Fox"`) {
		t.Errorf("a valid edit was lost on re-render")
	}

	if !strings.Contains(body, `value="9999"`) {
		t.Errorf("the rejected value is not shown")
	}

	if env.global().CharacterName == "Fox" {
		t.Errorf("an invalid batch stored a valid field")
	}

	// Saving the invalid form directly stores nothing either.
	save := env.postForm("/global/settings/save", form)
	if save.Code != http.StatusOK || !strings.Contains(save.Body.String(), `id="err-history_window"`) {
		t.Errorf("save of an invalid form = %d", save.Code)
	}

	if env.global().CharacterName == "Fox" {
		t.Errorf("save stored a valid field of an invalid batch")
	}
}

func TestSaveRefusesAFieldChangedMeanwhile(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)
	ctx := context.Background()

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.character_name", "Fox")
	form.Set("f.language", "German")

	review := env.postForm("/global/settings/review", form)
	if review.Code != http.StatusOK {
		t.Fatalf("review status = %d", review.Code)
	}

	// Another admin (or the Telegram menu) changes one of the fields.
	if err := env.service.SetGlobalSetting(ctx, "character_name", "Owl", 7); err != nil {
		t.Fatalf("concurrent write: %v", err)
	}

	save := env.postForm("/global/settings/save", reviewForm(t, review.Body.String()))
	if save.Code != http.StatusConflict {
		t.Fatalf("save status = %d, want the review again", save.Code)
	}

	body := save.Body.String()
	if !strings.Contains(body, "Changed by someone else meanwhile") {
		t.Errorf("stale field is not flagged: %s", body)
	}

	if !strings.Contains(body, `<td class="old">Owl</td>`) {
		t.Errorf("the review does not show the current value")
	}

	global := env.global()
	if global.CharacterName != "Owl" || global.Language == "German" {
		t.Errorf("a stale save wrote something: %+v", global)
	}

	// Confirming the refreshed review saves, knowingly replacing the value.
	again := env.postForm("/global/settings/save", reviewForm(t, body))
	if again.Code != http.StatusSeeOther {
		t.Fatalf("second save status = %d, body %s", again.Code, again.Body.String())
	}

	if got := env.global(); got.CharacterName != "Fox" || got.Language != "German" {
		t.Errorf("second save did not apply: %+v", got)
	}
}

func TestStaleFieldAlreadySetByTheOtherAdminDropsOut(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.character_name", "Fox")

	review := env.postForm("/global/settings/review", form)

	if err := env.service.SetGlobalSetting(context.Background(), "character_name", "Fox", 7); err != nil {
		t.Fatalf("concurrent write: %v", err)
	}

	save := env.postForm("/global/settings/save", reviewForm(t, review.Body.String()))
	if save.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want a redirect: nothing is left to save", save.Code)
	}

	if !strings.Contains(env.settingsPage().Body.String(), "already set") {
		t.Errorf("no explanation after a stale save that became a no-op")
	}
}

func TestClearOnAClearableField(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	if err := env.service.SetGlobalSetting(context.Background(), "chat_model", "llama", 7); err != nil {
		t.Fatalf("seed: %v", err)
	}

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("clear.chat_model", "1")

	review := env.postForm("/global/settings/review", form)
	if review.Code != http.StatusOK || !strings.Contains(review.Body.String(), "cleared") {
		t.Fatalf("review = %d, want a review that shows the clear", review.Code)
	}

	save := env.postForm("/global/settings/save", reviewForm(t, review.Body.String()))
	if save.Code != http.StatusSeeOther {
		t.Fatalf("save = %d, body %s", save.Code, save.Body.String())
	}

	if got := env.global().ChatModel; got != "" {
		t.Errorf("chat_model = %q after clear", got)
	}
}

func TestEmptyingAClearableTextClearsIt(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	if err := env.service.SetGlobalSetting(context.Background(), "summarize_model", "small", 7); err != nil {
		t.Fatalf("seed: %v", err)
	}

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.summarize_model", "  ")

	review := env.postForm("/global/settings/review", form)
	save := env.postForm("/global/settings/save", reviewForm(t, review.Body.String()))

	if save.Code != http.StatusSeeOther || env.global().SummarizeModel != "" {
		t.Fatalf("save = %d, summarize_model = %q", save.Code, env.global().SummarizeModel)
	}
}

func TestClearOnANonClearableFieldIsRefused(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("clear.language", "1")
	form.Set("before.language", "x") // a crafted baseline must not matter

	rec := env.postForm("/global/settings/review", form)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "cannot be cleared") {
		t.Fatalf("status %d: a clear of a non-clearable field must be refused", rec.Code)
	}
}

func TestDisabledEnumOptionSubmittedAnywayIsRefused(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, func(d *Deps) {
		d.Deployment.MarkUnavailable("image_recognizer", adminconfig.RecognizerMiniMaxVLM, "no MiniMax key is configured")
	})

	page := env.settingsPage().Body.String()
	if !strings.Contains(page, "no MiniMax key is configured") {
		t.Fatalf("the unavailable option does not say why")
	}

	form := browserForm(t, page)
	form.Set("f.image_recognizer", adminconfig.RecognizerMiniMaxVLM)

	for _, path := range []string{"/global/settings/review", "/global/settings/save"} {
		rec := env.postForm(path, form)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "is unavailable: no MiniMax key is configured") {
			t.Errorf("%s accepted a disabled option: %d", path, rec.Code)
		}
	}

	if got := adminconfig.GlobalFieldValue(env.global(), "image_recognizer"); got == adminconfig.RecognizerMiniMaxVLM {
		t.Errorf("a disabled option was stored")
	}
}

func TestListFieldKeepsTheSubmittedOrder(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("fl.content_extractors.pos.domdistiller", "1")
	form.Set("fl.content_extractors.pos.readability", "2")
	form.Set("fl.content_extractors.pos.trafilatura", "3")

	review := env.postForm("/global/settings/review", form)
	if review.Code != http.StatusOK {
		t.Fatalf("review = %d, body %s", review.Code, review.Body.String())
	}

	save := env.postForm("/global/settings/save", reviewForm(t, review.Body.String()))
	if save.Code != http.StatusSeeOther {
		t.Fatalf("save = %d, body %s", save.Code, save.Body.String())
	}

	if got := adminconfig.GlobalFieldValue(env.global(), "content_extractors"); got != "domdistiller,readability,trafilatura" {
		t.Errorf("content_extractors = %q", got)
	}
}

// Review -> "Edit again" -> review -> save keeps a reordered and shortened
// list: the review posts the folded value, the form renders the rows from it.
func TestListFieldRoundTripsThroughReviewAndEditAgain(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("fl.content_extractors.pos.trafilatura", "1")
	form.Set("fl.content_extractors.pos.domdistiller", "2")
	form.Set("fl.content_extractors.pos.readability", "3")
	form["fl.content_extractors.on"] = []string{"readability", "trafilatura", "domdistiller"}

	review := env.postForm("/global/settings/review", form)
	if review.Code != http.StatusOK {
		t.Fatalf("review = %d, body %s", review.Code, review.Body.String())
	}

	edit := env.postForm("/global/settings/edit", reviewForm(t, review.Body.String()))
	if edit.Code != http.StatusOK {
		t.Fatalf("edit again = %d", edit.Code)
	}

	again := browserForm(t, edit.Body.String())
	if got := again["fl.content_extractors.on"]; !reflect.DeepEqual(got, []string{"trafilatura", "domdistiller", "readability"}) {
		t.Fatalf("rows after edit again = %v, want the submitted order", got)
	}

	review = env.postForm("/global/settings/review", again)
	if review.Code != http.StatusOK {
		t.Fatalf("second review = %d, body %s", review.Code, review.Body.String())
	}

	if save := env.postForm("/global/settings/save", reviewForm(t, review.Body.String())); save.Code != http.StatusSeeOther {
		t.Fatalf("save = %d", save.Code)
	}

	if got := adminconfig.GlobalFieldValue(env.global(), "content_extractors"); got != "trafilatura,domdistiller,readability" {
		t.Errorf("content_extractors = %q", got)
	}
}

// A rejected save shows the selection and order that were posted, not the
// stored ones.
func TestListFieldRerendersTheSubmittedSelectionAfterAnError(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("fl.content_extractors.pos.domdistiller", "1")
	form.Set("fl.content_extractors.pos.readability", "2")
	form.Set("fl.content_extractors.pos.trafilatura", "3")
	form["fl.content_extractors.on"] = []string{"readability", "domdistiller"}
	form.Set("f.log_level", "bogus")

	for _, path := range []string{"/review", "/save"} {
		rec := env.postForm("/global/settings"+path, form)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d", path, rec.Code)
		}

		got := browserForm(t, rec.Body.String())["fl.content_extractors.on"]
		if !reflect.DeepEqual(got, []string{"domdistiller", "readability"}) {
			t.Errorf("%s: checked rows = %v, want domdistiller, readability", path, got)
		}
	}
}

// Emptying a list that needs entries is refused with a message, nothing saved.
func TestListFieldRefusesAnEmptiedRequiredList(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())
	delete(form, "fl.content_extractors.on")

	rec := env.postForm("/global/settings/review", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("review = %d", rec.Code)
	}

	if text, found := elementByID(t, rec.Body.String(), "err-content_extractors"); !found || text == "" {
		t.Errorf("no error under the extractors")
	}

	if got := browserForm(t, rec.Body.String())["fl.content_extractors.on"]; len(got) != 0 {
		t.Errorf("rows still checked: %v", got)
	}
}

func TestBoolControlSavesBothWays(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	save := func(posted []string) {
		t.Helper()

		form := browserForm(t, env.settingsPage().Body.String())
		form["f.show_reply_previews"] = posted

		review := env.postForm("/global/settings/review", form)
		if got := env.postForm("/global/settings/save", reviewForm(t, review.Body.String())); got.Code != http.StatusSeeOther {
			t.Fatalf("save of %v = %d, body %s", posted, got.Code, got.Body.String())
		}
	}

	// A checked box posts "false" (the fallback) and then "true": the last wins.
	save([]string{"false", "true"})

	if !env.global().ShowReplyPreviews {
		t.Fatalf("show_reply_previews not on")
	}

	// An unchecked box posts only the fallback.
	save([]string{"false"})

	if env.global().ShowReplyPreviews {
		t.Fatalf("show_reply_previews still on")
	}
}

func TestInteractiveProfileReviewCarriesTheInheritingChatCount(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)
	ctx := context.Background()

	for _, id := range []int64{-100, -200} {
		if err := env.store.UpsertChatCatalog(ctx, adminconfig.ChatCatalogEntry{ChatID: id, Title: "c", ChatType: "group"}); err != nil {
			t.Fatalf("catalog: %v", err)
		}
	}

	profile := adminconfig.InteractionProfiles()[len(adminconfig.InteractionProfiles())-1]
	if profile == adminconfig.ProfileNonInteractive {
		t.Skip("no interactive profile to test")
	}

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.default_interaction_profile", string(profile))

	rec := env.postForm("/global/settings/review", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("review = %d", rec.Code)
	}

	if !strings.Contains(rec.Body.String(), "2 chat(s) currently inherit the global profile") {
		t.Errorf("review lacks the inheriting-chat note: %s", rec.Body.String())
	}

	// Going back to non-interactive needs no such note.
	if err := env.service.SetGlobalSetting(ctx, "default_interaction_profile", string(profile), 7); err != nil {
		t.Fatalf("seed: %v", err)
	}

	form = browserForm(t, env.settingsPage().Body.String())
	form.Set("f.default_interaction_profile", string(adminconfig.ProfileNonInteractive))

	rec = env.postForm("/global/settings/review", form)
	if strings.Contains(rec.Body.String(), "inherit the global profile") {
		t.Errorf("a return to non-interactive carries the proactive note")
	}
}

func TestEditAgainKeepsTheChangesInTheForm(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.character_name", "Fox")

	review := env.postForm("/global/settings/review", form)
	edit := env.postForm("/global/settings/edit", reviewForm(t, review.Body.String()))

	if edit.Code != http.StatusOK || !strings.Contains(edit.Body.String(), `name="f.character_name" value="Fox"`) {
		t.Fatalf("edit status %d, the change is not back in the form", edit.Code)
	}

	// The form still knows what it was rendered from, so the change is again
	// the only one.
	again := env.postForm("/global/settings/review", browserForm(t, edit.Body.String()))
	if n := countOf(again.Body.String(), `name="f.`); n != 1 {
		t.Errorf("review after edit carries %d changes, want 1", n)
	}
}

func TestSettingsPostsNeedCSRFAndSameOrigin(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.character_name", "Fox")

	for _, path := range []string{"/global/settings/review", "/global/settings/save", "/global/settings/edit"} {
		bad := url.Values{}
		for k, v := range form {
			bad[k] = v
		}

		bad.Set("csrf", "wrong")

		if rec := env.post(path, bad, withCookies(env.session)); rec.Code != http.StatusForbidden {
			t.Errorf("%s with a wrong token = %d, want 403", path, rec.Code)
		}

		bad.Del("csrf")

		if rec := env.post(path, bad, withCookies(env.session)); rec.Code != http.StatusForbidden {
			t.Errorf("%s without a token = %d, want 403", path, rec.Code)
		}

		good := url.Values{"csrf": {env.csrf}}
		if rec := env.post(path, good, withCookies(env.session), withHeader("Origin", "https://evil.example")); rec.Code != http.StatusForbidden {
			t.Errorf("%s from a foreign origin = %d, want 403", path, rec.Code)
		}
	}

	if env.global().CharacterName == "Fox" {
		t.Errorf("a refused request stored something")
	}
}

func TestMalformedFormIsRefused(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	// A value without the baseline it was rendered from cannot be checked
	// for staleness: refuse instead of guessing.
	rec := env.postForm("/global/settings/review", url.Values{"f.character_name": {"Fox"}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

// fakeModels is a ModelLister over fixed answers.
type fakeModels struct {
	mu     sync.Mutex
	lists  map[string][]string
	failed map[string]bool
	asked  []string
}

func (f *fakeModels) ListModels(_ context.Context, field string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.asked = append(f.asked, field)

	if f.failed[field] {
		return nil, errors.New("backend down")
	}

	return f.lists[field], nil
}

func TestModelFieldsOfferTheBackendsModels(t *testing.T) {
	t.Parallel()

	models := &fakeModels{
		lists:  map[string][]string{"chat_model": {"llama-3", "qwen-2"}, "systemone_model": {"tiny"}},
		failed: map[string]bool{"summarize_model": true},
	}
	env := newSettingsEnv(t, func(d *Deps) { d.Models = models })

	rec := env.settingsPage()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: a failing backend must not break the page", rec.Code)
	}

	body := rec.Body.String()
	chat := fieldBlock(t, body, "chat_model")

	for _, want := range []string{
		`<select id="in-chat_model" name="f.chat_model" data-model-picker>`,
		`<option value="__unset__" selected>(not set)</option><option value="llama-3">llama-3</option><option value="qwen-2">qwen-2</option><option value="__other__">Other…</option>`,
		`name="fo.chat_model"`,
		"(used when Other… is selected)",
	} {
		if !strings.Contains(chat, want) {
			t.Errorf("the picker lacks %q:\n%s", want, chat)
		}
	}

	// The picker is the unset choice: no separate clear checkbox, no datalist.
	if strings.Contains(chat, `name="clear.chat_model"`) || strings.Contains(body, "<datalist") {
		t.Errorf("a picker keeps the clear checkbox or a datalist")
	}

	if !strings.Contains(body, `id="in-systemone_model" name="f.systemone_model" data-model-picker`) {
		t.Errorf("systemone_model has no picker")
	}

	// A failed listing leaves the text input, the clear checkbox and a note.
	summarize := fieldBlock(t, body, "summarize_model")
	for _, want := range []string{`<input type="text" id="in-summarize_model" name="f.summarize_model"`, `name="clear.summarize_model"`, "Model list unavailable"} {
		if !strings.Contains(summarize, want) {
			t.Errorf("the fallback lacks %q", want)
		}
	}

	if strings.Contains(summarize, "data-model-picker") || strings.Contains(summarize, `name="fo.summarize_model"`) {
		t.Errorf("a failed listing must leave the plain input")
	}

	models.mu.Lock()
	defer models.mu.Unlock()

	if n := countStrings(models.asked, "systemone_model"); n != 1 {
		t.Errorf("systemone_model was listed %d times, want once", n)
	}
}

func countStrings(list []string, want string) int {
	n := 0

	for _, s := range list {
		if s == want {
			n++
		}
	}

	return n
}

func TestSettingsPageIsPlainWithoutAModelLister(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	chat := fieldBlock(t, env.settingsPage().Body.String(), "chat_model")
	for _, want := range []string{`<input type="text" id="in-chat_model"`, `name="clear.chat_model"`, "Model list unavailable"} {
		if !strings.Contains(chat, want) {
			t.Errorf("without a lister the field lacks %q", want)
		}
	}

	if strings.Contains(chat, "data-model-picker") {
		t.Errorf("a picker without a lister")
	}
}

// A field the admin did not touch but someone else changed meanwhile is
// neither flagged stale nor overwritten by the save.
func TestSavingOneFieldLeavesAnUntouchedFieldChangedElsewhere(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.character_name", "Fox")

	if err := env.service.SetGlobalSetting(context.Background(), "language", "German", 7); err != nil {
		t.Fatalf("concurrent write: %v", err)
	}

	review := env.postForm("/global/settings/review", form)
	if review.Code != http.StatusOK || strings.Contains(review.Body.String(), "Changed by someone else") {
		t.Fatalf("review = %d: an untouched field must not be flagged", review.Code)
	}

	if n := countOf(review.Body.String(), `name="f.`); n != 1 {
		t.Fatalf("review carries %d changes, want only the edited field", n)
	}

	save := env.postForm("/global/settings/save", reviewForm(t, review.Body.String()))
	if save.Code != http.StatusSeeOther {
		t.Fatalf("save = %d, body %s", save.Code, save.Body.String())
	}

	if got := env.global(); got.CharacterName != "Fox" || got.Language != "German" {
		t.Errorf("settings = %q / %q, want Fox and the other admin's German", got.CharacterName, got.Language)
	}
}

func TestEditAgainAfterAStaleReviewThenSaves(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.character_name", "Fox")

	review := env.postForm("/global/settings/review", form)

	if err := env.service.SetGlobalSetting(context.Background(), "character_name", "Owl", 7); err != nil {
		t.Fatalf("concurrent write: %v", err)
	}

	stale := env.postForm("/global/settings/save", reviewForm(t, review.Body.String()))
	if stale.Code != http.StatusConflict {
		t.Fatalf("save = %d, want 409", stale.Code)
	}

	edit := env.postForm("/global/settings/edit", reviewForm(t, stale.Body.String()))
	if edit.Code != http.StatusOK || !strings.Contains(edit.Body.String(), `name="f.character_name" value="Fox"`) {
		t.Fatalf("edit = %d: the admin's change is not back in the form", edit.Code)
	}

	// The form now knows the value it replaces, so the next review and save go through.
	again := env.postForm("/global/settings/review", browserForm(t, edit.Body.String()))
	if again.Code != http.StatusOK {
		t.Fatalf("review after edit = %d", again.Code)
	}

	if save := env.postForm("/global/settings/save", reviewForm(t, again.Body.String())); save.Code != http.StatusSeeOther {
		t.Fatalf("save after edit = %d, body %s", save.Code, save.Body.String())
	}

	if got := env.global().CharacterName; got != "Fox" {
		t.Errorf("character_name = %q", got)
	}
}

func TestSizeInputsShowTheReadableFormAndStayUnchanged(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	page := env.settingsPage().Body.String()
	if !strings.Contains(page, `name="f.fetch_max_body_bytes" value="2 MiB"`) {
		t.Errorf("the size input does not show 2 MiB")
	}

	rec := env.postForm("/global/settings/review", browserForm(t, page))
	if rec.Code != http.StatusSeeOther {
		t.Errorf("an untouched form = %d, want the nothing-changed redirect", rec.Code)
	}
}
