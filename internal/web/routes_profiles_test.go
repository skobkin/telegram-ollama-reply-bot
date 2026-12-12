package web

import (
	"context"
	stdhtml "html"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// profileEnv is a chat env with the profile catalog wired and the named custom
// profiles (copies of talk_low: react 0.35, reply 0.45) created.
func profileEnv(t *testing.T, names ...string) (*settingsEnv, []adminconfig.CustomProfile) {
	t.Helper()

	env := newChatEnv(t)

	return env, withProfiles(t, env, names...)
}

func profilePath(id adminconfig.InteractionProfile) string { return "/global/profiles/" + string(id) }

// editorForm is what a browser posts for the editor of a custom profile, with
// edits applied.
func editorForm(p adminconfig.CustomProfile, edit func(url.Values)) url.Values {
	f := formOfProfile(p)
	form := url.Values{
		"name":     {f.Name},
		"revision": {strconv.FormatInt(p.Revision, 10)},
	}

	if f.AllowReact {
		form.Set("allow_react", "1")
	}

	if f.AllowReply {
		form.Set("allow_reply", "1")
	}

	for key, value := range f.Values {
		form.Set(key, value)
	}

	if edit != nil {
		edit(form)
	}

	return form
}

func (e *settingsEnv) storedProfile(id adminconfig.InteractionProfile) adminconfig.CustomProfile {
	e.t.Helper()

	p, found, err := e.service.GetProfile(context.Background(), id)
	if err != nil || !found {
		e.t.Fatalf("read profile %s: found=%v err=%v", id, found, err)
	}

	return p
}

func TestProfilePagesAndNavNeedTheCatalog(t *testing.T) {
	env := newChatEnv(t)

	if strings.Contains(env.getPage("/status").Body.String(), `href="/global/profiles"`) {
		t.Errorf("the navigation offers Profiles without a catalog")
	}

	for _, path := range []string{"/global/profiles", "/global/profiles/talk_low", "/global/profiles/custom:aaaaaaaa/delete"} {
		if rec := env.getPage(path); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s without a catalog = %d, want 404", path, rec.Code)
		}
	}

	if rec := env.postForm("/global/profiles", url.Values{"copy_from": {"talk_low"}, "name": {"X"}}); rec.Code != http.StatusNotFound {
		t.Errorf("copy without a catalog = %d, want 404", rec.Code)
	}
}

func TestProfileNavEntryIsUnderSettingsBetweenPromptsAndBackup(t *testing.T) {
	env, _ := profileEnv(t)

	body := env.getPage("/global/profiles").Body.String()
	prompts, profiles, backup := strings.Index(body, `href="/global/prompts"`), strings.Index(body, `href="/global/profiles"`), strings.Index(body, `href="/global/backup"`)

	if prompts < 0 || profiles < 0 || backup < 0 || prompts >= profiles || profiles >= backup {
		t.Fatalf("nav order prompts=%d profiles=%d backup=%d", prompts, profiles, backup)
	}

	// The editor page keeps the entry active.
	if edit := env.getPage("/global/profiles/talk_low").Body.String(); !strings.Contains(edit, `aria-current="page"`) {
		t.Errorf("no active navigation entry on the editor")
	}
}

func TestProfileListShowsBuiltinsAndCustomWithUsage(t *testing.T) {
	env, profiles := profileEnv(t, "Zebra", "alpha")
	zebra := profiles[0]

	env.setGlobal("default_interaction_profile", string(zebra.ID))
	env.setChat(groupChatID, "interaction_profile", string(zebra.ID))
	env.setChat(privateChatID, "interaction_profile", string(zebra.ID))

	rec := env.getPage("/global/profiles")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	body := rec.Body.String()
	for _, want := range []string{"Non-interactive", "Reactions (low)", "Talk (high)", ">alpha<", ">Zebra<", "Built-in", "Custom", "Global default, 2 chats", "Not used", "0.35 / 0.45", "off / off"} {
		if !strings.Contains(body, want) {
			t.Errorf("the list does not show %q", want)
		}
	}

	// Built-ins first, custom profiles by name after them.
	if talkHigh, alpha, zebra := strings.Index(body, ">Talk (high)<"), strings.Index(body, ">alpha<"), strings.Index(body, ">Zebra<"); talkHigh >= alpha || alpha >= zebra {
		t.Errorf("rows are not built-ins then custom by name")
	}

	if got := strings.Count(body, `name="copy_from"`); got != 7 {
		t.Errorf("%d copy forms, want one per profile (7)", got)
	}

	if strings.Contains(body, strconv.FormatInt(privateChatID, 10)) {
		t.Errorf("the list leaks a private chat ID")
	}
}

