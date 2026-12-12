package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// chatValues is the state of every chat field of a chat with one override.
func chatValues(overridden map[string]string) map[string]fieldView {
	values := map[string]fieldView{}

	for _, spec := range adminconfig.ChatFieldSpecs() {
		fv := fieldView{Spec: spec, Inherited: "global " + spec.Name}

		switch spec.Kind {
		case adminconfig.KindBoolTriState:
			fv.Value = "false"
		case adminconfig.KindEnum:
			fv.Value = spec.Enum[0].Value
		default:
			fv.Value = "inherited text"
		}

		if v, ok := overridden[spec.Name]; ok {
			fv.Value, fv.Overridden = v, true
			fv.Before = adminconfig.StoredValue{Set: true, Value: v}
		}

		values[spec.Name] = fv
	}

	return values
}

func postRequest(t *testing.T, form url.Values) *http.Request {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	return req
}

func TestBuildSectionsGlobalFlattensSubHubsInCatalogueOrder(t *testing.T) {
	t.Parallel()

	settings := adminconfig.GlobalSettings{}
	sections := buildSections(true, globalFieldValues(settings), settings, adminconfig.Deployment{})

	var codes []string

	for _, s := range sections {
		codes = append(codes, s.Section.Code)
	}

	want := []string{"pe", "md", "ia", "rs", "ls", "tl", "tg", "tw", "ti", "ts", "sy"}
	if !reflect.DeepEqual(codes, want) {
		t.Fatalf("sections = %v, want %v", codes, want)
	}

	for _, s := range sections {
		if s.Hub && len(s.Fields) != 0 {
			t.Errorf("hub %s carries fields", s.Section.Code)
		}

		if !s.Hub && len(s.Fields) == 0 {
			t.Errorf("section %s is empty", s.Section.Code)
		}

		if s.Section.Parent != "" != s.Child() {
			t.Errorf("section %s: Child() disagrees with Parent", s.Section.Code)
		}
	}
}

func TestBuildSectionsSkipsHiddenFieldsAndEmptySections(t *testing.T) {
	t.Parallel()

	settings := adminconfig.GlobalSettings{}
	d := adminconfig.Deployment{HideWebSearch: true, HideImageGeneration: true}
	sections := buildSections(true, globalFieldValues(settings), settings, d)

	for _, s := range sections {
		for _, f := range s.Fields {
			switch f.Spec.Name {
			case "web_search_enabled", "search_providers", "image_generation_enabled", "image_generation_model",
				"image_generation_cooldown", "image_generation_timeout", "image_generation_max_concurrent":
				t.Errorf("hidden field %s is in section %s", f.Spec.Name, s.Section.Code)
			}
		}
	}
}

func TestBuildSectionsListsASharedFieldOnceAndLinksTheRest(t *testing.T) {
	t.Parallel()

	for _, global := range []bool{true, false} {
		settings := adminconfig.GlobalSettings{}
		values := chatValues(nil)

		if global {
			values = globalFieldValues(settings)
		}

		var inputs, refs []string

		for _, s := range buildSections(global, values, settings, adminconfig.Deployment{}) {
			for _, f := range s.Fields {
				if f.Spec.Name != "systemone_model" {
					continue
				}

				if f.Ref != "" {
					refs = append(refs, s.Section.Code+"->"+f.Ref)
				} else {
					inputs = append(inputs, s.Section.Code)
				}
			}
		}

		if !reflect.DeepEqual(inputs, []string{"md"}) || !reflect.DeepEqual(refs, []string{"ia->f-systemone_model"}) {
			t.Errorf("global=%v: inputs %v refs %v", global, inputs, refs)
		}
	}
}

