package web

import (
	"context"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// listPost is what a browser posts for a list control: the marker, the
// checked options in page order and every row's position.
func listPost(name string, on []string, positions map[string]string) url.Values {
	form := url.Values{listPrefix + name: {"1"}}

	for _, option := range on {
		form.Add(listPrefix+name+".on", option)
	}

	for option, pos := range positions {
		form.Set(listPrefix+name+".pos."+option, pos)
	}

	return form
}

func TestListValueOrdersCheckedOptionsByPosition(t *testing.T) {
	t.Parallel()

	form := listPost("x", []string{"a", "b", "c"}, map[string]string{"a": "3", "b": "1", "c": "2"})

	got, posted := listValue(form, "x")
	if !posted || got != "b,c,a" {
		t.Errorf("listValue = %q, %v; want b,c,a", got, posted)
	}
}

func TestListValueDropsUncheckedOptions(t *testing.T) {
	t.Parallel()

	// "b" is unchecked: its position is still posted but ignored.
	form := listPost("x", []string{"a", "c"}, map[string]string{"a": "2", "b": "1", "c": "1"})

	got, _ := listValue(form, "x")
	if got != "c,a" {
		t.Errorf("listValue = %q, want c,a", got)
	}
}

func TestListValueBreaksTiesByPageOrder(t *testing.T) {
	t.Parallel()

	tie := listPost("x", []string{"c", "a", "b"}, map[string]string{"a": "1", "b": "1", "c": "1"})
	if got, _ := listValue(tie, "x"); got != "c,a,b" {
		t.Errorf("all tied = %q, want the page order c,a,b", got)
	}

	mixed := listPost("x", []string{"c", "a", "b"}, map[string]string{"a": "2", "b": "1", "c": "2"})
	if got, _ := listValue(mixed, "x"); got != "b,c,a" {
		t.Errorf("partly tied = %q, want b,c,a", got)
	}
}

func TestListValuePutsUnreadablePositionsLast(t *testing.T) {
	t.Parallel()

	form := listPost("x", []string{"a", "b", "c", "d"}, map[string]string{"a": "", "b": "2", "c": "junk", "d": "1"})

	if got, _ := listValue(form, "x"); got != "d,b,a,c" {
		t.Errorf("listValue = %q, want d,b,a,c", got)
	}
}

func TestListValueNeedsTheMarker(t *testing.T) {
	t.Parallel()

	if got, posted := listValue(url.Values{"f.x": {"a,b"}}, "x"); posted || got != "" {
		t.Errorf("without the marker: %q, %v", got, posted)
	}

	// A list with nothing checked posts only its marker.
	if got, posted := listValue(listPost("x", nil, nil), "x"); !posted || got != "" {
		t.Errorf("nothing checked: %q, %v", got, posted)
	}
}

func TestListValueKeepsEntriesOutsideTheCatalogue(t *testing.T) {
	t.Parallel()

	form := listPost("x", []string{"legacy", "a"}, map[string]string{"legacy": "1", "a": "2"})

	if got, _ := listValue(form, "x"); got != "legacy,a" {
		t.Errorf("listValue = %q, want legacy,a", got)
	}
}

// listView is the search providers field of a form with the given state.
func listView(t *testing.T, stored []string, d adminconfig.Deployment) *fieldView {
	t.Helper()

	runtime := adminconfig.DefaultRuntimeSettings()
	runtime.SearchProviders = stored
	settings := adminconfig.GlobalSettings{Runtime: &runtime}

	for _, f := range fieldsOf(buildSections(true, globalFieldValues(settings), settings, d)) {
		if f.Spec.Name == "search_providers" {
			return f
		}
	}

	t.Fatal("search_providers not in the form")

	return nil
}

func choiceValues(f *fieldView) []string {
	var values []string

	for _, c := range f.Choices() {
		values = append(values, c.Value)
	}

	return values
}

func TestChoicesListSelectedFirstInStoredOrder(t *testing.T) {
	t.Parallel()

	f := listView(t, []string{"kagi"}, adminconfig.Deployment{})

	if got := choiceValues(f); !reflect.DeepEqual(got, []string{"kagi", "tavily"}) {
		t.Errorf("choices = %v, want kagi (selected) before tavily", got)
	}

	choices := f.Choices()
	if !choices[0].Selected || choices[1].Selected {
		t.Errorf("selection = %v, %v", choices[0].Selected, choices[1].Selected)
	}

	if choices[0].Pos != 1 || choices[1].Pos != 2 {
		t.Errorf("positions = %d, %d", choices[0].Pos, choices[1].Pos)
	}

	if got := f.Positions(); !reflect.DeepEqual(got, []int{1, 2}) {
		t.Errorf("Positions = %v", got)
	}
}

func TestChoicesDisableAnUnavailableOptionUnlessSelected(t *testing.T) {
	t.Parallel()

	var d adminconfig.Deployment

	d.MarkUnavailable("search_providers", "kagi", "no Kagi key")
	d.MarkUnavailable("search_providers", "tavily", "no Tavily key")

	f := listView(t, []string{"tavily"}, d)

	byValue := map[string]optionView{}
	for _, c := range f.Choices() {
		byValue[c.Value] = c
	}

	if c := byValue["kagi"]; !c.Disabled || c.Reason != "no Kagi key" || c.Selected {
		t.Errorf("unselected unavailable option = %+v, want disabled with its reason", c)
	}

	if c := byValue["tavily"]; c.Disabled || !c.Selected || c.Reason != "no Tavily key" {
		t.Errorf("selected unavailable option = %+v, want enabled, selected, with its reason", c)
	}
}

func TestChoicesKeepAStoredEntryOutsideTheCatalogue(t *testing.T) {
	t.Parallel()

	f := listView(t, []string{"retired", "kagi"}, adminconfig.Deployment{})

	choices := f.Choices()
	if got := choiceValues(f); !reflect.DeepEqual(got, []string{"retired", "kagi", "tavily"}) {
		t.Fatalf("choices = %v", got)
	}

	if c := choices[0]; !c.Selected || c.Disabled || c.Label != "retired" {
		t.Errorf("outside entry = %+v, want a selected, enabled row labelled with its value", c)
	}
}

func TestListFieldRendersAChecklist(t *testing.T) {
	t.Parallel()

	var d adminconfig.Deployment

	d.MarkUnavailable("search_providers", "kagi", "no Kagi key")

	env := newSettingsEnv(t, func(deps *Deps) { deps.Deployment = d })
	env.setGlobal("search_providers", "tavily")

	body := env.settingsPage().Body.String()

	for _, want := range []string{
		`name="fl.search_providers" value="1"`,
		`name="fl.search_providers.on" value="tavily" checked`,
		`name="fl.search_providers.on" value="kagi" disabled`,
		`name="fl.search_providers.pos.tavily"`,
		`name="fl.search_providers.pos.kagi"`,
		"no Kagi key",
		"Checked entries are used in this order.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}

	for _, gone := range []string{`name="f.search_providers"`, "One entry per line", "<textarea id=\"in-search_providers\""} {
		if strings.Contains(body, gone) {
			t.Errorf("page still has %q", gone)
		}
	}
}

// An untouched checklist is no change, whatever the stored order.
func TestParseChangesIgnoresAnUntouchedChecklist(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)
	env.setGlobal("content_extractors", "domdistiller,readability")

	form := browserForm(t, env.settingsPage().Body.String())
	if got := form[listPrefix+"content_extractors.on"]; !reflect.DeepEqual(got, []string{"domdistiller", "readability"}) {
		t.Fatalf("checked rows = %v, want the stored ones in stored order", got)
	}

	if rec := env.postForm("/global/settings/review", form); rec.Code != 303 {
		t.Errorf("review of an untouched form = %d, want the nothing-to-review redirect", rec.Code)
	}
}

func TestParseChangesReordersByPositionAlone(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())
	// Stored: readability, trafilatura, domdistiller (positions 1, 2, 3).
	form.Set(listPrefix+"content_extractors.pos.domdistiller", "1")
	form.Set(listPrefix+"content_extractors.pos.readability", "2")
	form.Set(listPrefix+"content_extractors.pos.trafilatura", "3")

	changes, err := parseChanges(postRequest(t, form), buildSectionsFor(env), true)
	if err != nil {
		t.Fatal(err)
	}

	if len(changes) != 1 || changes[0].Field != "content_extractors" || changes[0].Value != "domdistiller,readability,trafilatura" {
		t.Errorf("changes = %+v", changes)
	}
}