func TestProfileCopyCreatesAProfileWithTheCopiedCoefficients(t *testing.T) {
	env, _ := profileEnv(t)

	rec := env.postForm("/global/profiles", url.Values{"copy_from": {"talk_high"}, "name": {" My profile "}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("copy = %d: %s", rec.Code, rec.Body.String())
	}

	list, err := env.service.ListProfiles(context.Background())
	if err != nil || len(list) != 1 {
		t.Fatalf("profiles = %v, %v", list, err)
	}

	got := list[0]
	if got.Name != "My profile" || got.ReactionThreshold != 0.25 || got.ReplyThreshold != 0.40 || got.IntrusionPenalty != 0.30 ||
		got.RelevanceWeight != 0.45 || got.ContributionWeight != 0.55 || !got.AllowReact || !got.AllowReply || got.Revision != 1 {
		t.Errorf("copied profile = %+v", got)
	}

	if loc := rec.Header().Get("Location"); loc != profilePath(got.ID) {
		t.Errorf("redirect = %q, want the editor of the new profile", loc)
	}

	if page := env.getPage(rec.Header().Get("Location")).Body.String(); !strings.Contains(page, "created") {
		t.Errorf("no confirmation flash on the editor")
	}

	// A custom profile can be copied too.
	if rec := env.postForm("/global/profiles", url.Values{"copy_from": {string(got.ID)}, "name": {"Second"}}); rec.Code != http.StatusSeeOther {
		t.Errorf("copy of a custom profile = %d", rec.Code)
	}
}

func TestProfileCopyRefusalKeepsTheNameAndSaysWhy(t *testing.T) {
	env, _ := profileEnv(t, "Taken")

	for _, tc := range []struct {
		name, from, want string
	}{
		{"taken", "talk_low", "already used"},
		{"Talk (low)", "talk_low", "already used"},
		{"   ", "talk_low", "1 to 40 characters"},
		{strings.Repeat("x", 41), "talk_low", "1 to 40 characters"},
		{"Fine", "custom:deadbeef", "no longer exists"},
	} {
		name := tc.name
		if tc.name == "taken" {
			name = "TAKEN"
		}

		rec := env.postForm("/global/profiles", url.Values{"copy_from": {tc.from}, "name": {name}})
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("copy as %q = %d, want 422", name, rec.Code)

			continue
		}

		body := rec.Body.String()
		if !strings.Contains(body, tc.want) {
			t.Errorf("copy as %q: the page does not say %q", name, tc.want)
		}

		if strings.TrimSpace(name) != "" && tc.from == "talk_low" && !strings.Contains(body, `value="`+name+`"`) {
			t.Errorf("copy as %q: the typed name is not kept", name)
		}
	}

	if list, _ := env.service.ListProfiles(context.Background()); len(list) != 1 {
		t.Errorf("%d profiles after the refusals, want the one that existed", len(list))
	}
}

var (
	rectPattern = regexp.MustCompile(`<rect class="band band-(\w+)" data-band="\w+" x="(\d+)" y="18" width="(\d+)"`)
	ariaPattern = regexp.MustCompile(`<svg class="bands"[^>]*aria-label="([^"]*)"`)
)

// bandsIn reads the band rectangles of a page: key -> [x, width].
func bandsIn(t *testing.T, body string) map[string][2]int {
	t.Helper()

	out := map[string][2]int{}

	for _, m := range rectPattern.FindAllStringSubmatch(body, -1) {
		x, _ := strconv.Atoi(m[2])
		w, _ := strconv.Atoi(m[3])
		out[m[1]] = [2]int{x, w}
	}

	if len(out) != 3 {
		t.Fatalf("bands = %v in %.400s", out, body)
	}

	return out
}