func TestBuildSectionsChatScopeUsesChatFieldsOnly(t *testing.T) {
	t.Parallel()

	settings := adminconfig.GlobalSettings{ShowReplyPreviews: true}
	sections := buildSections(false, chatValues(nil), settings, adminconfig.Deployment{})

	chatNames := map[string]bool{}
	for _, spec := range adminconfig.ChatFieldSpecs() {
		chatNames[spec.Name] = true
	}

	count := 0

	for _, s := range sections {
		if s.Section.Code == "sy" {
			t.Errorf("a global-only section is on the chat form")
		}

		for _, f := range s.Fields {
			count++

			if !chatNames[f.Spec.Name] || f.Global {
				t.Errorf("field %s is not a chat field", f.Spec.Name)
			}

			if f.Spec.Kind == adminconfig.KindBoolTriState && f.Clearable {
				t.Errorf("tri-state %s has a clear box next to its Inherit choice", f.Spec.Name)
			}
		}
	}

	if count == 0 {
		t.Fatal("no chat fields")
	}

	// With previews off globally the preview fields disappear.
	off := buildSections(false, chatValues(nil), adminconfig.GlobalSettings{}, adminconfig.Deployment{})
	for _, s := range off {
		for _, f := range s.Fields {
			if f.Spec.Name == "preview_mode" || f.Spec.Name == "keep_tool_history" {
				t.Errorf("%s shown while previews are off", f.Spec.Name)
			}
		}
	}
}

func TestBuildSectionsMarksUnavailableOptions(t *testing.T) {
	t.Parallel()

	var d adminconfig.Deployment

	d.MarkUnavailable("search_providers", "kagi", "no API key")

	settings := adminconfig.GlobalSettings{}

	for _, f := range fieldsOf(buildSections(true, globalFieldValues(settings), settings, d)) {
		if f.Spec.Name != "search_providers" {
			continue
		}

		if f.Disabled["kagi"] != "no API key" {
			t.Fatalf("Disabled = %v", f.Disabled)
		}

		for _, c := range f.Choices() {
			if (c.Value == "kagi") != c.Disabled {
				t.Errorf("choice %s disabled = %v", c.Value, c.Disabled)
			}
		}

		return
	}

	t.Fatal("search_providers not in the form")
}

func TestParseChangesReadsOnlyEditedFields(t *testing.T) {
	t.Parallel()

	settings := adminconfig.GlobalSettings{CharacterName: "Fox"}
	views := buildSections(true, globalFieldValues(settings), settings, adminconfig.Deployment{})

	form := url.Values{
		"f.character_name":    {"Fox"}, // as rendered
		"orig.character_name": {"Fox"}, "before.character_name": {"Fox"},
		"f.language": {" German "}, "orig.language": {""}, "before.language": {""},
		"f.history_window": {"20"}, "orig.history_window": {"15"}, "before.history_window": {"15"},
		"f.fetch_timeout": {"10s"}, "orig.fetch_timeout": {"10s"}, "before.fetch_timeout": {"10s"},
	}

	changes, err := parseChanges(postRequest(t, form), views, true)
	if err != nil {
		t.Fatalf("parseChanges: %v", err)
	}

	want := []adminconfig.SettingChange{
		{Field: "language", Value: " German ", Before: adminconfig.StoredValue{Set: true, Value: ""}},
		{Field: "history_window", Value: "20", Before: adminconfig.StoredValue{Set: true, Value: "15"}},
	}
	if !reflect.DeepEqual(changes, want) {
		t.Fatalf("changes = %+v, want %+v", changes, want)
	}
}

func TestParseChangesTreatsEquivalentSpellingsAsUnchanged(t *testing.T) {
	t.Parallel()

	settings := adminconfig.GlobalSettings{}
	views := buildSections(true, globalFieldValues(settings), settings, adminconfig.Deployment{})

	form := url.Values{
		"f.fetch_timeout": {"10s "}, "orig.fetch_timeout": {"10s"}, "before.fetch_timeout": {"10s"},
		// A different spelling of the stored value is not a change either.
		"f.fetch_max_body_bytes": {"2 MiB"}, "orig.fetch_max_body_bytes": {"2097152"}, "before.fetch_max_body_bytes": {"2097152"},
	}

	changes, err := parseChanges(postRequest(t, form), views, true)
	if err != nil || len(changes) != 0 {
		t.Fatalf("changes = %+v, err = %v; want none", changes, err)
	}
}

