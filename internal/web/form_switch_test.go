package web

import (
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

func TestBoolFieldRendersASwitch(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)
	env.setGlobal("show_reply_previews", "true")

	block := fieldBlock(t, env.settingsPage().Body.String(), "show_reply_previews")

	for _, want := range []string{
		`<input type="hidden" name="f.show_reply_previews" value="false">`,
		`<label class="switch"><input type="checkbox" class="switch-input" id="in-show_reply_previews" name="f.show_reply_previews" value="true" checked>`,
		`<span class="switch-on">On</span><span class="switch-off">Off</span>`,
		`<label class="field-label" for="in-show_reply_previews">`,
	} {
		if !strings.Contains(block, want) {
			t.Errorf("the switch lacks %q:\n%s", want, block)
		}
	}

	env.setGlobal("show_reply_previews", "false")

	if off := fieldBlock(t, env.settingsPage().Body.String(), "show_reply_previews"); strings.Contains(off, "value=\"true\" checked") {
		t.Errorf("an off switch is rendered checked")
	}
}

// An unchecked switch posts the hidden "false", a checked one "true" after it.
func TestSwitchPostsTrueAndFalse(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)
	env.setGlobal("show_reply_previews", "true")

	save := func(post []string) {
		t.Helper()

		form := browserForm(t, env.settingsPage().Body.String())
		form["f.show_reply_previews"] = post

		review := env.postForm("/global/settings/review", form)
		if review.Code != http.StatusOK {
			t.Fatalf("review of %v = %d", post, review.Code)
		}

		if rec := env.postForm("/global/settings/save", reviewForm(t, review.Body.String())); rec.Code != http.StatusSeeOther {
			t.Fatalf("save of %v = %d", post, rec.Code)
		}
	}

	save([]string{"false"})

	if env.global().ShowReplyPreviews {
		t.Errorf("an unchecked switch did not store false")
	}

	save([]string{"false", "true"})

	if !env.global().ShowReplyPreviews {
		t.Errorf("a checked switch did not store true")
	}

	// Left alone: nothing to review.
	if rec := env.postForm("/global/settings/review", browserForm(t, env.settingsPage().Body.String())); rec.Code != http.StatusSeeOther {
		t.Errorf("review of an untouched switch = %d", rec.Code)
	}
}

func TestChatTriStateRendersASegmentedControl(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	env.setGlobal("default_auto_summary_enabled", "true")
	env.setChat(groupChatID, "web_search_enabled", "false")

	body := env.getPage(groupSettings).Body.String()

	auto := fieldBlock(t, body, "auto_summary_enabled")
	for _, want := range []string{
		`<span class="field-label" id="lbl-auto_summary_enabled">`,
		`<div class="segmented" id="in-auto_summary_enabled" role="radiogroup" aria-labelledby="lbl-auto_summary_enabled">`,
		`<input type="radio" name="f.auto_summary_enabled" value="inherit" checked><span>Inherit (On)</span>`,
		`<input type="radio" name="f.auto_summary_enabled" value="true"><span>On</span>`,
		`<input type="radio" name="f.auto_summary_enabled" value="false"><span>Off</span>`,
	} {
		if !strings.Contains(auto, want) {
			t.Errorf("the segmented control lacks %q:\n%s", want, auto)
		}
	}

	if strings.Contains(auto, "<select") || strings.Contains(auto, `for="in-auto_summary_enabled"`) {
		t.Errorf("the tri-state still has a select or a label pointing at a group")
	}

	if keep := fieldBlock(t, body, "web_search_enabled"); !strings.Contains(keep, `value="false" checked`) {
		t.Errorf("the override is not the checked segment:\n%s", keep)
	}

	// The form posts exactly the values the select did.
	form := browserForm(t, body)
	if got := form["f.auto_summary_enabled"]; !reflect.DeepEqual(got, []string{inheritValue}) {
		t.Errorf("an inheriting tri-state posts %v", got)
	}

	if got := form["f.web_search_enabled"]; !reflect.DeepEqual(got, []string{"false"}) {
		t.Errorf("an overriding tri-state posts %v", got)
	}
}

func TestChatTriStateRadiosParseLikeTheSelectDid(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	env.setChat(groupChatID, "web_search_enabled", "true")

	form := browserForm(t, env.getPage(groupSettings).Body.String())
	form.Set("f.auto_summary_enabled", "true")
	form.Set("f.web_search_enabled", inheritValue)

	review := env.postForm(groupSettings+"/review", form)
	if review.Code != http.StatusOK {
		t.Fatalf("review = %d", review.Code)
	}

	if save := env.postForm(groupSettings+"/save", reviewForm(t, review.Body.String())); save.Code != http.StatusSeeOther {
		t.Fatalf("save = %d", save.Code)
	}

	got := env.groupChat()
	if got.AutoSummaryEnabled == nil || !*got.AutoSummaryEnabled || got.WebSearchEnabled != nil {
		t.Errorf("stored: auto = %v, web = %v; want an override on and no override", got.AutoSummaryEnabled, got.WebSearchEnabled)
	}
}