func TestProfileEditorRendersTheNumbersAndABandBarMatchingThem(t *testing.T) {
	env, profiles := profileEnv(t, "Lively")
	p := profiles[0]

	rec := env.getPage(profilePath(p.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	body := rec.Body.String()

	for _, want := range []string{
		`name="revision" value="1"`, `name="name" value="Lively"`,
		`name="allow_react" value="1"`, `name="reaction_threshold" value="0.35"`, `name="reply_threshold" value="0.45"`,
		`name="relevance_weight" value="0.45"`, `name="intrusion_penalty" value="0.5"`, `name="max_intrusion" value="0.8"`,
		`data-profile-editor`, `data-profile-bands`, "Save", "Reset", "Cancel", "Delete profile",
		"<output data-contribution>0.55</output>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the editor does not contain %q", want)
		}
	}

	// Ignore up to 0.35, react 0.35 to 0.45, reply from 0.45 (scale 1000).
	bands := bandsIn(t, body)
	if bands["ignore"] != [2]int{0, 350} || bands["react"] != [2]int{350, 100} || bands["reply"] != [2]int{450, 550} {
		t.Errorf("bands = %v", bands)
	}

	// The SVG is a described image and the numbers are in the text too.
	label := ariaPattern.FindStringSubmatch(body)
	if label == nil || !strings.Contains(label[1], "Ignore below 0.35") || !strings.Contains(label[1], "React from 0.35 to below 0.45") || !strings.Contains(label[1], "Reply from 0.45") {
		t.Errorf("aria-label = %v", label)
	}

	if !strings.Contains(body, `role="img"`) || !strings.Contains(body, "Ignore below 0.35. React from 0.35 to below 0.45. Reply from 0.45.") {
		t.Errorf("the bands are not described in text")
	}

	if strings.Count(body, `aria-hidden="true"><rect class="band-hit"`) != 2 {
		t.Errorf("the handles are not hidden from assistive technology")
	}

	// Strict CSP: nothing inline.
	for _, banned := range []string{" style=", "<style", "onclick=", "onpointer", "<script>"} {
		if strings.Contains(body, banned) {
			t.Errorf("the editor contains %q", banned)
		}
	}
}

func TestBandsFollowTheAllowedActions(t *testing.T) {
	for _, tc := range []struct {
		name       string
		react, rep bool
		wantBands  map[string][2]int
		summary    string
		hidden     []bool
	}{
		{"both", true, true, map[string][2]int{"ignore": {0, 300}, "react": {300, 200}, "reply": {500, 500}}, "Ignore below 0.3. React from 0.3 to below 0.5. Reply from 0.5.", []bool{false, false}},
		{"reactions only", true, false, map[string][2]int{"ignore": {0, 300}, "react": {300, 700}, "reply": {500, 0}}, "Ignore below 0.3. React from 0.3.", []bool{false, true}},
		{"replies only", false, true, map[string][2]int{"ignore": {0, 500}, "react": {300, 0}, "reply": {500, 500}}, "Ignore below 0.5. Reply from 0.5.", []bool{true, false}},
		{"neither", false, false, map[string][2]int{"ignore": {0, 1000}, "react": {300, 0}, "reply": {500, 0}}, "Never acts: reactions and replies are both off.", []bool{true, true}},
	} {
		view := bandsOf(tc.react, tc.rep, 0.3, 0.5, true)

		got := map[string][2]int{}
		for _, s := range view.Segments {
			got[s.Key] = [2]int{s.X, s.Width}
		}

		for key, want := range tc.wantBands {
			if got[key] != want {
				t.Errorf("%s: band %s = %v, want %v", tc.name, key, got[key], want)
			}
		}

		if view.Summary != tc.summary {
			t.Errorf("%s: summary = %q, want %q", tc.name, view.Summary, tc.summary)
		}

		if view.Handles[0].Off != tc.hidden[0] || view.Handles[1].Off != tc.hidden[1] {
			t.Errorf("%s: handles off = %v %v", tc.name, view.Handles[0].Off, view.Handles[1].Off)
		}
	}

	// Inverted thresholds (a refused form being shown again) never produce a
	// negative width.
	for _, s := range bandsOf(true, true, 0.8, 0.2, true).Segments {
		if s.Width < 0 {
			t.Errorf("band %s has width %d", s.Key, s.Width)
		}
	}
}