func TestParseChangesNeverRepeatsAField(t *testing.T) {
	t.Parallel()

	settings := adminconfig.GlobalSettings{}
	views := buildSections(true, globalFieldValues(settings), settings, adminconfig.Deployment{})

	form := url.Values{
		"f.systemone_model": {"a", "b"}, "orig.systemone_model": {""}, "before.systemone_model": {""},
	}

	changes, err := parseChanges(postRequest(t, form), views, true)
	if err != nil {
		t.Fatalf("parseChanges: %v", err)
	}

	if len(changes) != 1 || changes[0].Value != "b" {
		t.Fatalf("changes = %+v, want the one last value", changes)
	}
}

func TestParseChangesIgnoresFieldsNotOnTheForm(t *testing.T) {
	t.Parallel()

	settings := adminconfig.GlobalSettings{}
	views := buildSections(true, globalFieldValues(settings), settings, adminconfig.Deployment{HideWebSearch: true})

	form := url.Values{
		"f.web_search_enabled": {"true"}, "orig.web_search_enabled": {"false"}, "before.web_search_enabled": {"false"},
		"f.not_a_field": {"x"}, "orig.not_a_field": {""}, "before.not_a_field": {""},
	}

	changes, err := parseChanges(postRequest(t, form), views, true)
	if err != nil || len(changes) != 0 {
		t.Fatalf("changes = %+v, err = %v; a hidden or unknown field must be ignored", changes, err)
	}
}