// The clear checkbox is one slot, right under the control: before the error,
// the help and the meta line, in both scopes.
func TestClearSlotSitsDirectlyUnderTheControl(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	pages := map[string]struct {
		body  string
		specs []adminconfig.FieldSpec
	}{
		"global": {env.settingsPage().Body.String(), adminconfig.GlobalFieldSpecs()},
		"chat":   {env.getPage(groupSettings).Body.String(), adminconfig.ChatFieldSpecs()},
	}

	for scope, page := range pages {
		checked := 0

		for _, spec := range page.specs {
			if !strings.Contains(page.body, `id="`+fieldAnchor(spec.Name)+`"`) {
				continue
			}

			block := fieldBlock(t, page.body, spec.Name)

			slot := strings.Index(block, `class="field-clear"`)
			if slot < 0 {
				continue
			}

			checked++

			for _, after := range []string{`class="field-error"`, `class="field-help"`, `class="field-meta"`, `class="field-hint"`} {
				if i := strings.Index(block, after); i >= 0 && i < slot {
					t.Errorf("%s %s: the clear checkbox comes after %s", scope, spec.Name, after)
				}
			}
		}

		if checked == 0 {
			t.Errorf("%s: no field offers a clear checkbox", scope)
		}
	}
}

func TestListFieldIsALabelledGroupWithListSemantics(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	block := fieldBlock(t, env.settingsPage().Body.String(), "content_extractors")

	for _, want := range []string{
		`<span class="field-label" id="lbl-content_extractors">`,
		`<div class="checklist-group" id="in-content_extractors" role="group" aria-labelledby="lbl-content_extractors">`,
		`<ol class="checklist" data-list>`,
	} {
		if !strings.Contains(block, want) {
			t.Errorf("the list lacks %q", want)
		}
	}

	if strings.Contains(block, `for="in-content_extractors"`) || strings.Contains(block, `<ol class="checklist" id=`) || strings.Contains(block, `<ol role=`) {
		t.Errorf("a label points at the list, or the list lost its semantics")
	}
}

func TestListFieldMarksTheGroupInvalidOnError(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())
	delete(form, "fl.content_extractors.on")

	rec := env.postForm("/global/settings/review", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("review = %d", rec.Code)
	}

	block := fieldBlock(t, rec.Body.String(), "content_extractors")
	for _, want := range []string{`aria-describedby="err-content_extractors"`, `type="checkbox" name="fl.content_extractors.on" value="readability" aria-invalid="true"`} {
		if !strings.Contains(block, want) {
			t.Errorf("the invalid list lacks %q:\n%s", want, block)
		}
	}
}

// A list changed elsewhere between the review and the save is caught like any
// other field, and the refreshed review can then be confirmed.
func TestListFieldStalePathAsksForConfirmation(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)
	env.setGlobal("content_extractors", "readability,trafilatura,domdistiller")

	form := browserForm(t, env.settingsPage().Body.String())
	form["fl.content_extractors.on"] = []string{"readability", "domdistiller"}

	review := env.postForm("/global/settings/review", form)
	if review.Code != http.StatusOK {
		t.Fatalf("review = %d", review.Code)
	}

	env.setGlobal("content_extractors", "trafilatura,readability")

	save := env.postForm("/global/settings/save", reviewForm(t, review.Body.String()))
	if save.Code != http.StatusConflict {
		t.Fatalf("stale save = %d, want 409", save.Code)
	}

	body := save.Body.String()
	if !strings.Contains(body, "Changed by someone else meanwhile") || !strings.Contains(body, `<td class="old">`) {
		t.Errorf("the stale review does not flag the list")
	}

	if got := adminconfig.GlobalFieldValue(env.global(), "content_extractors"); got != "trafilatura,readability" {
		t.Fatalf("a stale save wrote %q", got)
	}

	if again := env.postForm("/global/settings/save", reviewForm(t, body)); again.Code != http.StatusSeeOther {
		t.Fatalf("confirmed save = %d, body %s", again.Code, again.Body.String())
	}

	if got := adminconfig.GlobalFieldValue(env.global(), "content_extractors"); got != "readability,domdistiller" {
		t.Errorf("confirmed save stored %q", got)
	}
}

// A stored entry the catalogue no longer offers is rendered as a selected row;
// posting the form back untouched must not read as a change.
func TestUntouchedListWithAnEntryOutsideTheCatalogueIsNoChange(t *testing.T) {
	t.Parallel()

	f := listView(t, []string{"retired", "kagi"}, adminconfig.Deployment{})
	views := []sectionView{{Fields: []fieldView{*f}}}

	positions := map[string]string{}

	var on []string

	for _, c := range f.Choices() {
		positions[c.Value] = strconv.Itoa(c.Pos)

		if c.Selected {
			on = append(on, c.Value)
		}
	}

	form := listPost("search_providers", on, positions)
	form.Set("orig.search_providers", f.Orig)
	form.Set("before.search_providers", f.Before.Value)

	changes, err := parseChanges(postRequest(t, form), views, true)
	if err != nil || len(changes) != 0 {
		t.Fatalf("changes = %+v, err = %v; want none", changes, err)
	}

	// Dropping the outside entry is a change that shortens the list.
	form["fl.search_providers.on"] = []string{"kagi"}

	changes, err = parseChanges(postRequest(t, form), views, true)
	if err != nil || len(changes) != 1 || changes[0].Value != "kagi" {
		t.Fatalf("changes = %+v, err = %v; want the shortened list", changes, err)
	}
}

func TestPresetsHintPrintsTheTypableValue(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	body := env.settingsPage().Body.String()

	want := `<p class="field-presets-text" data-nojs-only>Presets: 0s (Off) · 30s · 2m</p>`
	if !strings.Contains(body, want) {
		t.Errorf("the no-script preset hint lacks %q", want)
	}
}