func TestBuiltinProfileIsReadOnlyWithACopyForm(t *testing.T) {
	env, _ := profileEnv(t)

	rec := env.getPage("/global/profiles/talk_low")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	body := rec.Body.String()
	for _, want := range []string{"built-in profile", "Talk (low)", "0.35", "0.45", `name="copy_from" value="talk_low"`, "cannot be changed"} {
		if !strings.Contains(body, want) {
			t.Errorf("the built-in page does not show %q", want)
		}
	}

	for _, banned := range []string{`name="reaction_threshold"`, `name="revision"`, "data-profile-editor", "data-profile-bands", "Delete profile"} {
		if strings.Contains(body, banned) {
			t.Errorf("the built-in page contains %q", banned)
		}
	}

	if bands := bandsIn(t, body); bands["react"] != [2]int{350, 100} {
		t.Errorf("bands = %v", bands)
	}
}

func TestBuiltinProfilesRejectWrites(t *testing.T) {
	env, _ := profileEnv(t)

	for _, tc := range []struct{ path string }{{"/global/profiles/talk_low"}, {"/global/profiles/non_interactive/delete"}} {
		rec := env.postForm(tc.path, url.Values{"name": {"x"}, "confirm": {"1"}, "revision": {"1"}})
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s = %d, want 405", tc.path, rec.Code)
		}
	}

	if rec := env.getPage("/global/profiles/talk_low/delete"); rec.Code != http.StatusNotFound {
		t.Errorf("delete page of a built-in = %d, want 404", rec.Code)
	}

	for _, path := range []string{"/global/profiles/nope", "/global/profiles/custom:abcdef01", "/global/profiles/custom:ABCDEF01"} {
		if rec := env.getPage(path); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}

		if rec := env.postForm(path, url.Values{"revision": {"1"}}); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", path, rec.Code)
		}
	}
}