func TestParseChangesRequiresTheRenderedBaseline(t *testing.T) {
	t.Parallel()

	settings := adminconfig.GlobalSettings{}
	views := buildSections(true, globalFieldValues(settings), settings, adminconfig.Deployment{})

	for name, form := range map[string]url.Values{
		"no before": {"f.language": {"x"}, "orig.language": {""}},
		"no orig":   {"f.language": {"x"}, "before.language": {""}},
	} {
		if _, err := parseChanges(postRequest(t, form), views, true); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseChangesChatScope(t *testing.T) {
	t.Parallel()

	settings := adminconfig.GlobalSettings{ShowReplyPreviews: true}
	views := buildSections(false, chatValues(map[string]string{"language": "German", "web_search_enabled": "true"}), settings, adminconfig.Deployment{})

	inherit := func(name, before, set string) url.Values {
		return url.Values{
			"f." + name: {inheritValue}, "orig." + name: {before}, "before." + name: {before}, "beforeset." + name: {set},
		}
	}

	merge := func(forms ...url.Values) url.Values {
		out := url.Values{}

		for _, f := range forms {
			for k, v := range f {
				out[k] = v
			}
		}

		return out
	}

	form := merge(
		// Tri-state back to Inherit: a clear, because an override existed.
		inherit("web_search_enabled", "true", "1"),
		// Tri-state still inheriting and left on Inherit: nothing.
		url.Values{"f.keep_tool_history": {inheritValue}, "orig.keep_tool_history": {inheritValue}, "before.keep_tool_history": {""}, "beforeset.keep_tool_history": {"0"}},
		// A text with an override, emptied: use the global value.
		url.Values{"f.language": {""}, "orig.language": {"German"}, "before.language": {"German"}, "beforeset.language": {"1"}},
		// A text without an override, edited: a new override.
		url.Values{"f.character_name": {"Fox"}, "orig.character_name": {"inherited text"}, "before.character_name": {""}, "beforeset.character_name": {"0"}},
		// A text without an override, left as rendered (the inherited value): no override created.
		url.Values{"f.gender": {"inherited text"}, "orig.gender": {"inherited text"}, "before.gender": {""}, "beforeset.gender": {"0"}},
		// The clear checkbox on a field with no override is a no-op.
		url.Values{"clear.chat_model": {"1"}, "before.chat_model": {""}, "beforeset.chat_model": {"0"}},
	)

	changes, err := parseChanges(postRequest(t, form), views, false)
	if err != nil {
		t.Fatalf("parseChanges: %v", err)
	}

	got := map[string]adminconfig.SettingChange{}
	for _, c := range changes {
		got[c.Field] = c
	}

	if len(got) != 3 {
		t.Fatalf("changes = %+v, want 3", changes)
	}

	if c := got["web_search_enabled"]; !c.Clear || !c.Before.Set || c.Before.Value != "true" {
		t.Errorf("tri-state inherit = %+v", c)
	}

	if c := got["language"]; !c.Clear || !c.Before.Set {
		t.Errorf("emptied chat text = %+v", c)
	}

	if c := got["character_name"]; c.Clear || c.Value != "Fox" || c.Before.Set {
		t.Errorf("new override = %+v", c)
	}
}

func TestOverlaySubmittedKeepsTheRenderedBaseline(t *testing.T) {
	t.Parallel()

	settings := adminconfig.GlobalSettings{CharacterName: "Now"}
	views := buildSections(true, globalFieldValues(settings), settings, adminconfig.Deployment{})

	form := url.Values{
		"f.character_name": {"Mine"}, "orig.character_name": {"Rendered"}, "before.character_name": {"Rendered"},
		"clear.chat_model": {"1"}, "f.chat_model": {""}, "orig.chat_model": {"x"}, "before.chat_model": {"x"},
	}

	overlaySubmitted(postRequest(t, form), views)

	found := 0

	for _, f := range fieldsOf(views) {
		switch f.Spec.Name {
		case "character_name":
			found++

			if f.Current != "Mine" || f.Orig != "Rendered" || f.Before.Value != "Rendered" {
				t.Errorf("character_name = %+v", *f)
			}
		case "chat_model":
			found++

			if !f.Clear {
				t.Errorf("chat_model clear box lost")
			}
		case "language":
			if f.Current != f.Orig {
				t.Errorf("an unposted field changed")
			}
		}
	}

	if found != 2 {
		t.Fatalf("found %d overlaid fields", found)
	}
}

func TestValidateChangesReportsEveryFieldWithoutTheFieldPrefix(t *testing.T) {
	t.Parallel()

	settings := adminconfig.GlobalSettings{}
	views := buildSections(true, globalFieldValues(settings), settings, adminconfig.Deployment{})

	failures := validateChanges(views, []adminconfig.SettingChange{
		{Field: "history_window", Value: "abc"},
		{Field: "language", Value: ""},
		{Field: "character_name", Value: "Fox"},
		{Field: "gender", Clear: true},
	})

	if len(failures) != 3 {
		t.Fatalf("failures = %v", failures)
	}

	for field, text := range failures {
		if strings.HasPrefix(text, "field ") {
			t.Errorf("%s: %q keeps the prefix", field, text)
		}
	}
}

func TestControlsRenderForEveryFieldKindInBothScopes(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	settings := adminconfig.GlobalSettings{ShowReplyPreviews: true}

	chat := buildSections(false, chatValues(map[string]string{"language": "German", "web_search_enabled": "false"}), settings, adminconfig.Deployment{})
	global := buildSections(true, globalFieldValues(settings), settings, adminconfig.Deployment{})

	for name, sections := range map[string][]sectionView{"chat": chat, "global": global} {
		body, err := h.srv.renderer.render("settings", PageData{Data: settingsPageData{
			CSRF: "tok", Sections: sections, ReviewURL: "/r",
		}})
		if err != nil {
			t.Fatalf("%s: render: %v", name, err)
		}

		page := string(body)

		for _, f := range fieldsOf(sections) {
			if !strings.Contains(page, `name="orig.`+f.Spec.Name+`"`) {
				t.Errorf("%s: %s has no control", name, f.Spec.Name)
			}
		}
	}

	// Chat-only markings.
	body, _ := h.srv.renderer.render("settings", PageData{Data: settingsPageData{CSRF: "t", Sections: chat, ReviewURL: "/r"}})
	for _, want := range []string{"Overridden", "Inherited", `value="inherit"`, `name="beforeset.language" value="1"`, "Use the global value"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("chat form lacks %q", want)
		}
	}
}

func TestUnknownEnumValueStaysSelectableAsRendered(t *testing.T) {
	t.Parallel()

	spec := mustSpec(t, "default_interactivity_mode")
	f := fieldView{Spec: spec, Current: "legacy"}

	options := f.Options()
	if len(options) != len(spec.Enum)+1 || options[0].Value != "legacy" || !options[0].Selected {
		t.Fatalf("options = %+v", options)
	}

	profile := completeField(fieldView{Value: ""}, mustSpec(t, "default_interaction_profile"), true, adminconfig.Deployment{})
	if profile.Current != string(adminconfig.ProfileNonInteractive) {
		t.Errorf("an empty profile renders as %q", profile.Current)
	}
}

func mustSpec(t *testing.T, name string) adminconfig.FieldSpec {
	t.Helper()

	for _, spec := range adminconfig.GlobalFieldSpecs() {
		if spec.Name == name {
			return spec
		}
	}

	t.Fatalf("no spec %s", name)

	return adminconfig.FieldSpec{}
}

// A list that already holds an unavailable entry can be reordered or
// shortened; only adding an unavailable entry is refused.
func TestValidateChangesLetsAListKeepAnUnavailableEntry(t *testing.T) {
	t.Parallel()

	runtime := adminconfig.DefaultRuntimeSettings()
	runtime.SearchProviders = []string{"tavily", "kagi"}
	settings := adminconfig.GlobalSettings{Runtime: &runtime}

	var d adminconfig.Deployment

	d.MarkUnavailable("search_providers", "tavily", "no Tavily key")

	views := buildSections(true, globalFieldValues(settings), settings, d)
	stored := adminconfig.StoredValue{Set: true, Value: "tavily,kagi"}

	reorder := validateChanges(views, []adminconfig.SettingChange{{Field: "search_providers", Value: "kagi,tavily", Before: stored}})
	if len(reorder) != 0 {
		t.Errorf("a pure reorder was refused: %v", reorder)
	}

	shorten := validateChanges(views, []adminconfig.SettingChange{{Field: "search_providers", Value: "kagi", Before: stored}})
	if len(shorten) != 0 {
		t.Errorf("dropping the unavailable entry was refused: %v", shorten)
	}

	// Adding it where it was not stored is still refused.
	runtime.SearchProviders = []string{"kagi"}
	views = buildSections(true, globalFieldValues(settings), settings, d)

	added := validateChanges(views, []adminconfig.SettingChange{{Field: "search_providers", Value: "kagi,tavily", Before: adminconfig.StoredValue{Set: true, Value: "kagi"}}})
	if !strings.Contains(added["search_providers"], "is unavailable: no Tavily key") {
		t.Errorf("adding an unavailable entry: %v", added)
	}
}

// Browsers post line breaks as CRLF; the baseline and the stored value use LF.
func TestParseChangesNormalizesLineBreaks(t *testing.T) {
	t.Parallel()

	settings := adminconfig.GlobalSettings{}
	views := buildSections(true, globalFieldValues(settings), settings, adminconfig.Deployment{})

	// The stored value has a newline; the browser posts it back as CRLF.
	form := url.Values{
		"f.character_name": {"a\r\nb"}, "orig.character_name": {"a\r\nb"}, "before.character_name": {"a\r\nb"},
		"f.language": {"x\r\ny\rz"}, "orig.language": {"old"}, "before.language": {"line1\r\nline2"},
	}

	changes, err := parseChanges(postRequest(t, form), views, true)
	if err != nil {
		t.Fatalf("parseChanges: %v", err)
	}

	want := []adminconfig.SettingChange{
		{Field: "language", Value: "x\ny\nz", Before: adminconfig.StoredValue{Set: true, Value: "line1\nline2"}},
	}
	if !reflect.DeepEqual(changes, want) {
		t.Fatalf("changes = %+v, want %+v", changes, want)
	}
}

func TestOverlaySubmittedNormalizesLineBreaks(t *testing.T) {
	t.Parallel()

	settings := adminconfig.GlobalSettings{}
	views := buildSections(true, globalFieldValues(settings), settings, adminconfig.Deployment{})

	overlaySubmitted(postRequest(t, url.Values{
		"f.character_name": {"a\r\nb"}, "orig.character_name": {"a\r\nc"}, "before.character_name": {"a\r\nc"},
	}), views)

	for _, f := range fieldsOf(views) {
		if f.Spec.Name == "character_name" && (f.Current != "a\nb" || f.Orig != "a\nc" || f.Before.Value != "a\nc") {
			t.Errorf("character_name = %q / %q / %q", f.Current, f.Orig, f.Before.Value)
		}
	}
}

// In the chat scope a blank value means "use the global value" for every kind
// but the booleans.
func TestParseChangesChatBlankMeansUseGlobalForEveryNonBoolKind(t *testing.T) {
	t.Parallel()

	settings := adminconfig.GlobalSettings{ShowReplyPreviews: true}
	views := buildSections(false, chatValues(map[string]string{"preview_mode": "tools", "language": "German"}), settings, adminconfig.Deployment{})

	for _, field := range []string{"preview_mode", "language"} {
		form := url.Values{
			"f." + field: {""}, "orig." + field: {"x"}, "before." + field: {"x"}, "beforeset." + field: {"1"},
		}

		changes, err := parseChanges(postRequest(t, form), views, false)
		if err != nil || len(changes) != 1 || !changes[0].Clear || changes[0].Field != field {
			t.Errorf("%s: changes = %+v, err = %v; want a clear", field, changes, err)
		}
	}

	// In the global scope a blank non-clearable value is an error to report,
	// not a clear.
	global := buildSections(true, globalFieldValues(adminconfig.GlobalSettings{}), adminconfig.GlobalSettings{}, adminconfig.Deployment{})
	form := url.Values{"f.history_window": {""}, "orig.history_window": {"15"}, "before.history_window": {"15"}}

	changes, err := parseChanges(postRequest(t, form), global, true)
	if err != nil || len(changes) != 1 || changes[0].Clear {
		t.Errorf("global blank int: changes = %+v, err = %v; want a value change that fails validation", changes, err)
	}
}

func TestSizeAndDurationInputsAreReadable(t *testing.T) {
	t.Parallel()

	settings := adminconfig.GlobalSettings{}
	byName := map[string]fieldView{}

	for _, f := range fieldsOf(buildSections(true, globalFieldValues(settings), settings, adminconfig.Deployment{})) {
		byName[f.Spec.Name] = *f
	}

	size := byName["fetch_max_body_bytes"]
	if size.Value != "2097152" || size.Current != "2 MiB" || size.Orig != "2 MiB" {
		t.Errorf("size = value %q current %q orig %q", size.Value, size.Current, size.Orig)
	}

	// A zero shown as "Off" cannot be typed back: the stored form stays.
	if zero := readableInput(mustSpec(t, "sticker_proactive_cooldown"), "0s"); zero != "0s" {
		t.Errorf("zero duration input = %q", zero)
	}

	// An untouched size field is no change, whatever its spelling.
	views := buildSections(true, globalFieldValues(settings), settings, adminconfig.Deployment{})
	form := url.Values{"f.fetch_max_body_bytes": {"2 MiB"}, "orig.fetch_max_body_bytes": {"2 MiB"}, "before.fetch_max_body_bytes": {"2097152"}}

	if changes, err := parseChanges(postRequest(t, form), views, true); err != nil || len(changes) != 0 {
		t.Errorf("untouched size: changes = %+v, err = %v", changes, err)
	}

	// Editing it changes it.
	form.Set("f.fetch_max_body_bytes", "3 MiB")

	if changes, _ := parseChanges(postRequest(t, form), views, true); len(changes) != 1 || changes[0].Value != "3 MiB" {
		t.Errorf("edited size: changes = %+v", changes)
	}
}

func TestClearNoopMatchesWhatThereIsToClear(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		f    fieldView
		want bool
	}{
		"global empty":       {fieldView{Global: true, Before: adminconfig.StoredValue{Set: true}}, true},
		"global with value":  {fieldView{Global: true, Before: adminconfig.StoredValue{Set: true, Value: "x"}}, false},
		"chat no override":   {fieldView{}, true},
		"chat with override": {fieldView{Before: adminconfig.StoredValue{Set: true, Value: "x"}}, false},
	} {
		if got := tc.f.ClearNoop(); got != tc.want {
			t.Errorf("%s: ClearNoop = %v", name, got)
		}
	}
}