func TestParseChangesUncheckingRemovesAnEntry(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := browserForm(t, env.settingsPage().Body.String())
	form[listPrefix+"content_extractors.on"] = []string{"readability", "domdistiller"}

	changes, err := parseChanges(postRequest(t, form), buildSectionsFor(env), true)
	if err != nil {
		t.Fatal(err)
	}

	if len(changes) != 1 || changes[0].Value != "readability,domdistiller" {
		t.Errorf("changes = %+v", changes)
	}
}

// The review page posts the value back as the plain text field; the save and
// "Edit again" must read it.
func TestParseChangesStillReadsTheTextForm(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	form := url.Values{
		"f.content_extractors":      {"domdistiller,readability"},
		"orig.content_extractors":   {"readability,trafilatura,domdistiller"},
		"before.content_extractors": {"readability,trafilatura,domdistiller"},
	}

	changes, err := parseChanges(postRequest(t, form), buildSectionsFor(env), true)
	if err != nil {
		t.Fatal(err)
	}

	if len(changes) != 1 || changes[0].Value != "domdistiller,readability" {
		t.Errorf("changes = %+v", changes)
	}
}

// A chat-scope list can be handed back to the global value: the clear
// checkbox wins over whatever the checklist holds.
func TestParseChangesClearsAChatListWithTheCheckbox(t *testing.T) {
	t.Parallel()

	spec := adminconfig.FieldSpec{Name: "search_providers", Kind: adminconfig.KindList, Enum: adminconfig.SearchProviderEnumOptions()}
	views := []sectionView{{Fields: []fieldView{{Spec: spec, Clearable: true}}}}

	form := listPost("search_providers", []string{"tavily"}, map[string]string{"tavily": "1", "kagi": "2"})
	form.Set("orig.search_providers", "kagi")
	form.Set("before.search_providers", "kagi")
	form.Set("beforeset.search_providers", "1")
	form.Set("clear.search_providers", "1")

	changes, err := parseChanges(postRequest(t, form), views, false)
	if err != nil {
		t.Fatal(err)
	}

	if len(changes) != 1 || !changes[0].Clear {
		t.Errorf("changes = %+v, want one Clear", changes)
	}

	// Emptying the checklist in the chat scope means the global value too.
	empty := listPost("search_providers", nil, nil)
	empty.Set("orig.search_providers", "kagi")
	empty.Set("before.search_providers", "kagi")
	empty.Set("beforeset.search_providers", "1")

	changes, err = parseChanges(postRequest(t, empty), views, false)
	if err != nil {
		t.Fatal(err)
	}

	if len(changes) != 1 || !changes[0].Clear {
		t.Errorf("emptied checklist: %+v, want one Clear", changes)
	}
}

func (e *settingsEnv) setGlobal(field, value string) {
	e.t.Helper()

	if err := e.service.SetGlobalSetting(context.Background(), field, value, testAdminID); err != nil {
		e.t.Fatalf("set %s: %v", field, err)
	}
}

// buildSectionsFor is the global form the env's server would build.
func buildSectionsFor(e *settingsEnv) []sectionView {
	e.t.Helper()

	settings := e.global()

	return buildSections(true, globalFieldValues(settings), settings, adminconfig.Deployment{})
}