func TestProfileSaveStoresTheEditsAndFollowsTheRelevanceWeight(t *testing.T) {
	env, profiles := profileEnv(t, "Lively")
	p := profiles[0]

	rec := env.postForm(profilePath(p.ID), editorForm(p, func(f url.Values) {
		f.Set("name", "Livelier")
		f.Set("reaction_threshold", "0.3")
		f.Set("reply_threshold", "0.6")
		f.Set("relevance_weight", "0.7")
		f.Set("intrusion_penalty", "0.2")
		f.Set("reaction_suitability_min", "0.1")
		f.Set("reply_suitability_min", "0.2")
		f.Set("max_intrusion", "0.9")
		f.Del("allow_reply")
	}))

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != profilePath(p.ID) {
		t.Fatalf("save = %d to %q: %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}

	got := env.storedProfile(p.ID)
	want := adminconfig.CustomProfile{
		Name: "Livelier", AllowReact: true, AllowReply: false, ReactionThreshold: 0.3, ReplyThreshold: 0.6,
		RelevanceWeight: 0.7, ContributionWeight: 0.3, IntrusionPenalty: 0.2,
		ReactionSuitabilityMin: 0.1, ReplySuitabilityMin: 0.2, MaxIntrusion: 0.9, Revision: 2,
	}

	got.ID, got.CreatedAt, got.UpdatedAt, got.UpdatedBy = "", p.CreatedAt, p.UpdatedAt, 0
	want.CreatedAt, want.UpdatedAt = p.CreatedAt, p.UpdatedAt

	if got != want {
		t.Errorf("stored = %+v\nwant   %+v", got, want)
	}

	page := env.getPage(profilePath(p.ID)).Body.String()
	if !strings.Contains(page, "Profile saved.") || !strings.Contains(page, `name="revision" value="2"`) || !strings.Contains(page, "<output data-contribution>0.3</output>") {
		t.Errorf("the editor after the save: %.300s", page)
	}

	// Saving the same content again writes nothing.
	again := env.storedProfile(p.ID)

	rec = env.postForm(profilePath(p.ID), editorForm(again, nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("no-op save = %d", rec.Code)
	}

	if env.storedProfile(p.ID).Revision != 2 {
		t.Errorf("a save that changes nothing bumped the revision")
	}

	if !strings.Contains(env.getPage(profilePath(p.ID)).Body.String(), "Nothing changed.") {
		t.Errorf("no notice for a save that changed nothing")
	}
}

func TestProfileSaveRefusalIs422AndKeepsTheInput(t *testing.T) {
	env, profiles := profileEnv(t, "Lively", "Other")
	p := profiles[0]

	for _, tc := range []struct {
		name string
		edit func(url.Values)
		want string
	}{
		{"reaction above reply", func(f url.Values) { f.Set("reaction_threshold", "0.9"); f.Set("reply_threshold", "0.2") }, "Reaction threshold must not exceed the reply threshold."},
		{"not a number", func(f url.Values) { f.Set("intrusion_penalty", "lots") }, "Intrusion penalty must be a number from 0 to 1."},
		{"out of range", func(f url.Values) { f.Set("max_intrusion", "1.5") }, "Maximum intrusion must be a number from 0 to 1."},
		{"not finite", func(f url.Values) { f.Set("relevance_weight", "NaN") }, "Relevance weight must be a number"},
		{"empty", func(f url.Values) { f.Set("reply_suitability_min", "") }, "Reply suitability minimum must be a number"},
		{"name taken", func(f url.Values) { f.Set("name", "other") }, "already used"},
		{"built-in name", func(f url.Values) { f.Set("name", "Talk (high)") }, "already used"},
		{"blank name", func(f url.Values) { f.Set("name", "  ") }, "1 to 40 characters"},
	} {
		form := editorForm(p, tc.edit)
		rec := env.postForm(profilePath(p.ID), form)

		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: status = %d, want 422", tc.name, rec.Code)

			continue
		}

		body := rec.Body.String()
		if !strings.Contains(body, tc.want) {
			t.Errorf("%s: the page does not say %q", tc.name, tc.want)
		}

		// What was typed is still in the form.
		for key, value := range form {
			if key == "csrf" || key == "name" && strings.TrimSpace(value[0]) == "" {
				continue
			}

			if want := `name="` + key + `" value="` + stdhtml.EscapeString(value[0]) + `"`; key != "allow_react" && key != "allow_reply" && !strings.Contains(body, want) {
				t.Errorf("%s: the form lost %s", tc.name, want)
			}
		}

		if stored := env.storedProfile(p.ID); stored.Revision != 1 || stored.Name != "Lively" {
			t.Errorf("%s: a refused save changed the profile: %+v", tc.name, stored)
		}
	}
}

func TestProfileSaveFromAStaleFormIs409WithTheCurrentValues(t *testing.T) {
	env, profiles := profileEnv(t, "Lively")
	p := profiles[0]

	// Someone else saves first.
	other := p
	other.ReactionThreshold = 0.4

	if _, err := env.service.UpdateProfile(context.Background(), other, 1, testAdminID); err != nil {
		t.Fatalf("update: %v", err)
	}

	rec := env.postForm(profilePath(p.ID), editorForm(p, func(f url.Values) { f.Set("max_intrusion", "0.95") }))
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale save = %d, want 409", rec.Code)
	}

	body := rec.Body.String()
	for _, want := range []string{"changed after you opened it", `name="revision" value="2"`, `name="reaction_threshold" value="0.4"`, `name="max_intrusion" value="0.8"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the stale page does not contain %q", want)
		}
	}

	if got := env.storedProfile(p.ID); got.MaxIntrusion != 0.8 || got.Revision != 2 {
		t.Errorf("a stale save wrote: %+v", got)
	}

	// A form without a usable revision is treated the same way.
	rec = env.postForm(profilePath(p.ID), editorForm(p, func(f url.Values) { f.Set("revision", "x") }))
	if rec.Code != http.StatusConflict {
		t.Errorf("bad revision = %d, want 409", rec.Code)
	}
}

// A stale form with a bad number must not get a 422 that hides the staleness:
// fixing the number and resubmitting would overwrite the other save.
func TestStaleProfileFormWithInvalidInputIs409NotARetryableRefusal(t *testing.T) {
	env, profiles := profileEnv(t, "Lively")
	p := profiles[0]

	other := p
	other.ReactionThreshold = 0.4

	if _, err := env.service.UpdateProfile(context.Background(), other, 1, testAdminID); err != nil {
		t.Fatalf("update: %v", err)
	}

	rec := env.postForm(profilePath(p.ID), editorForm(p, func(f url.Values) { f.Set("max_intrusion", "1.5") }))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "changed after you opened it") {
		t.Fatalf("stale + invalid = %d, want 409 with the notice", rec.Code)
	}

	if got := env.storedProfile(p.ID); got.ReactionThreshold != 0.4 || got.Revision != 2 {
		t.Errorf("stored = %+v", got)
	}
}

// A 422 re-render carries the revision the form was opened from, so a later
// change by someone else is still caught when it is resubmitted.
func TestProfileRefusalKeepsThePostedRevisionAndResubmitIsStale(t *testing.T) {
	env, profiles := profileEnv(t, "Lively")
	p := profiles[0]

	bad := editorForm(p, func(f url.Values) { f.Set("max_intrusion", "1.5") })

	rec := env.postForm(profilePath(p.ID), bad)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `name="revision" value="1"`) {
		t.Fatalf("refusal = %d, revision not the posted one", rec.Code)
	}

	// Someone else saves while the corrected form is open.
	other := p
	other.ReactionThreshold = 0.4

	if _, err := env.service.UpdateProfile(context.Background(), other, 1, testAdminID); err != nil {
		t.Fatalf("update: %v", err)
	}

	fixed := editorForm(p, func(f url.Values) { f.Set("max_intrusion", "0.9") })
	if rec := env.postForm(profilePath(p.ID), fixed); rec.Code != http.StatusConflict {
		t.Fatalf("resubmit = %d, want 409", rec.Code)
	}

	if got := env.storedProfile(p.ID); got.ReactionThreshold != 0.4 || got.MaxIntrusion != 0.8 {
		t.Errorf("the other save was overwritten: %+v", got)
	}

	// A 422 from a name clash after the other save also keeps the posted revision.
	clash := editorForm(p, func(f url.Values) { f.Set("name", "Talk (low)") })
	if rec := env.postForm(profilePath(p.ID), clash); rec.Code != http.StatusConflict {
		t.Errorf("stale name clash = %d, want 409", rec.Code)
	}
}

func TestProfileSaveOfADeletedProfileIs404(t *testing.T) {
	env, profiles := profileEnv(t, "Lively")
	p := profiles[0]

	if err := env.service.DeleteProfile(context.Background(), p.ID, testAdminID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if rec := env.postForm(profilePath(p.ID), editorForm(p, nil)); rec.Code != http.StatusNotFound {
		t.Errorf("save of a deleted profile = %d, want 404", rec.Code)
	}
}

func TestProfileWritesNeedCSRFAndSameOrigin(t *testing.T) {
	env, profiles := profileEnv(t, "Lively")
	p := profiles[0]

	for _, tc := range []struct {
		path string
		form url.Values
	}{
		{"/global/profiles", url.Values{"copy_from": {"talk_low"}, "name": {"Copy"}}},
		{profilePath(p.ID), editorForm(p, func(f url.Values) { f.Set("name", "Renamed") })},
		{profilePath(p.ID) + "/delete", url.Values{"confirm": {"1"}}},
	} {
		if rec := env.post(tc.path, tc.form, withCookies(env.session)); rec.Code != http.StatusForbidden {
			t.Errorf("POST %s without csrf = %d, want 403", tc.path, rec.Code)
		}

		form := url.Values{"csrf": {env.csrf}}
		for k, v := range tc.form {
			form[k] = v
		}

		if rec := env.post(tc.path, form, withCookies(env.session), withHeader("Origin", "https://evil.example.test")); rec.Code != http.StatusForbidden {
			t.Errorf("POST %s from a foreign origin = %d, want 403", tc.path, rec.Code)
		}
	}

	if list, _ := env.service.ListProfiles(context.Background()); len(list) != 1 || list[0].Name != "Lively" {
		t.Errorf("a refused request changed the profiles: %+v", list)
	}

	// Signed-out requests go to the sign-in page.
	if rec := env.get("/global/profiles"); rec.Code != http.StatusSeeOther {
		t.Errorf("signed-out GET = %d", rec.Code)
	}
}

func TestProfileDeleteAsksThenDeletes(t *testing.T) {
	env, profiles := profileEnv(t, "Lively")
	p := profiles[0]

	page := env.getPage(profilePath(p.ID) + "/delete")
	if page.Code != http.StatusOK {
		t.Fatalf("confirmation = %d", page.Code)
	}

	body := page.Body.String()
	if !strings.Contains(body, "Delete the profile") || !strings.Contains(body, "Lively") || !strings.Contains(body, `name="confirm" value="1"`) {
		t.Errorf("confirmation page: %.400s", body)
	}

	// Without the confirmation field nothing is deleted.
	rec := env.postForm(profilePath(p.ID)+"/delete", url.Values{})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != profilePath(p.ID)+"/delete" {
		t.Errorf("unconfirmed delete = %d to %q", rec.Code, rec.Header().Get("Location"))
	}

	env.storedProfile(p.ID)

	rec = env.postForm(profilePath(p.ID)+"/delete", url.Values{"confirm": {"1"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/global/profiles" {
		t.Fatalf("delete = %d to %q", rec.Code, rec.Header().Get("Location"))
	}

	if _, found, _ := env.service.GetProfile(context.Background(), p.ID); found {
		t.Errorf("the profile is still stored")
	}

	if list := env.getPage("/global/profiles").Body.String(); !strings.Contains(list, "deleted") || strings.Contains(list, ">Lively<") {
		t.Errorf("list after the delete: flash or row wrong")
	}

	if rec := env.postForm(profilePath(p.ID)+"/delete", url.Values{"confirm": {"1"}}); rec.Code != http.StatusNotFound {
		t.Errorf("second delete = %d, want 404", rec.Code)
	}
}

func TestProfileDeleteRefusedWhileReferencedListsWhereWithoutPrivateIDs(t *testing.T) {
	env, profiles := profileEnv(t, "Lively")
	p := profiles[0]

	env.setGlobal("default_interaction_profile", string(p.ID))
	env.setChat(groupChatID, "interaction_profile", string(p.ID))
	env.setChat(superChatID, "interaction_profile", string(p.ID))
	env.setChat(privateChatID, "interaction_profile", string(p.ID))

	for name, rec := range map[string]*httpRecorder{
		"confirmation page": env.getPage(profilePath(p.ID) + "/delete"),
		"post":              env.postForm(profilePath(p.ID)+"/delete", url.Values{"confirm": {"1"}}),
	} {
		if rec.Code != http.StatusConflict {
			t.Errorf("%s = %d, want 409", name, rec.Code)

			continue
		}

		body := rec.Body.String()
		for _, want := range []string{"cannot be deleted", "global default", "Gophers Club", "Rustaceans", "Private chat", `href="/chats/-1001000000001"`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the page does not contain %q", name, want)
			}
		}

		if strings.Contains(body, strconv.FormatInt(privateChatID, 10)) || strings.Contains(body, "Alice") {
			t.Errorf("%s: the page names or numbers a private chat", name)
		}

		if strings.Contains(body, `name="confirm"`) {
			t.Errorf("%s: the refusal still offers to delete", name)
		}
	}

	env.storedProfile(p.ID)
}

func TestProfileEditorShowsUsageWithoutNamingChats(t *testing.T) {
	env, profiles := profileEnv(t, "Lively")
	p := profiles[0]

	env.setChat(privateChatID, "interaction_profile", string(p.ID))

	body := env.getPage(profilePath(p.ID)).Body.String()
	if !strings.Contains(body, "Used by: 1 chat.") || strings.Contains(body, strconv.FormatInt(privateChatID, 10)) {
		t.Errorf("usage on the editor: %.300s", body)
	}
}

// app.js is run by browsers only, so the tests can at least keep the editor
// block in it and the whole file in the ES5 subset it is written in.
func TestAppScriptKeepsTheProfileEditorBlockInES5(t *testing.T) {
	raw, err := os.ReadFile("ui/static/app.js")
	if err != nil {
		t.Fatalf("read app.js: %v", err)
	}

	script := string(raw)
	if !strings.Contains(script, `svg[data-profile-bands]`) || !strings.Contains(script, `form[data-profile-editor]`) {
		t.Errorf("app.js does not have the profile editor block")
	}

	if regexp.MustCompile(`\bclass\s+\w+\s*\{`).MatchString(script) {
		t.Errorf("app.js declares a class, which is not ES5")
	}

	for _, banned := range []string{"=>", "const ", "let ", "`"} {
		if strings.Contains(script, banned) {
			t.Errorf("app.js contains %q, which is not ES5", banned)
		}
	}
}
